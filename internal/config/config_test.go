package config

import (
	"os"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	os.Unsetenv("LISTEN")
	os.Unsetenv("CACHE_DIR")
	os.Unsetenv("CACHE_MAX_SIZE_MB")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != ":8080" {
		t.Errorf("default listen = %q, want :8080", cfg.Server.Listen)
	}
	if !cfg.Cache.Enabled {
		t.Error("cache should be enabled by default")
	}
	if cfg.Cache.ManifestTTLMin != 60 {
		t.Errorf("default manifest TTL = %d, want 60", cfg.Cache.ManifestTTLMin)
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	f := dir + "/c.yaml"
	content := "server:\n  listen: \":9000\"\ncache:\n  enabled: false\n  max_size_mb: 5\n  manifest_ttl_minutes: 30\n"
	if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != ":9000" {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
	if cfg.Cache.Enabled {
		t.Error("cache should be disabled")
	}
	if cfg.Cache.MaxSizeMB != 5 {
		t.Errorf("max_size_mb = %d, want 5", cfg.Cache.MaxSizeMB)
	}
	if cfg.Cache.ManifestTTLMin != 30 {
		t.Errorf("manifest_ttl_minutes = %d, want 30", cfg.Cache.ManifestTTLMin)
	}
}

func TestDefaultUpstreams(t *testing.T) {
	ups := DefaultUpstreams()
	want := map[string]string{
		"docker.io":          "registry-1.docker.io",
		"registry.k8s.io":    "registry.k8s.io",
		"k8s.gcr.io":         "registry.k8s.io",
		"gcr.io":             "gcr.io",
		"ghcr.io":            "ghcr.io",
		"quay.io":            "quay.io",
		"mcr.microsoft.com":  "mcr.microsoft.com",
		"public.ecr.aws":     "public.ecr.aws",
	}
	if len(ups) != len(want) {
		t.Fatalf("default upstreams count = %d, want %d", len(ups), len(want))
	}
	for _, u := range ups {
		if w, ok := want[u.Name]; !ok || u.Registry != w {
			t.Errorf("upstream %q registry = %q, want %q", u.Name, u.Registry, w)
		}
	}
}
