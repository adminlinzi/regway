// regway 是一个部署在海外云主机的容器镜像代理加速服务。
// 国内服务器通过 `docker pull EIP/busybox:1.38.0` 或配置 daemon.json 镜像地址，
// 即可经本服务拉取 Docker Hub / k8s / ghcr 等海外镜像。
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"regway/internal/cache"
	"regway/internal/config"
	"regway/internal/metrics"
	"regway/internal/registry"
	"regway/internal/version"
)

func main() {
	var (
		configPath = flag.String("config", "", "配置文件路径 (默认: ./config.yaml 或 /etc/regway/config.yaml)")
		showVer    = flag.Bool("version", false, "打印版本信息并退出")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("regway %s (commit %s, built %s)\n", version.Version, version.Commit, version.Date)
		return
	}

	cfgPath := config.ResolvePath(*configPath)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}

	c := cache.NewFromConfig(cfg.Cache)
	m := metrics.New()
	m.SetBuildInfo(version.Version)

	printStartupSummary(cfg, cfgPath)

	proxy := registry.NewProxy(cfg, c, m)

	mux := http.NewServeMux()
	mux.Handle("/v2", proxy)
	mux.Handle("/v2/", proxy)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	if cfg.Server.Metrics.Enabled && cfg.Server.Metrics.Path != "" {
		mux.Handle(cfg.Server.Metrics.Path, m.Handler())
	}

	var handler http.Handler = mux
	if cfg.Server.LogAccess {
		handler = accessLogMiddleware(handler, m)
	}

	srv := &http.Server{
		Addr:         cfg.Server.Listen,
		Handler:      handler,
		ReadTimeout:  60 * time.Second,
		WriteTimeout: 30 * time.Minute,
	}

	// 热重载：SIGHUP 或管理端口 POST /reload 触发，不中断在途请求。
	setupReload(cfgPath, proxy)

	// 可选的独立管理端口（不受代理层 allowlist 限制，便于随时改配置）。
	if cfg.Server.AdminListen != "" {
		warnIfAdminExposed(cfg.Server.AdminListen)
		go runAdminServer(cfgPath, proxy, cfg.Server.AdminListen)
	}

	if cfg.Server.TLS.Enabled {
		log.Printf("regway %s 监听 https://%s", version.Version, cfg.Server.Listen)
		log.Fatal(srv.ListenAndServeTLS(cfg.Server.TLS.CertFile, cfg.Server.TLS.KeyFile))
	}
	log.Printf("regway %s 监听 http://%s", version.Version, cfg.Server.Listen)
	log.Fatal(srv.ListenAndServe())
}

// setupReload 注册 SIGHUP 信号处理，重新加载配置文件并热重载代理。
func setupReload(cfgPath string, proxy *registry.Proxy) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP)
	go func() {
		for range sig {
			reloadConfig(cfgPath, proxy)
		}
	}()
}

func reloadConfig(cfgPath string, proxy *registry.Proxy) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Printf("[reload] 配置加载失败，保持旧配置: %v", err)
		return
	}
	proxy.Reload(cfg)
}

// warnIfAdminExposed 在管理端口绑定到「非回环 / 非内网」地址时启动告警。
//
// 管理端口提供 POST /reload，可让调用方重新加载配置；且它刻意不受代理层
// allowlist 约束（否则改坏了白名单会把自己锁在门外）。因此一旦监听在公网或
// 通配地址，等同于把「修改本服务配置」的能力暴露给任何能连上该端口的人。
// 这里只告警不阻断：有些部署确实需要在内网其它机器上运维，由管理员自行判断。
func warnIfAdminExposed(addr string) {
	if addr == "" {
		return
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		log.Printf("[WARN] 管理端口 %q 监听在通配地址，任何可访问该端口者均可触发配置热重载；建议改为 127.0.0.1 或内网地址", addr)
		return
	}
	if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() && !ip.IsPrivate() {
		log.Printf("[WARN] 管理端口 %q 监听在公网地址 %s，建议仅监听回环(127.0.0.1)或内网地址", addr, host)
	}
}

// runAdminServer 启动独立管理端口，提供热重载入口。
func runAdminServer(cfgPath string, proxy *registry.Proxy, addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/reload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		reloadConfig(cfgPath, proxy)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("reloaded"))
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadTimeout: 10 * time.Second}
	log.Printf("regway 管理端口监听 http://%s", addr)
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("管理端口退出: %v", err)
	}
}

// printStartupSummary 在启动时打印配置摘要，便于排查。
func printStartupSummary(cfg *config.Config, cfgPath string) {
	log.Printf("[startup] config=%s log_access=%v tls=%v trust_proxy_headers=%v", cfgPath, cfg.Server.LogAccess, cfg.Server.TLS.Enabled, cfg.Server.TrustProxyHeaders)
	log.Printf("[startup] cache mode=%s dir=%s max_size_mb=%d", cfg.Cache.Mode, cfg.Cache.Dir, cfg.Cache.MaxSizeMB)
	log.Printf("[startup] proxy redirect_blob_links=%v ratelimit=%v", cfg.Proxy.RedirectBlobLinks, cfg.Ratelimit.Enabled)
	log.Printf("[startup] upstreams=%d allowlist=%d metrics=%s admin=%s",
		len(cfg.Upstreams), len(cfg.Allowlist),
		func() string {
			if cfg.Server.Metrics.Enabled {
				return cfg.Server.Metrics.Path
			}
			return "disabled"
		}(),
		func() string {
			if cfg.Server.AdminListen != "" {
				return cfg.Server.AdminListen
			}
			return "disabled"
		}())
	if len(cfg.Allowlist) > 0 {
		log.Printf("[startup] allowlist entries: %v", cfg.Allowlist)
	}
}

// responseRecorder 用于捕获响应状态码与字节数。
type responseRecorder struct {
	http.ResponseWriter
	status int
	size   int64
}

func (r *responseRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.size += int64(n)
	return n, err
}

// accessLogMiddleware 记录每个 HTTP 请求的方法、路径、客户端 IP、状态码、大小与耗时。
// 注意：每客户端拉取字节数的精确统计由 proxy 处理器记录在 dmp_client_bytes_total，
// 此处仅做访问日志，不重复累加指标（避免与 proxy 内计数翻倍）。
func accessLogMiddleware(next http.Handler, m *metrics.Metrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rr := &responseRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rr, r)
		log.Printf("ACCESS %s %s %s %s %d %d %s",
			r.Method,
			r.URL.RequestURI(),
			r.RemoteAddr,
			r.UserAgent(),
			rr.status,
			rr.size,
			time.Since(start).Round(time.Millisecond),
		)
	})
}
