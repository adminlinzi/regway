package registry

import (
	"testing"
	"time"

	"regway/internal/config"
)

func TestRateLimiterDisabledByDefault(t *testing.T) {
	rl := NewRateLimiter(config.RatelimitConfig{})
	for i := 0; i < 100; i++ {
		if ok, wait := rl.allow("1.2.3.4"); !ok || wait != 0 {
			t.Fatalf("disabled limiter must always allow, got ok=%v wait=%v", ok, wait)
		}
	}
}

// 即便 Enabled=true，若两个速率都未配置(0)，也应视为「未启用」而不限流，
// 避免用户只打开开关却忘了填速率，导致服务直接不可用。
func TestRateLimiterEnabledButNoRates(t *testing.T) {
	rl := NewRateLimiter(config.RatelimitConfig{Enabled: true})
	if ok, _ := rl.allow("1.2.3.4"); !ok {
		t.Error("enabled with zero rates should not limit")
	}
}

func TestRateLimiterPerIPReject(t *testing.T) {
	rl := NewRateLimiter(config.RatelimitConfig{Enabled: true, PerIPRPS: 1, Mode: config.RateLimitReject})
	if ok, _ := rl.allow("1.2.3.4"); !ok {
		t.Fatal("first request should be allowed")
	}
	ok, wait := rl.allow("1.2.3.4")
	if ok {
		t.Error("second request within the same second should be rejected")
	}
	if wait != 0 {
		t.Errorf("reject mode should return zero wait, got %v", wait)
	}
}

// 每个 IP 拥有独立令牌桶，一个 IP 打满不应影响其它 IP。
func TestRateLimiterPerIPIsolated(t *testing.T) {
	rl := NewRateLimiter(config.RatelimitConfig{Enabled: true, PerIPRPS: 1, Mode: config.RateLimitReject})
	if ok, _ := rl.allow("1.1.1.1"); !ok {
		t.Fatal("1.1.1.1 first should pass")
	}
	if ok, _ := rl.allow("1.1.1.1"); ok {
		t.Error("1.1.1.1 second should be rejected")
	}
	if ok, _ := rl.allow("2.2.2.2"); !ok {
		t.Error("different IP must have its own bucket and pass")
	}
}

func TestRateLimiterGlobalReject(t *testing.T) {
	rl := NewRateLimiter(config.RatelimitConfig{Enabled: true, GlobalRPS: 1, Mode: config.RateLimitReject})
	if ok, _ := rl.allow("1.1.1.1"); !ok {
		t.Fatal("first global token should pass")
	}
	// 全局桶已空，即便换一个全新 IP 也应被拒
	if ok, _ := rl.allow("9.9.9.9"); ok {
		t.Error("exhausted global bucket should reject even a fresh IP")
	}
}

// delay 模式不拒绝请求，而是要求调用方 sleep 后再处理（避免客户端直接失败）。
func TestRateLimiterDelayMode(t *testing.T) {
	rl := NewRateLimiter(config.RatelimitConfig{Enabled: true, PerIPRPS: 1, Mode: config.RateLimitDelay})
	if ok, _ := rl.allow("1.2.3.4"); !ok {
		t.Fatal("first should pass")
	}
	ok, wait := rl.allow("1.2.3.4")
	if !ok {
		t.Error("delay mode should allow (not reject) and ask caller to wait")
	}
	if wait <= 0 {
		t.Errorf("delay mode should return a positive wait, got %v", wait)
	}
	if wait > 2*time.Second {
		t.Errorf("wait %v looks too large for rate=1/s", wait)
	}
}

// 令牌桶必须随时间补充，否则限流会「一次性锁死」。
// 速率取较大值并留出充足余量，避免 CI 上的时序抖动导致误报。
func TestRateLimiterRefillsOverTime(t *testing.T) {
	rl := NewRateLimiter(config.RatelimitConfig{Enabled: true, PerIPRPS: 200, Mode: config.RateLimitReject})
	allowed := 0
	for i := 0; i < 400; i++ {
		if ok, _ := rl.allow("1.2.3.4"); ok {
			allowed++
		}
	}
	if allowed < 100 {
		t.Fatalf("expected to drain roughly the burst (200), got %d", allowed)
	}
	time.Sleep(300 * time.Millisecond)
	refilled := 0
	for i := 0; i < 400; i++ {
		if ok, _ := rl.allow("1.2.3.4"); ok {
			refilled++
		}
	}
	// 200/s * 0.3s ≈ 60 个令牌，这里只要求一个非常保守的下界
	if refilled < 5 {
		t.Errorf("bucket did not refill: only %d tokens after 300ms", refilled)
	}
}
