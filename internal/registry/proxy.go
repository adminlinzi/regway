package registry

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"regway/internal/cache"
	"regway/internal/config"
	"regway/internal/metrics"
)

// Proxy 是 Registry V2 pull-through 代理的核心处理器。
type Proxy struct {
	router     *Router
	cache      *cache.Cache
	cfg        *config.Config
	m          *metrics.Metrics
	allowIPs   []net.IP
	allowCIDRs []*net.IPNet
	trustProxy bool
}

// NewProxy 创建代理处理器。
func NewProxy(cfg *config.Config, c *cache.Cache, m *metrics.Metrics) *Proxy {
	p := &Proxy{
		router:     NewRouter(cfg.Upstreams),
		cache:      c,
		cfg:        cfg,
		m:          m,
		trustProxy: cfg.Server.TrustProxyHeaders,
	}
	for _, s := range cfg.Allowlist {
		if strings.Contains(s, "/") {
			if _, ipnet, err := net.ParseCIDR(s); err == nil {
				p.allowCIDRs = append(p.allowCIDRs, ipnet)
				continue
			}
		}
		if ip := net.ParseIP(s); ip != nil {
			p.allowIPs = append(p.allowIPs, ip)
		}
	}
	return p
}

var (
	reTags     = regexp.MustCompile(`^/v2/(.+)/tags/list$`)
	reManifest = regexp.MustCompile(`^/v2/(.+)/manifests/(.+)$`)
	reBlob     = regexp.MustCompile(`^/v2/(.+)/blobs/(.+)$`)
)

// ServeHTTP 实现 http.Handler。
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	log.Printf("[proxy] %s %s remote=%s ua=%s", r.Method, r.URL.Path, r.RemoteAddr, r.UserAgent())

	if !p.allowed(r) {
		log.Printf("[proxy] forbidden remote=%s", p.clientIP(r))
		http.Error(w, "forbidden", http.StatusForbidden)
		return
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
		p.handleTags(w, r, m[1])
		return
	}
	if m := reManifest.FindStringSubmatch(path); m != nil {
		p.handleManifest(w, r, m[1], m[2])
		return
	}
	if m := reBlob.FindStringSubmatch(path); m != nil {
		p.handleBlob(w, r, m[1], m[2])
		return
	}
	log.Printf("[proxy] not found path=%s", path)
	http.Error(w, "not found", http.StatusNotFound)
}

// ---- 各类请求处理 ----

func (p *Proxy) handleTags(w http.ResponseWriter, r *http.Request, repo string) {
	up, upRepo, err := p.router.Resolve(repo)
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

func (p *Proxy) handleManifest(w http.ResponseWriter, r *http.Request, repo, ref string) {
	up, upRepo, err := p.router.Resolve(repo)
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
	if p.cache.Enabled() {
		if data, headers, ok := p.cache.GetManifest(cacheKey); ok {
			log.Printf("[proxy] manifest cache hit key=%s size=%d", cacheKey, len(data))
			for k, v := range headers {
				w.Header().Set(k, v)
			}
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			p.m.IncPull(up.Name, "manifest")
			p.m.IncCacheHit()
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
	copyHeader(req.Header, r.Header)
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

	if p.cache.Enabled() && len(body) > 0 {
		p.cache.PutManifest(cacheKey, body, headers, p.cfg.Cache.ManifestTTLMin)
		p.m.IncCacheMiss()
	}
}

func (p *Proxy) handleBlob(w http.ResponseWriter, r *http.Request, repo, digest string) {
	// B 修复：严格校验 digest，拒绝可造成路径穿越的非法输入
	if !cache.IsValidDigest(digest) {
		log.Printf("[proxy] blob invalid digest=%s", digest)
		http.Error(w, "非法的 digest", http.StatusBadRequest)
		return
	}
	up, upRepo, err := p.router.Resolve(repo)
	if err != nil {
		log.Printf("[proxy] blob resolve error: %v", err)
		http.Error(w, "未知注册域", http.StatusNotFound)
		return
	}
	log.Printf("[proxy] blob repo=%s digest=%s upstream=%s upRepo=%s method=%s", repo, digest, up.Registry, upRepo, r.Method)

	// HEAD：优先命中缓存
	if r.Method == http.MethodHead && p.cache.Enabled() {
		if path, ok := p.cache.HasBlob(digest); ok {
			log.Printf("[proxy] blob cache hit digest=%s path=%s", digest, path)
			p.m.IncPull(up.Name, "blob")
			p.m.IncCacheHit()
			p.serveBlobFromCache(w, r, digest, path)
			return
		}
	}

	p.m.IncPull(up.Name, "blob")
	upstreamURL := fmt.Sprintf("https://%s/v2/%s/blobs/%s", up.Registry, upRepo, digest)
	log.Printf("[proxy] blob cache miss, upstream GET %s", upstreamURL)
	req, err := http.NewRequest(r.Method, upstreamURL, nil)
	if err != nil {
		log.Printf("[proxy] blob new request error: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	copyHeader(req.Header, r.Header)
	req.Header.Del("Host")
	req.Header.Del("Accept-Encoding")

	resp, err := p.doUpstream(up, req)
	if err != nil {
		log.Printf("[proxy] blob upstream error: %v", err)
		p.m.IncError("blob")
		http.Error(w, "上游请求失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Printf("[proxy] blob upstream non-200 status=%d url=%s", resp.StatusCode, upstreamURL)
		copyHeader(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}

	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.Header().Set("Docker-Content-Digest", digest)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)

	if r.Method == http.MethodHead {
		return
	}

	if p.cache.Enabled() {
		n, err := p.cache.PutBlobStream(digest, resp.Body, w)
		if err != nil {
			p.m.IncError("cache_write")
			http.Error(w, "缓存写入失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		p.m.IncCacheMiss()
		p.m.AddCacheBytes(n)
		p.cache.BumpAccess(digest)
	} else {
		_, _ = io.Copy(w, resp.Body)
		p.m.IncCacheMiss()
	}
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
	copyHeader(req.Header, r.Header)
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

func (p *Proxy) serveBlobFromCache(w http.ResponseWriter, r *http.Request, digest, path string) {
	f, err := os.Open(path)
	if err != nil {
		log.Printf("[proxy] serve blob from cache open error: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		log.Printf("[proxy] serve blob from cache stat error: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("[proxy] serve blob from cache digest=%s path=%s size=%d", digest, path, fi.Size())
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(fi.Size()))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, f)
	p.cache.BumpAccess(digest)
}

// ---- 工具函数 ----

func (p *Proxy) allowed(r *http.Request) bool {
	if len(p.allowIPs) == 0 && len(p.allowCIDRs) == 0 {
		return true
	}
	ip := p.clientIP(r)
	if ip == nil {
		return false
	}
	for _, a := range p.allowIPs {
		if a.Equal(ip) {
			return true
		}
	}
	for _, n := range p.allowCIDRs {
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
