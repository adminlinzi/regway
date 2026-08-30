package registry

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"regway/internal/cache"
	"regway/internal/config"
	"regway/internal/metrics"
)

func TestPathRegex(t *testing.T) {
	cases := []struct {
		path  string
		repo  string
		ref   string
		which string
	}{
		{"/v2/library/busybox/manifests/1.38.0", "library/busybox", "1.38.0", "manifest"},
		{"/v2/ghcr.io/u/r/manifests/sha256:abc", "ghcr.io/u/r", "sha256:abc", "manifest"},
		{"/v2/library/busybox/blobs/sha256:deadbeef", "library/busybox", "sha256:deadbeef", "blob"},
		{"/v2/library/busybox/tags/list", "library/busybox", "", "tags"},
	}
	for _, c := range cases {
		switch c.which {
		case "manifest":
			m := reManifest.FindStringSubmatch(c.path)
			if m == nil || m[1] != c.repo || m[2] != c.ref {
				t.Errorf("manifest regex %q -> %v", c.path, m)
			}
		case "blob":
			m := reBlob.FindStringSubmatch(c.path)
			if m == nil || m[1] != c.repo || m[2] != c.ref {
				t.Errorf("blob regex %q -> %v", c.path, m)
			}
		case "tags":
			m := reTags.FindStringSubmatch(c.path)
			if m == nil || m[1] != c.repo {
				t.Errorf("tags regex %q -> %v", c.path, m)
			}
		}
	}
}

func TestAllowedOpen(t *testing.T) {
	p := NewProxy(&config.Config{}, cache.New(false, "", 0), metrics.New())
	r := httptest.NewRequest(http.MethodGet, "/v2/", nil)
	r.RemoteAddr = "1.2.3.4:1234"
	if !p.allowed(r, p.getState()) {
		t.Error("open proxy should allow all")
	}
}

func TestAllowedList(t *testing.T) {
	p := NewProxy(&config.Config{Allowlist: []string{"203.0.113.10", "10.0.0.0/8"}}, cache.New(false, "", 0), metrics.New())
	cases := []struct {
		addr   string
		expect bool
	}{
		{"203.0.113.10:1111", true},
		{"10.1.2.3:5555", true},
		{"192.0.2.5:9999", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/v2/", nil)
		r.RemoteAddr = c.addr
		if got := p.allowed(r, p.getState()); got != c.expect {
			t.Errorf("allowed(%q) = %v, want %v", c.addr, got, c.expect)
		}
	}
}

// 默认（trust_proxy_headers=false，直连暴露）：X-Forwarded-For 不被信任，
// 必须按 TCP 对端 RemoteAddr 判定，避免伪造代理头绕过白名单。
func TestAllowedXForwardedForDefaultUntrusted(t *testing.T) {
	// RemoteAddr 不在白名单，XFF 指向白名单 IP，但默认不应被采纳 -> 拒绝
	p := NewProxy(&config.Config{Allowlist: []string{"203.0.113.10"}}, cache.New(false, "", 0), metrics.New())
	r := httptest.NewRequest(http.MethodGet, "/v2/", nil)
	r.RemoteAddr = "192.0.2.5:9999"
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	if p.allowed(r, p.getState()) {
		t.Error("X-Forwarded-For must NOT be honored when trust_proxy_headers is false")
	}
}

// 显式开启 trust_proxy_headers=true（位于可信反向代理之后）：X-Forwarded-For 被采纳。
func TestAllowedXForwardedForTrusted(t *testing.T) {
	p := NewProxy(&config.Config{
		Allowlist: []string{"203.0.113.10"},
		Server:    config.ServerConfig{TrustProxyHeaders: true},
	}, cache.New(false, "", 0), metrics.New())
	r := httptest.NewRequest(http.MethodGet, "/v2/", nil)
	r.RemoteAddr = "192.0.2.5:9999"
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	if !p.allowed(r, p.getState()) {
		t.Error("X-Forwarded-For should be honored when trust_proxy_headers is true")
	}
}

// Fix A：未知注册域必须返回 404，不得代为代理（开放代理 / SSRF 防护）。
func TestServeHTTPUnknownRegistry(t *testing.T) {
	p := NewProxy(&config.Config{}, cache.New(false, "", 0), metrics.New())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v2/unknown.registry.io/foo/blobs/sha256:abc123", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown registry status = %d, want 404", rec.Code)
	}
}

// Fix A：SSRF 向量（云元数据 / 内网）命中 blob 处理器时仍必须返回 404，
// 不得代为向上游（如 169.254.169.254 元数据服务）发起请求。
func TestServeHTTPSSRFVectorRejected(t *testing.T) {
	p := NewProxy(&config.Config{}, cache.New(false, "", 0), metrics.New())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v2/169.254.169.254:8080/library/busybox/blobs/sha256:abc123", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("SSRF vector status = %d, want 404", rec.Code)
	}
}

// Fix B：非法 digest 必须返回 400，不得写入缓存或造成路径穿越。
func TestServeHTTPInvalidDigest(t *testing.T) {
	p := NewProxy(&config.Config{}, cache.New(false, "", 0), metrics.New())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v2/library/busybox/blobs/sha256:../../etc/passwd", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid digest status = %d, want 400", rec.Code)
	}
}

// C 项安全修复（凭据隔离）：copyHeaderNoAuth 必须剥离 Authorization /
// Proxy-Authorization，但保留其它请求头（如 Accept）。
func TestCopyHeaderNoAuth(t *testing.T) {
	src := http.Header{}
	src.Set("Authorization", "Bearer client-secret")
	src.Set("Proxy-Authorization", "Basic client-proxy")
	src.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json")
	dst := http.Header{}
	copyHeaderNoAuth(dst, src)
	if dst.Get("Authorization") != "" {
		t.Error("Authorization must be stripped")
	}
	if dst.Get("Proxy-Authorization") != "" {
		t.Error("Proxy-Authorization must be stripped")
	}
	if dst.Get("Accept") != "application/vnd.docker.distribution.manifest.v2+json" {
		t.Errorf("non-auth header must be copied, got %q", dst.Get("Accept"))
	}
}

// B 项：blob 回源重定向——仅对 anonymous 上游、且开启 redirect_blob_links 时，
// 将客户端 307 重定向到上游 URL（本机不再搬运字节）。私有/ token 上游开启后
// 也绝不做重定向，避免客户端直连上游时丢失服务端凭证。
func TestBlobRedirectAnonymous(t *testing.T) {
	cfg := &config.Config{
		Cache: config.CacheConfig{Mode: config.CacheModeOff}, // off：零落盘，仅验证重定向
		Proxy: config.ProxyConfig{RedirectBlobLinks: true},
		Upstreams: []config.UpstreamConfig{
			{Name: "public.reg", Registry: "public.reg", AuthType: config.AuthTypeAnonymous},
		},
	}
	c := cache.NewFromConfig(cfg.Cache)
	p := NewProxy(cfg, c, metrics.New())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v2/public.reg/library/foo/blobs/sha256:abc123", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("blob redirect status = %d, want 307", rec.Code)
	}
	loc := rec.Header().Get("Location")
	want := "https://public.reg/v2/library/foo/blobs/sha256:abc123"
	if !strings.HasPrefix(loc, want) {
		t.Errorf("blob redirect location = %q, want prefix %q", loc, want)
	}
}

// B 项安全约束：token 上游即使开启 redirect_blob_links 也不应重定向
// （否则客户端直连会丢失服务端 Bearer 凭证）。本测试通过「不返回 307」来约束，
// 为避免真实网络回源，使用匿名上游但关闭开关作对照：关闭时同样不应重定向。
func TestBlobNoRedirectWhenDisabled(t *testing.T) {
	cfg := &config.Config{
		Cache: config.CacheConfig{Mode: config.CacheModeOff},
		Proxy: config.ProxyConfig{RedirectBlobLinks: false},
		Upstreams: []config.UpstreamConfig{
			{Name: "public.reg", Registry: "public.reg", AuthType: config.AuthTypeAnonymous},
		},
	}
	c := cache.NewFromConfig(cfg.Cache)
	p := NewProxy(cfg, c, metrics.New())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v2/public.reg/library/foo/blobs/sha256:abc123", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	p.ServeHTTP(rec, req)
	if rec.Code == http.StatusTemporaryRedirect {
		t.Fatal("blob must NOT redirect when redirect_blob_links=false")
	}
}

// 修复验证：GET 命中磁盘缓存时应直接从缓存返回，不再回源（此前缓存「只写不读」）。
// 上游指向一个不可能连通的地址（127.0.0.1:1），若代理错误地回源会因连接失败暴露。
func TestBlobGETServeFromCache(t *testing.T) {
	dir := t.TempDir()
	c := cache.New(true, dir, 10)
	digest := "sha256:" + strings.Repeat("a", 64)
	var sink bytes.Buffer
	if _, err := c.PutBlobStream(digest, bytes.NewReader([]byte("cached-bytes")), &sink); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Cache: config.CacheConfig{Mode: config.CacheModeDisk},
		Upstreams: []config.UpstreamConfig{
			{Name: "myreg.example.com", Registry: "127.0.0.1:1", AuthType: config.AuthTypeToken},
		},
	}
	p := NewProxy(cfg, c, metrics.New())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v2/myreg.example.com/lib/foo/blobs/"+digest, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET from cache status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "cached-bytes" {
		t.Fatalf("GET from cache body = %q, want %q", rec.Body.String(), "cached-bytes")
	}
	if rec.Header().Get("Docker-Content-Digest") != digest {
		t.Errorf("Docker-Content-Digest = %q, want %q", rec.Header().Get("Docker-Content-Digest"), digest)
	}
}

// S3 预签名重定向开关冒烟测试：开启 s3_presign_redirect 且后端为 s3 时，
// 代码路径应正常读取开关并调用 PresignBlobURL 而不 panic。本测试使用一个不可达的
// 对象存储端点 + 不可达上游，验证「缓存 miss + 回源失败」时返回干净的 502，
// 而非崩溃或死锁。真正的 presign 命中（307 到预签名 URL）见 cache_s3_test.go。
func TestBlobGETS3PresignRedirectSmoke(t *testing.T) {
	cfg := &config.Config{
		Cache: config.CacheConfig{Mode: config.CacheModeS3, S3: config.S3Config{
			Endpoint: "http://127.0.0.1:1", Region: "us-east-1", Bucket: "regway", AccessKeyID: "AKIA", SecretAccessKey: "secret", UsePathStyle: true,
		}},
		Proxy:     config.ProxyConfig{S3PresignRedirect: true},
		Upstreams: []config.UpstreamConfig{{Name: "myreg.example.com", Registry: "127.0.0.1:1", AuthType: config.AuthTypeToken}},
	}
	p := NewProxy(cfg, cache.NewFromConfig(cfg.Cache), metrics.New())

	rec := httptest.NewRecorder()
	digest := "sha256:" + strings.Repeat("b", 64)
	req := httptest.NewRequest(http.MethodGet, "/v2/myreg.example.com/lib/foo/blobs/"+digest, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("s3 presign smoke status = %d, want 502 (no panic, switch read)", rec.Code)
	}
}

// singleflight 合并：20 个并发同 key 调用，fn 必须只执行一次（去重生效）。
func TestSingleflightRunsOnce(t *testing.T) {
	g := newSingleflightGroup()
	const key = "sha256:same"
	var mu sync.Mutex
	count := 0
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = g.Do(key, func() error {
				mu.Lock()
				count++
				mu.Unlock()
				time.Sleep(20 * time.Millisecond) // 模拟回源耗时
				return nil
			})
		}()
	}
	wg.Wait()
	if count != 1 {
		t.Fatalf("fn ran %d times, want 1 (singleflight should dedupe concurrent same-key calls)", count)
	}
}

// clientIPKey 返回客户端 IP 的字符串形式，用于限流分桶与按客户端流量统计；
// IP 无法解析时返回空串（限流归入同一桶，指标侧跳过空 client 标签）。
func TestClientIPKey(t *testing.T) {
	p := NewProxy(&config.Config{}, cache.New(false, "", 0), metrics.New())

	r := httptest.NewRequest(http.MethodGet, "/v2/", nil)
	r.RemoteAddr = "198.51.100.7:443"
	if got := p.clientIPKey(r); got != "198.51.100.7" {
		t.Errorf("clientIPKey = %q, want %q", got, "198.51.100.7")
	}

	r2 := httptest.NewRequest(http.MethodGet, "/v2/", nil)
	r2.RemoteAddr = ":::" // 非法地址，无法解析为 IP
	if got := p.clientIPKey(r2); got != "" {
		t.Errorf("clientIPKey(invalid) = %q, want empty", got)
	}
}
