package registry

import (
	"sync"
	"time"

	"regway/internal/config"
)

// tokenBucket 是简单令牌桶，按秒速率补充令牌。
type tokenBucket struct {
	rate     float64
	tokens   float64
	last     time.Time
	maxBurst float64
}

func newTokenBucket(ratePerSec int) *tokenBucket {
	r := float64(ratePerSec)
	return &tokenBucket{rate: r, tokens: r, last: time.Now(), maxBurst: r}
}

// take 尝试取一个令牌，返回是否成功以及（失败且为延迟模式时）需等待的时长。
func (b *tokenBucket) take() (ok bool, wait time.Duration) {
	now := time.Now()
	elapsed := now.Sub(b.last).Seconds()
	b.tokens += elapsed * b.rate
	if b.tokens > b.maxBurst {
		b.tokens = b.maxBurst
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens -= 1
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
}

// RateLimiter 实现 per-IP 与全局的请求速率限流（纯标准库，无外部依赖）。
// 模式：reject=超限制直接拒绝(429)；delay=按速率延迟处理。
type RateLimiter struct {
	enabled bool
	delay   bool
	perIP   int
	global  int

	mu      sync.Mutex
	ips     map[string]*tokenBucket
	gBucket *tokenBucket
}

// NewRateLimiter 依据配置构造限流器；未启用或速率均为 0 时返回禁用实例。
func NewRateLimiter(cfg config.RatelimitConfig) *RateLimiter {
	if !cfg.Enabled || (cfg.PerIPRPS <= 0 && cfg.GlobalRPS <= 0) {
		return &RateLimiter{enabled: false}
	}
	rl := &RateLimiter{
		enabled: true,
		delay:   cfg.Mode == config.RateLimitDelay,
		perIP:   cfg.PerIPRPS,
		global:  cfg.GlobalRPS,
		ips:     map[string]*tokenBucket{},
	}
	if cfg.GlobalRPS > 0 {
		rl.gBucket = newTokenBucket(cfg.GlobalRPS)
	}
	return rl
}

// allow 判定某 IP 是否允许本次请求。reject 模式超限返回 (false,0)；
// delay 模式超限返回 (true, wait)，由调用方在响应前 sleep。
func (rl *RateLimiter) allow(ip string) (bool, time.Duration) {
	if !rl.enabled {
		return true, 0
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if rl.gBucket != nil {
		if ok, wait := rl.gBucket.take(); !ok {
			if rl.delay {
				return true, wait
			}
			return false, 0
		}
	}
	if rl.perIP > 0 {
		b, ok := rl.ips[ip]
		if !ok {
			b = newTokenBucket(rl.perIP)
			rl.ips[ip] = b
		}
		if ok, wait := b.take(); !ok {
			if rl.delay {
				return true, wait
			}
			return false, 0
		}
	}
	return true, 0
}
