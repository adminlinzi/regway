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

// ---- 缓存模式（cache.mode）----

// clearCacheEnv 隔离环境变量，避免宿主环境里的 CACHE_MODE 等影响用例。
func clearCacheEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"CACHE_MODE", "CACHE_DIR", "CACHE_MAX_SIZE_MB", "LISTEN"} {
		t.Setenv(k, "")
	}
}

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	f := t.TempDir() + "/c.yaml"
	if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// 默认必须缓存到磁盘：regway 的立身之本是「缓存换带宽」，
// 零磁盘只能作为显式 opt-in，绝不能成为默认值。
func TestCacheModeDefaultIsDisk(t *testing.T) {
	clearCacheEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Mode != CacheModeDisk {
		t.Errorf("default cache mode = %q, want %q", cfg.Cache.Mode, CacheModeDisk)
	}
	if !cfg.Cache.Enabled {
		t.Error("default cache should be enabled")
	}
}

// 回归用例：旧配置只写 cache.enabled: false（没有 mode 字段）时必须生效。
// 曾在默认值里预置 Mode=disk，导致该写法被静默忽略、缓存被意外启用。
func TestCacheModeOffFromLegacyEnabledFalse(t *testing.T) {
	clearCacheEnv(t)
	f := writeTempConfig(t, "cache:\n  enabled: false\n")
	cfg, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Mode != CacheModeOff {
		t.Errorf("legacy enabled:false -> mode = %q, want %q", cfg.Cache.Mode, CacheModeOff)
	}
	if cfg.Cache.Enabled {
		t.Error("legacy enabled:false should result in cache disabled")
	}
}

func TestCacheModeOffExplicit(t *testing.T) {
	clearCacheEnv(t)
	f := writeTempConfig(t, "cache:\n  mode: off\n")
	cfg, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Mode != CacheModeOff || cfg.Cache.Enabled {
		t.Errorf("mode:off -> mode=%q enabled=%v, want off/false", cfg.Cache.Mode, cfg.Cache.Enabled)
	}
}

func TestCacheModeS3(t *testing.T) {
	clearCacheEnv(t)
	f := writeTempConfig(t, "cache:\n  mode: s3\n  s3:\n    endpoint: http://minio:9000\n    bucket: regway\n")
	cfg, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Mode != CacheModeS3 {
		t.Errorf("mode = %q, want %q", cfg.Cache.Mode, CacheModeS3)
	}
	if !cfg.Cache.Enabled {
		t.Error("s3 mode should enable cache")
	}
	if cfg.Cache.S3.Endpoint != "http://minio:9000" || cfg.Cache.S3.Bucket != "regway" {
		t.Errorf("s3 config not loaded: %+v", cfg.Cache.S3)
	}
}

// 非法 mode 必须回退到 disk（fail-safe）：宁可多缓存，也不能悄悄关掉加速能力。
func TestCacheModeInvalidFallbackToDisk(t *testing.T) {
	clearCacheEnv(t)
	f := writeTempConfig(t, "cache:\n  mode: totally-bogus\n")
	cfg, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Mode != CacheModeDisk {
		t.Errorf("invalid mode fallback = %q, want %q", cfg.Cache.Mode, CacheModeDisk)
	}
}

// mode 优先于 enabled：显式 mode 覆盖 enabled 的推导结果。
func TestCacheModeWinsOverEnabled(t *testing.T) {
	clearCacheEnv(t)
	f := writeTempConfig(t, "cache:\n  enabled: true\n  mode: off\n")
	cfg, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Mode != CacheModeOff || cfg.Cache.Enabled {
		t.Errorf("explicit mode:off should win -> mode=%q enabled=%v", cfg.Cache.Mode, cfg.Cache.Enabled)
	}
}

func TestCacheModeEnvOverride(t *testing.T) {
	clearCacheEnv(t)
	t.Setenv("CACHE_MODE", "off")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Mode != CacheModeOff || cfg.Cache.Enabled {
		t.Errorf("CACHE_MODE=off -> mode=%q enabled=%v, want off/false", cfg.Cache.Mode, cfg.Cache.Enabled)
	}
}

// ---- 上游鉴权三态与限流默认值 ----

func TestUpstreamAuthTypeDefaultsToToken(t *testing.T) {
	clearCacheEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	ups := DefaultUpstreams()
	if len(ups) == 0 {
		t.Fatal("no default upstreams")
	}
	for _, u := range ups {
		if u.AuthType != AuthTypeToken {
			t.Errorf("upstream %q auth_type = %q, want %q", u.Name, u.AuthType, AuthTypeToken)
		}
	}
	// 配置文件里带自定义上游时，未填 auth_type 的也应被补全为 token
	f := writeTempConfig(t, "upstreams:\n  - name: example.com\n    registry: registry.example.com\n")
	cfg2, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range cfg2.Upstreams {
		if u.Name == "example.com" && u.AuthType != AuthTypeToken {
			t.Errorf("custom upstream auth_type = %q, want %q", u.AuthType, AuthTypeToken)
		}
	}
	_ = cfg
}

func TestRatelimitDefaultsDisabled(t *testing.T) {
	clearCacheEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Ratelimit.Enabled {
		t.Error("ratelimit should be disabled by default")
	}
	if cfg.Ratelimit.Mode != RateLimitReject {
		t.Errorf("ratelimit mode = %q, want %q", cfg.Ratelimit.Mode, RateLimitReject)
	}
}

func TestDefaultUpstreams(t *testing.T) {
	ups := DefaultUpstreams()
	want := map[string]string{
		"docker.io":         "registry-1.docker.io",
		"registry.k8s.io":   "registry.k8s.io",
		"k8s.gcr.io":        "registry.k8s.io",
		"gcr.io":            "gcr.io",
		"ghcr.io":           "ghcr.io",
		"quay.io":           "quay.io",
		"mcr.microsoft.com": "mcr.microsoft.com",
		"public.ecr.aws":    "public.ecr.aws",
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
