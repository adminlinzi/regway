// Package metrics 提供 regway 的 Prometheus 指标收集与暴露。
//
// 为保持零外部依赖（不引入 prometheus/client_golang 等），本包直接生成
// Prometheus 文本格式（text exposition format，version 0.0.4）。
package metrics

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// ---- 原子计数器 / 仪表 ----

// Counter 单调递增的计数（非负整数）。
type Counter struct {
	val uint64
}

func (c *Counter) Inc()          { atomic.AddUint64(&c.val, 1) }
func (c *Counter) Add(n uint64)  { atomic.AddUint64(&c.val, n) }
func (c *Counter) Value() uint64 { return atomic.LoadUint64(&c.val) }

// Gauge 可增可减的仪表。
type Gauge struct {
	val int64
}

func (g *Gauge) Inc()         { atomic.AddInt64(&g.val, 1) }
func (g *Gauge) Dec()         { atomic.AddInt64(&g.val, -1) }
func (g *Gauge) Value() int64 { return atomic.LoadInt64(&g.val) }

// Histogram 将观测值落入预定义桶（含 +Inf）。
type Histogram struct {
	buckets []float64
	counts  []uint64
	sum     float64
	count   uint64
	mu      sync.Mutex
}

// NewHistogram 创建直方图，buckets 会被自动排序。
func NewHistogram(buckets []float64) *Histogram {
	bs := append([]float64(nil), buckets...)
	sort.Float64s(bs)
	return &Histogram{buckets: bs, counts: make([]uint64, len(bs)+1)}
}

// Observe 记录一次观测值（秒）。
func (h *Histogram) Observe(v float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sum += v
	h.count++
	for i, b := range h.buckets {
		if v <= b {
			h.counts[i]++
		}
	}
	h.counts[len(h.counts)-1]++ // +Inf 桶
}

// writeTo 将直方图以 Prometheus 格式写入 w。
// 注意：counts[i] 在 Observe 时已按桶累计（含 +Inf 桶），此处直接输出。
func (h *Histogram) writeTo(w io.Writer, name, labels string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, b := range h.buckets {
		fmt.Fprintf(w, "%s_bucket{%s,le=%q} %d\n", name, labels, formatFloat(b), h.counts[i])
	}
	fmt.Fprintf(w, "%s_bucket{%s,le=%q} %d\n", name, labels, "+Inf", h.counts[len(h.counts)-1])
	fmt.Fprintf(w, "%s_sum{%s} %s\n", name, labels, formatFloat(h.sum))
	fmt.Fprintf(w, "%s_count{%s} %d\n", name, labels, h.count)
}

// ---- 标签化集合 ----

type labeledCounter struct {
	mu sync.Mutex
	m  map[string]*Counter
}

func newLabeledCounter() *labeledCounter { return &labeledCounter{m: map[string]*Counter{}} }

func (l *labeledCounter) with(key string) *Counter {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.m[key]; ok {
		return c
	}
	c := &Counter{}
	l.m[key] = c
	return c
}

func (l *labeledCounter) snapshot() map[string]uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]uint64, len(l.m))
	for k, c := range l.m {
		out[k] = c.Value()
	}
	return out
}

type labeledHistogram struct {
	mu      sync.Mutex
	m       map[string]*Histogram
	buckets []float64
}

func newLabeledHistogram(buckets []float64) *labeledHistogram {
	return &labeledHistogram{m: map[string]*Histogram{}, buckets: buckets}
}

func (l *labeledHistogram) with(key string) *Histogram {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h, ok := l.m[key]; ok {
		return h
	}
	h := NewHistogram(l.buckets)
	l.m[key] = h
	return h
}

func (l *labeledHistogram) snapshot() map[string]*Histogram {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]*Histogram, len(l.m))
	for k, h := range l.m {
		out[k] = h
	}
	return out
}

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// ---- 指标聚合 ----

// latencyBuckets 是上游耗时直方图的桶（秒）。
var latencyBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}

// Metrics 是代理运行时收集的全部指标。
type Metrics struct {
	pulls        *labeledCounter // 标签 upstream,type
	cacheHits    Counter
	cacheMiss    Counter
	cacheBytes   Counter
	clientBytes  *labeledCounter   // 标签 client（每客户端拉取字节数）
	errors       *labeledCounter   // 标签 stage
	latency      *labeledHistogram // 标签 upstream
	active       Gauge
	buildVersion string
}

// New 创建指标聚合器。
func New() *Metrics {
	return &Metrics{
		pulls:       newLabeledCounter(),
		clientBytes: newLabeledCounter(),
		errors:      newLabeledCounter(),
		latency:     newLabeledHistogram(latencyBuckets),
	}
}

// SetBuildInfo 设置构建信息指标 dmp_build_info{version}。
func (m *Metrics) SetBuildInfo(version string) { m.buildVersion = version }

// ---- 累加方法（供 Proxy 调用）----

// IncPull 记录一次拉取请求（按上游与类型）。
func (m *Metrics) IncPull(upstream, typ string) {
	m.pulls.with(fmt.Sprintf("upstream=%q,type=%q", upstream, typ)).Inc()
}

// IncCacheHit 记录一次缓存命中（来自本地磁盘）。
func (m *Metrics) IncCacheHit() { m.cacheHits.Inc() }

// IncCacheMiss 记录一次回源（缓存未命中）。
func (m *Metrics) IncCacheMiss() { m.cacheMiss.Inc() }

// AddCacheBytes 累加回源落盘的字节数。
func (m *Metrics) AddCacheBytes(n int64) {
	if n > 0 {
		m.cacheBytes.Add(uint64(n))
	}
}

// AddClientBytes 累加某个客户端 IP 拉取的总字节数（借鉴 dqzboy 的流量统计，
// 补上 regway 此前缺失的「每客户端」可观测维度）。
func (m *Metrics) AddClientBytes(client string, n int64) {
	if n > 0 && client != "" {
		m.clientBytes.with(fmt.Sprintf("client=%q", client)).Add(uint64(n))
	}
}

// IncError 按阶段记录一次错误。
func (m *Metrics) IncError(stage string) { m.errors.with(fmt.Sprintf("stage=%q", stage)).Inc() }

// ObserveUpstream 记录一次上游请求耗时。
func (m *Metrics) ObserveUpstream(upstream string, d time.Duration) {
	m.latency.with(fmt.Sprintf("upstream=%q", upstream)).Observe(d.Seconds())
}

// IncActive / DecActive 跟踪在途请求数。
func (m *Metrics) IncActive() { m.active.Inc() }
func (m *Metrics) DecActive() { m.active.Dec() }

// Handler 返回 /metrics 的 HTTP handler（Prometheus 文本格式）。
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		m.write(w)
	})
}

func (m *Metrics) write(w io.Writer) {
	if m.buildVersion != "" {
		fmt.Fprintf(w, "# HELP dmp_build_info Build information.\n")
		fmt.Fprintf(w, "# TYPE dmp_build_info gauge\n")
		fmt.Fprintf(w, "dmp_build_info{version=%q} 1\n", m.buildVersion)
	}

	fmt.Fprintf(w, "# HELP dmp_pulls_total Total pull requests by upstream and type.\n")
	fmt.Fprintf(w, "# TYPE dmp_pulls_total counter\n")
	for labels, v := range m.pulls.snapshot() {
		fmt.Fprintf(w, "dmp_pulls_total{%s} %d\n", labels, v)
	}

	fmt.Fprintf(w, "# HELP dmp_cache_hits_total Image layers/manifests served from local disk cache.\n")
	fmt.Fprintf(w, "# TYPE dmp_cache_hits_total counter\n")
	fmt.Fprintf(w, "dmp_cache_hits_total %d\n", m.cacheHits.Value())

	fmt.Fprintf(w, "# HELP dmp_cache_misses_total Upstream fetches (cache misses).\n")
	fmt.Fprintf(w, "# TYPE dmp_cache_misses_total counter\n")
	fmt.Fprintf(w, "dmp_cache_misses_total %d\n", m.cacheMiss.Value())

	fmt.Fprintf(w, "# HELP dmp_cache_bytes_total Total bytes pulled from upstream and cached.\n")
	fmt.Fprintf(w, "# TYPE dmp_cache_bytes_total counter\n")
	fmt.Fprintf(w, "dmp_cache_bytes_total %d\n", m.cacheBytes.Value())

	fmt.Fprintf(w, "# HELP dmp_client_bytes_total Total bytes served to each client IP.\n")
	fmt.Fprintf(w, "# TYPE dmp_client_bytes_total counter\n")
	for labels, v := range m.clientBytes.snapshot() {
		fmt.Fprintf(w, "dmp_client_bytes_total{%s} %d\n", labels, v)
	}

	fmt.Fprintf(w, "# HELP dmp_errors_total Errors by stage.\n")
	fmt.Fprintf(w, "# TYPE dmp_errors_total counter\n")
	for labels, v := range m.errors.snapshot() {
		fmt.Fprintf(w, "dmp_errors_total{%s} %d\n", labels, v)
	}

	fmt.Fprintf(w, "# HELP dmp_upstream_request_duration_seconds Upstream request latency in seconds.\n")
	fmt.Fprintf(w, "# TYPE dmp_upstream_request_duration_seconds histogram\n")
	for labels, h := range m.latency.snapshot() {
		h.writeTo(w, "dmp_upstream_request_duration_seconds", labels)
	}

	fmt.Fprintf(w, "# HELP dmp_active_requests Number of in-flight requests.\n")
	fmt.Fprintf(w, "# TYPE dmp_active_requests gauge\n")
	fmt.Fprintf(w, "dmp_active_requests %d\n", m.active.Value())
}
