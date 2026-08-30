package registry

import (
	"testing"

	"regway/internal/config"
)

func TestResolve(t *testing.T) {
	r := NewRouter(nil) // 使用内置默认上游
	cases := []struct {
		repo     string
		wantReg  string
		wantRepo string
	}{
		{"busybox", "registry-1.docker.io", "library/busybox"},
		{"library/busybox", "registry-1.docker.io", "library/busybox"},
		{"user/repo", "registry-1.docker.io", "user/repo"},
		{"docker.io/user/repo", "registry-1.docker.io", "user/repo"},
		{"k8s.gcr.io/pause", "registry.k8s.io", "pause"},
		{"registry.k8s.io/pause", "registry.k8s.io", "pause"},
		{"ghcr.io/user/repo", "ghcr.io", "user/repo"},
		{"mcr.microsoft.com/foo/bar", "mcr.microsoft.com", "foo/bar"},
	}
	for _, c := range cases {
		up, repo, err := r.Resolve(c.repo)
		if err != nil {
			t.Fatalf("Resolve(%q): unexpected error: %v", c.repo, err)
		}
		if up == nil {
			t.Fatalf("Resolve(%q): upstream nil", c.repo)
		}
		if up.Registry != c.wantReg {
			t.Errorf("Resolve(%q): registry = %q, want %q", c.repo, up.Registry, c.wantReg)
		}
		if repo != c.wantRepo {
			t.Errorf("Resolve(%q): repo = %q, want %q", c.repo, repo, c.wantRepo)
		}
	}
}

func TestResolveCustomUpstream(t *testing.T) {
	r := NewRouter([]config.UpstreamConfig{
		{Name: "registry.example.com", Registry: "registry.example.com"},
	})
	up, repo, err := r.Resolve("registry.example.com/foo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if up.Registry != "registry.example.com" {
		t.Errorf("registry = %q, want registry.example.com", up.Registry)
	}
	if repo != "foo" {
		t.Errorf("repo = %q, want foo", repo)
	}
}

// 未知且含点的注册域必须被拒绝（Fix A：消除开放代理 / SSRF 风险）。
func TestResolveUnknownDotHostRejected(t *testing.T) {
	r := NewRouter(nil)
	up, repo, err := r.Resolve("private.registry.io/hello")
	if err == nil {
		t.Fatalf("unknown host should be rejected, got upstream=%v repo=%q", up, repo)
	}
	if up != nil {
		t.Errorf("upstream should be nil on rejection, got %v", up)
	}
}

// SSRF 向量（云元数据、内网地址等）一律拒绝，不得代为代理。
func TestResolveSSRFVectorRejected(t *testing.T) {
	r := NewRouter(nil)
	vectors := []string{
		"169.254.169.254:8080/foo",
		"metadata.google.internal/foo",
		"192.168.1.1:443/foo",
		"10.0.0.1/secret",
	}
	for _, v := range vectors {
		if up, _, err := r.Resolve(v); err == nil {
			t.Errorf("SSRF vector %q should be rejected, got registry=%v", v, up)
		}
	}
}
