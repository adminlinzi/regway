package metrics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMetricsExposition(t *testing.T) {
	m := New()
	m.SetBuildInfo("v1.0.0")

	m.IncPull("docker.io", "blob")
	m.IncPull("docker.io", "blob")
	m.IncPull("ghcr.io", "manifest")
	m.IncCacheHit()
	m.IncCacheMiss()
	m.AddCacheBytes(12345)
	m.IncError("blob")
	m.IncActive()
	m.DecActive()
	m.ObserveUpstream("docker.io", 120*time.Millisecond)
	m.ObserveUpstream("docker.io", 800*time.Millisecond)
	m.AddClientBytes("203.0.113.5", 999) // F 项：按客户端流量指标

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	out := string(body)

	checks := []string{
		"dmp_build_info{version=\"v1.0.0\"} 1",
		"dmp_pulls_total{upstream=\"docker.io\",type=\"blob\"} 2",
		"dmp_pulls_total{upstream=\"ghcr.io\",type=\"manifest\"} 1",
		"dmp_cache_hits_total 1",
		"dmp_cache_misses_total 1",
		"dmp_cache_bytes_total 12345",
		"dmp_errors_total{stage=\"blob\"} 1",
		"dmp_active_requests 0",
		"dmp_client_bytes_total{client=\"203.0.113.5\"} 999",
		"dmp_upstream_request_duration_seconds_bucket{upstream=\"docker.io\",le=\"0.25\"} 1",
		"dmp_upstream_request_duration_seconds_bucket{upstream=\"docker.io\",le=\"+Inf\"} 2",
		"dmp_upstream_request_duration_seconds_count{upstream=\"docker.io\"} 2",
	}
	for _, c := range checks {
		if !strings.Contains(out, c) {
			t.Errorf("metrics output missing %q\n--- full output ---\n%s", c, out)
		}
	}
}
