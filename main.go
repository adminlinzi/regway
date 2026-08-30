// regway 是一个部署在海外云主机的容器镜像代理加速服务。
// 国内服务器通过 `docker pull EIP/busybox:1.38.0` 或配置 daemon.json 镜像地址，
// 即可经本服务拉取 Docker Hub / k8s / ghcr 等海外镜像。
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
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

	c := cache.New(cfg.Cache.Enabled, cfg.Cache.Dir, cfg.Cache.MaxSizeMB)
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
		handler = accessLogMiddleware(handler)
	}

	srv := &http.Server{
		Addr:         cfg.Server.Listen,
		Handler:      handler,
		ReadTimeout:  60 * time.Second,
		WriteTimeout: 30 * time.Minute,
	}

	if cfg.Server.TLS.Enabled {
		log.Printf("regway %s 监听 https://%s", version.Version, cfg.Server.Listen)
		log.Fatal(srv.ListenAndServeTLS(cfg.Server.TLS.CertFile, cfg.Server.TLS.KeyFile))
	}
	log.Printf("regway %s 监听 http://%s", version.Version, cfg.Server.Listen)
	log.Fatal(srv.ListenAndServe())
}

// printStartupSummary 在启动时打印配置摘要，便于排查。
func printStartupSummary(cfg *config.Config, cfgPath string) {
	log.Printf("[startup] config=%s log_access=%v tls=%v trust_proxy_headers=%v", cfgPath, cfg.Server.LogAccess, cfg.Server.TLS.Enabled, cfg.Server.TrustProxyHeaders)
	log.Printf("[startup] cache enabled=%v dir=%s max_size_mb=%d", cfg.Cache.Enabled, cfg.Cache.Dir, cfg.Cache.MaxSizeMB)
	log.Printf("[startup] upstreams=%d allowlist=%d metrics=%s",
		len(cfg.Upstreams), len(cfg.Allowlist), func() string {
			if cfg.Server.Metrics.Enabled {
				return cfg.Server.Metrics.Path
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
func accessLogMiddleware(next http.Handler) http.Handler {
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
