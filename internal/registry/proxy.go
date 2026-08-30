package registry

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"regway/internal/cache"
	"regway/internal/config"
	"regway/internal/metrics"
)

// Proxy 是 Registry V2 pull-through 代理的核心处理器。
type Proxy struct {
	mu         sync.RWMutex
	state      *proxyState
	cfg        *config.Config
	m          *metrics.Metrics
	trustProxy bool
	sf         *singleflightGroup // 并发回源去重：相同 digest 同时只回源一次
}

// proxyState 是可在热重载时整体替换的动态状态，由读写锁保护。
type proxyState struct {
	router       *Router
	store        cache.Store
	cacheMode    string
	allowIPs     []net.IP
	allowCIDRs   []*net.IPNet
	rl           *RateLimiter
	redirectBlob bool // 缓存未命中时 307 到上游（仅匿名上游）
	s3Presign    bool // S3 缓存命中时 307 到对象存储预签名 URL
}

// NewProxy 创建代理处理器。
func NewProxy(cfg *config.Config, c cache.Store, m *metrics.Metrics) *Proxy {
	p := &Proxy{
		cfg:        cfg,
		m:          m,
		trustProxy: cfg.Server.TrustProxyHeaders,
		sf:         newSingleflightGroup(),
	}
	p.state = p.buildState(cfg, c)
	return p
}

// buildState 从配置构造动态状态。
func (p *Proxy) buildState(cfg *config.Config, c cache.Store) *proxyState {
	allowIPs, allowCIDRs := parseAllowlist(cfg.Allowlist)
	return &proxyState{
		router:       NewRouter(cfg.Upstreams),
		store:        c,
		cacheMode:    cfg.Cache.Mode,
		allowIPs:     allowIPs,
		allowCIDRs:   allowCIDRs,
		rl:           NewRateLimiter(cfg.Ratelimit),
		redirectBlob: cfg.Proxy.RedirectBlobLinks,
		s3Presign:    cfg.Proxy.S3PresignRedirect,
	}
}

// Reload 热重载配置：重建 router / 缓存后端 / 白名单 / 限流，不中断在途请求。
func (p *Proxy) Reload(cfg *config.Config) {
	c := cache.NewFromConfig(cfg.Cache)
	st := p.buildState(cfg, c)
	p.mu.Lock()
	p.state = st
	p.cfg = cfg
	p.mu.Unlock()
	log.Printf("[reload] 配置已热重载: mode=%s upstreams=%d allowlist=%d ratelimit=%v redirect=%v s3_presign=%v",
		cfg.Cache.Mode, len(cfg.Upstreams), len(cfg.Allowlist), cfg.Ratelimit.Enabled, cfg.Proxy.RedirectBlobLinks, cfg.Proxy.S3PresignRedirect)
}

func (p *Proxy) getState() *proxyState {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.state
}

var (
	reTags     = regexp.MustCompile(`^/v2/(.+)/tags/list$`)
	reManifest = regexp.MustCompile(`^/v2/(.+)/manifests/(.+)$`)
	reBlob     = regexp.MustCompile(`^/v2/(.+)/blobs/(.+)$`)
)

// ServeHTTP 实现 http.Handler。
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	log.Printf("[proxy] %s %s remote=%s ua=%s", r.Method, r.URL.Path, r.RemoteAddr, r.UserAgent())

	st := p.getState()

	if !p.allowed(r, st) {
		log.Printf("[proxy] forbidden remote=%s", p.clientIP(r))
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	// 基础限流（per-IP + 全局）
	if ok, wait := st.rl.allow(p.clientIPKey(r)); !ok {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	} else if wait > 0 {
		time.Sleep(wait)
	}

	p.m.IncActive()
	defer p.m.DecActive()

	path := r.URL.Path
	if path == "/v2" || path == "/v2/" {
		// 基础 ping
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		w.WriteHeader(http.StatusOK)
		return
	}

	if m := reTags.FindStringSubmatch(path); m != nil {
		p.handleTags(w, r, m[1], st)
		return
	}
	if m := reManifest.FindStringSubmatch(path); m != nil {
		p.handleManifest(w, r, m[1], m[2], st)
		return
	}
	if m := reBlob.FindStringSubmatch(path); m != nil {
		p.handleBlob(w, r, m[1], m[2], st)
		return
	}
	log.Printf("[proxy] not found path=%s", path)
	http.Error(w, "not found", http.StatusNotFound)
}

// ---- 各类请求处理 ----

func (p *Proxy) handleTags(w http.ResponseWriter, r *http.Request, repo string, st *proxyState) {
	up, upRepo, err := st.router.Resolve(repo)
	if err != nil {
		log.Printf("[proxy] tags resolve error: %v", err)
		http.Error(w, "未知注册域", http.StatusNotFound)
		return
	}
	log.Printf("[proxy] tags repo=%s upstream=%s upRepo=%s", repo, up.Registry, upRepo)
	p.m.IncPull(up.Name, "tags")
	upstreamURL := fmt.Sprintf("https://%s/v2/%s/tags/list?%s", up.Registry, upRepo, r.URL.RawQuery)
	p.proxyPass(w, r, up, upstreamURL)
}

func (p *Proxy) handleManifest(w http.ResponseWriter, r *http.Request, repo, ref string, st *proxyState) {
	up, upRepo, err := st.router.Resolve(repo)
	if err != nil {
		log.Printf("[proxy] manifest resolve error: %v", err)
		http.Error(w, "未知注册域", http.StatusNotFound)
		return
	}
	log.Printf("[proxy] manifest repo=%s ref=%s upstream=%s upRepo=%s", repo, ref, up.Registry, upRepo)

	// HEAD 直接透传（无需缓存）
	if r.Method == http.MethodHead {
		p.m.IncPull(up.Name, "manifest")
		p.m.IncCacheMiss()
		upstreamURL := fmt.Sprintf("https://%s/v2/%s/manifests/%s?%s", up.Registry, upRepo, ref, r.URL.RawQuery)
		p.proxyPass(w, r, up, upstreamURL)
		return
	}

	cacheKey := up.Name + "/" + upRepo + ":" + ref
	if st.store.Enabled() {
		if data, headers, ok := st.store.GetManifest(cacheKey); ok {
			log.Printf("[proxy] manifest cache hit key=%s size=%d", cacheKey, len(data))
			for k, v := range headers {
				w.Header().Set(k, v)
			}
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			p.m.IncPull(up.Name, "manifest")
			p.m.IncCacheHit()
			p.m.AddClientBytes(p.clientIPKey(r), int64(len(data)))
			return
		}
	}

	p.m.IncPull(up.Name, "manifest")
	upstreamURL := fmt.Sprintf("https://%s/v2/%s/manifests/%s?%s", up.Registry, upRepo, ref, r.URL.RawQuery)
	log.Printf("[proxy] manifest cache miss, upstream GET %s", upstreamURL)
	req, err := http.NewRequest(r.Method, upstreamURL, nil)
	if err != nil {
		log.Printf("[proxy] manifest new request error: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	copyHeaderNoAuth(req.Header, r.Header)
	req.Header.Del("Host")
	req.Header.Del("Accept-Encoding") // 避免压缩导致 digest 不一致

	resp, err := p.doUpstream(up, req)
	if err != nil {
		log.Printf("[proxy] manifest upstream error: %v", err)
		p.m.IncError("manifest")
		http.Error(w, "上游请求失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Printf("[proxy] manifest upstream non-200 status=%d url=%s", resp.StatusCode, upstreamURL)
		copyHeader(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		p.m.IncError("manifest")
		http.Error(w, "读取 manifest 失败: "+err.Error(), http.StatusBadGateway)
		return
	}

	headers := map[string]string{}
	for _, k := range []string{"Content-Type", "Docker-Content-Digest", "Etag"} {
		if v := resp.Header.Get(k); v != "" {
			headers[k] = v
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)

	if st.store.Enabled() && len(body) > 0 {
		st.store.PutManifest(cacheKey, body, headers, p.cfg.Cache.ManifestTTLMin)
		p.m.IncCacheMiss()
	}
	p.m.AddClientBytes(p.clientIPKey(r), int64(len(body)))
}

func (p *Proxy) handleBlob(w http.ResponseWriter, r *http.Request, repo, digest string, st *proxyState) {
	// B 修复：严格校验 digest，拒绝可造成路径穿越的非法输入
	if !cache.IsValidDigest(digest) {
		log.Printf("[proxy] blob invalid digest=%s", digest)
		http.Error(w, "非法的 digest", http.StatusBadRequest)
		return
	}
	up, upRepo, err := st.router.Resolve(repo)
	if err != nil {
		log.Printf("[proxy] blob resolve error: %v", err)
		http.Error(w, "未知注册域", http.StatusNotFound)
		return
	}
	log.Printf("[proxy] blob repo=%s digest=%s upstream=%s upRepo=%s method=%s", repo, digest, up.Registry, upRepo, r.Method)

	// 缓存命中（HEAD 与 GET 均在此服务）：命中即直接返回，网关不回源。
	// 这是关键性能修复——此前磁盘 / 对象存储的 blob 缓存仅在 HEAD 时命中，
	// GET 路径一律回源 + 写缓存，导致缓存「只写不读」，无法发挥加速作用。
	if st.store.Enabled() {
		if p.serveCachedBlob(w, r, digest, up, st) {
			return
		}
	}

	// B 项：blob 重定向到上游（仅匿名上游安全，私有仓库开启会丢失服务端凭证）
	if st.redirectBlob && up.AuthType == config.AuthTypeAnonymous {
		upstreamURL := fmt.Sprintf("https://%s/v2/%s/blobs/%s", up.Registry, upRepo, digest)
		log.Printf("[proxy] blob redirect -> %s", upstreamURL)
		http.Redirect(w, r, upstreamURL, http.StatusTemporaryRedirect)
		p.m.IncPull(up.Name, "blob")
		p.m.IncCacheMiss()
		return
	}

	p.m.IncPull(up.Name, "blob")

	// 回源 + 缓存填充：并发的「相同 digest」GET 请求在此合并（singleflight），
	// 仅由一名「领导者」真正回源并填充缓存，其余「等待者」在填充完成后从缓存直接
	// 服务，避免缓存填充期间对上游的重复拉取（大规模并发拉取同一镜像层时尤其有效）。
	// 仅 GET、未携带 Range 且缓存启用时启用合并；HEAD / Range / off 模式走直接回源。
	if st.store.Enabled() && r.Method == http.MethodGet && r.Header.Get("Range") == "" {
		var leader bool
		sfErr := p.sf.Do(digest, func() error {
			leader = true
			return p.fetchAndStoreBlob(up, upRepo, digest, w, r, st)
		})
		if sfErr != nil {
			// 回源失败：领导者与等待者均收到 502（领导者若已流式部分数据则无法撤回，
			// 与既有非合并路径的「缓存写入失败」处理保持一致）。
			log.Printf("[proxy] blob upstream error: %v", sfErr)
			p.m.IncError("blob")
			http.Error(w, "上游请求失败: "+sfErr.Error(), http.StatusBadGateway)
			return
		}
		if leader {
			// 领导者已把上游数据流式写给本请求的客户端，无需再读缓存
			return
		}
		// 等待者：缓存已由领导者填充完成，直接从缓存服务
		if p.serveCachedBlob(w, r, digest, up, st) {
			return
		}
		// 兜底：缓存填充失败（如对象存储写入失败），直接回源（无合并）
		if err := p.fetchAndStoreBlob(up, upRepo, digest, w, r, st); err != nil {
			p.m.IncError("blob")
			http.Error(w, "上游请求失败: "+err.Error(), http.StatusBadGateway)
		}
		return
	}

	// 直接回源（off 模式 / HEAD / 带 Range 的 GET）
	if err := p.fetchAndStoreBlob(up, upRepo, digest, w, r, st); err != nil {
		p.m.IncError("blob")
		http.Error(w, "上游请求失败: "+err.Error(), http.StatusBadGateway)
	}
}

// serveCachedBlob 尝试从缓存服务 blob（HEAD/GET 命中），或在开启 s3 预签名
// 重定向时直接 307 到对象存储预签名 URL。返回是否已完成响应（true 表示已写回客户端）。
func (p *Proxy) serveCachedBlob(w http.ResponseWriter, r *http.Request, digest string, up *Upstream, st *proxyState) bool {
	// S3 缓存命中且开启预签名重定向：GET 直接 307 到对象存储，网关不再搬运字节
	if r.Method == http.MethodGet && st.s3Presign {
		if u, ok := st.store.PresignBlobURL(digest, time.Hour); ok && u != "" {
			log.Printf("[proxy] blob cache hit -> presign redirect")
			http.Redirect(w, r, u, http.StatusTemporaryRedirect)
			p.m.IncPull(up.Name, "blob")
			p.m.IncCacheHit()
			return true
		}
	}
	if hit, sz := st.store.ServeBlob(digest, w, r); hit {
		log.Printf("[proxy] blob cache hit digest=%s size=%d", digest, sz)
		p.m.IncPull(up.Name, "blob")
		p.m.IncCacheHit()
		p.m.AddClientBytes(p.clientIPKey(r), sz)
		return true
	}
	return false
}

// fetchAndStoreBlob 回源拉取 blob 并同时写入客户端与缓存（若启用）。
// 返回 error 表示回源或缓存写入失败；非 2xx 上游响应视为「正常透传」（返回 nil）。
func (p *Proxy) fetchAndStoreBlob(up *Upstream, upRepo, digest string, w http.ResponseWriter, r *http.Request, st *proxyState) error {
	upstreamURL := fmt.Sprintf("https://%s/v2/%s/blobs/%s", up.Registry, upRepo, digest)
	log.Printf("[proxy] blob cache miss, upstream %s %s", r.Method, upstreamURL)
	req, err := http.NewRequest(r.Method, upstreamURL, nil)
	if err != nil {
		return err
	}
	copyHeaderNoAuth(req.Header, r.Header)
	req.Header.Del("Host")
	req.Header.Del("Accept-Encoding")

	resp, err := p.doUpstream(up, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		log.Printf("[proxy] blob upstream non-200 status=%d url=%s", resp.StatusCode, upstreamURL)
		copyHeader(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return nil
	}

	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.Header().Set("Docker-Content-Digest", digest)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)

	if r.Method == http.MethodHead {
		return nil
	}

	if st.store.Enabled() {
		n, err := st.store.PutBlobStream(digest, resp.Body, w)
		if err != nil {
			p.m.IncError("cache_write")
			return err
		}
		p.m.IncCacheMiss()
		p.m.AddCacheBytes(n)
		p.m.AddClientBytes(p.clientIPKey(r), n)
	} else {
		n, _ := io.Copy(w, resp.Body)
		p.m.IncCacheMiss()
		p.m.AddClientBytes(p.clientIPKey(r), n)
	}
	return nil
}

// doUpstream 发起上游请求并记录耗时指标。
func (p *Proxy) doUpstream(up *Upstream, req *http.Request) (*http.Response, error) {
	start := time.Now()
	log.Printf("[proxy] upstream request %s %s", req.Method, req.URL.String())
	resp, err := up.Do(req)
	elapsed := time.Since(start)
	if err == nil {
		log.Printf("[proxy] upstream response %s status=%d elapsed=%s", req.URL.String(), resp.StatusCode, elapsed.Round(time.Millisecond))
		p.m.ObserveUpstream(up.Name, elapsed)
	} else {
		log.Printf("[proxy] upstream error %s elapsed=%s err=%v", req.URL.String(), elapsed.Round(time.Millisecond), err)
	}
	return resp, err
}

// proxyPass 透传上游响应（用于 tags list 及 HEAD）。
func (p *Proxy) proxyPass(w http.ResponseWriter, r *http.Request, up *Upstream, upstreamURL string) {
	req, err := http.NewRequest(r.Method, upstreamURL, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	copyHeaderNoAuth(req.Header, r.Header)
	req.Header.Del("Host")
	req.Header.Del("Accept-Encoding")

	resp, err := p.doUpstream(up, req)
	if err != nil {
		p.m.IncError("proxy")
		http.Error(w, "上游请求失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyHeader(w.Header(), resp.Header)
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// ---- 工具函数 ----

func parseAllowlist(allowlist []string) ([]net.IP, []*net.IPNet) {
	var ips []net.IP
	var cidrs []*net.IPNet
	for _, s := range allowlist {
		if strings.Contains(s, "/") {
			if _, ipnet, err := net.ParseCIDR(s); err == nil {
				cidrs = append(cidrs, ipnet)
				continue
			}
		}
		if ip := net.ParseIP(s); ip != nil {
			ips = append(ips, ip)
		}
	}
	return ips, cidrs
}

func (p *Proxy) allowed(r *http.Request, st *proxyState) bool {
	if len(st.allowIPs) == 0 && len(st.allowCIDRs) == 0 {
		return true
	}
	ip := p.clientIP(r)
	if ip == nil {
		return false
	}
	for _, a := range st.allowIPs {
		if a.Equal(ip) {
			return true
		}
	}
	for _, n := range st.allowCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP 解析客户端 IP 用于 IP 白名单判定。
// 仅当 trustProxy 为 true（regway 位于可信反向代理之后）时才信任
// X-Forwarded-For / X-Real-IP；否则一律使用 TCP 对端地址 RemoteAddr，
// 避免直连暴露时被伪造的代理头绕过白名单。
func (p *Proxy) clientIP(r *http.Request) net.IP {
	if p.trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if ip := net.ParseIP(strings.TrimSpace(strings.Split(xff, ",")[0])); ip != nil {
				return ip
			}
		}
		if xri := r.Header.Get("X-Real-IP"); xri != "" {
			if ip := net.ParseIP(strings.TrimSpace(xri)); ip != nil {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

// clientIPKey 返回客户端 IP 的字符串形式，用于限流分桶与按客户端流量统计。
// 与 clientIP 的区别：白名单判定需要 net.IP（Equal/Contains），
// 而限流与指标标签需要字符串 key，故在此做一次桥接。
// IP 无法解析时返回空串：限流将其归入同一桶，指标侧跳过空 client 标签。
func (p *Proxy) clientIPKey(r *http.Request) string {
	ip := p.clientIP(r)
	if ip == nil {
		return ""
	}
	return ip.String()
}

// copyHeader 复制响应头，跳过 hop-by-hop 头。
func copyHeader(dst, src http.Header) {
	hop := map[string]bool{
		"Connection":          true,
		"Keep-Alive":          true,
		"Proxy-Authenticate":  true,
		"Proxy-Authorization": true,
		"Te":                  true,
		"Trailer":             true,
		"Transfer-Encoding":   true,
		"Upgrade":             true,
	}
	for k, vv := range src {
		if hop[k] {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

// copyHeaderNoAuth 复制客户端请求头到上游请求，但剥离 Authorization /
// Proxy-Authorization——代理始终使用「服务端自己的上游凭证」（借鉴 dqzboy 的
// 凭据隔离做法），绝不透传客户端凭据，避免凭据泄漏与越权。
func copyHeaderNoAuth(dst, src http.Header) {
	skip := map[string]bool{
		"Authorization":       true,
		"Proxy-Authorization": true,
	}
	for k, vv := range src {
		if skip[k] {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}
