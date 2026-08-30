package registry

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
	if !p.allowed(r) {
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
		if got := p.allowed(r); got != c.expect {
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
	if p.allowed(r) {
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
	if !p.allowed(r) {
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
