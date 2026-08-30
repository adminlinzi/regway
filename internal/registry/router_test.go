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
		{"mysql", "registry-1.docker.io", "library/mysql"},
		{"library/mysql", "registry-1.docker.io", "library/mysql"},
		{"user/repo", "registry-1.docker.io", "user/repo"},
		{"docker.io/user/repo", "registry-1.docker.io", "user/repo"},
		{"k8s.gcr.io/pause", "registry.k8s.io", "pause"},
		{"registry.k8s.io/pause", "registry.k8s.io", "pause"},
		{"ghcr.io/user/repo", "ghcr.io", "user/repo"},
		{"mcr.microsoft.com/foo/bar", "mcr.microsoft.com", "foo/bar"},
	}
	for _, c := range cases {
		up, repo := r.Resolve(c.repo)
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
	up, repo := r.Resolve("registry.example.com/foo")
	if up.Registry != "registry.example.com" {
		t.Errorf("registry = %q, want registry.example.com", up.Registry)
	}
	if repo != "foo" {
		t.Errorf("repo = %q, want foo", repo)
	}
}

func TestResolveUnknownDotHost(t *testing.T) {
	r := NewRouter(nil)
	up, repo := r.Resolve("private.registry.io/hello")
	if up.Registry != "private.registry.io" {
		t.Errorf("unknown host should be best-effort treated as its own registry, got %q", up.Registry)
	}
	if repo != "hello" {
		t.Errorf("repo = %q, want hello", repo)
	}
}
