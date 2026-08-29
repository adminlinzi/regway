// docker-mirror-proxy 是一个部署在海外云主机的容器镜像代理加速服务。
// 国内服务器通过 `docker pull EIP/mysql:8.0` 或配置 daemon.json 镜像地址，
// 即可经本服务拉取 Docker Hub / k8s / ghcr 等海外镜像。
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"time"

	"docker-mirror-proxy/internal/cache"
	"docker-mirror-proxy/internal/config"
	"docker-mirror-proxy/internal/metrics"
	"docker-mirror-proxy/internal/registry"
	"docker-mirror-proxy/internal/version"
)

func main() {
	var (
		configPath = flag.String("config", "", "配置文件路径 (默认: ./config.yaml 或 /etc/docker-mirror-proxy/config.yaml)")
		showVer    = flag.Bool("version", false, "打印版本信息并退出")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("docker-mirror-proxy %s (commit %s, built %s)\n", version.Version, version.Commit, version.Date)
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

	srv := &http.Server{
		Addr:         cfg.Server.Listen,
		Handler:      mux,
		ReadTimeout:  60 * time.Second,
		WriteTimeout: 30 * time.Minute,
	}

	if cfg.Server.TLS.Enabled {
		log.Printf("docker-mirror-proxy %s 监听 https://%s", version.Version, cfg.Server.Listen)
		log.Fatal(srv.ListenAndServeTLS(cfg.Server.TLS.CertFile, cfg.Server.TLS.KeyFile))
	}
	log.Printf("docker-mirror-proxy %s 监听 http://%s", version.Version, cfg.Server.Listen)
	log.Fatal(srv.ListenAndServe())
}
