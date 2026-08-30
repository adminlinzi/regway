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
		{"/v2/library/mysql/manifests/8.0", "library/mysql", "8.0", "manifest"},
		{"/v2/ghcr.io/u/r/manifests/sha256:abc", "ghcr.io/u/r", "sha256:abc", "manifest"},
		{"/v2/library/mysql/blobs/sha256:deadbeef", "library/mysql", "sha256:deadbeef", "blob"},
		{"/v2/library/mysql/tags/list", "library/mysql", "", "tags"},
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

func TestAllowedXForwardedFor(t *testing.T) {
	p := NewProxy(&config.Config{Allowlist: []string{"203.0.113.10"}}, cache.New(false, "", 0), metrics.New())
	r := httptest.NewRequest(http.MethodGet, "/v2/", nil)
	r.RemoteAddr = "10.0.0.1:1111"
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	if !p.allowed(r) {
		t.Error("X-Forwarded-For IP should be honored")
	}
}
