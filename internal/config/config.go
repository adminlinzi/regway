// Package config 负责加载与解析 regway 的配置。
//
// 设计要点：
//   - 配置以 YAML 为主，敏感项（如 Docker Hub 凭证）通过环境变量注入，避免写入文件。
//   - 所有字段均可省略，省略时使用内置默认值，保证「零配置即可运行」。
//   - 上游仓库（upstreams）不填时使用内置默认列表；填写后按 name 覆盖 / 追加。
package config

import (
	"fmt"
	"os"
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Config 是顶层配置结构。
type Config struct {
	Server    ServerConfig     `yaml:"server"`
	Cache     CacheConfig      `yaml:"cache"`
	Upstreams []UpstreamConfig `yaml:"upstreams"`
	Allowlist []string         `yaml:"allowlist"`
}

// ServerConfig 描述监听、TLS 与访问日志。
type ServerConfig struct {
	Listen    string        `yaml:"listen"`
	TLS       TLSConfig     `yaml:"tls"`
	Metrics   MetricsConfig `yaml:"metrics"`
	LogAccess bool          `yaml:"log_access"`
	// TrustProxyHeaders 为 true 时，才从 X-Forwarded-For / X-Real-IP 取客户端 IP。
	// 仅当 regway 位于可信反向代理之后（代理会覆盖客户端伪造的 XFF）时才应开启；
	// 直连暴露时务必保持 false，否则攻击者可伪造这些头绕过 IP 白名单。
	TrustProxyHeaders bool `yaml:"trust_proxy_headers"`
}

// MetricsConfig 描述 Prometheus 指标端点。
type MetricsConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
}

// TLSConfig 描述 HTTPS 配置。
type TLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// CacheConfig 描述磁盘缓存。
type CacheConfig struct {
	Enabled        bool   `yaml:"enabled"`
	Dir            string `yaml:"dir"`
	MaxSizeMB      int64  `yaml:"max_size_mb"`
	ManifestTTLMin int    `yaml:"manifest_ttl_minutes"`
}

// UpstreamConfig 描述一个上游仓库。
// AuthUser / AuthPass 仅由环境变量填充，yaml:"-" 保证不会被写入 YAML。
type UpstreamConfig struct {
	Name     string `yaml:"name"`
	Registry string `yaml:"registry"`

	// 以下字段由环境变量注入（见 applyEnv），不出现于 YAML。
	AuthUser string `yaml:"-"`
	AuthPass string `yaml:"-"`
}

// DefaultUpstreams 返回内置的常用海外上游仓库。
// name 为镜像名中的「注册域」，registry 为实际 API 主机。
func DefaultUpstreams() []UpstreamConfig {
	return []UpstreamConfig{
		{Name: "docker.io", Registry: "registry-1.docker.io"},
		{Name: "registry.k8s.io", Registry: "registry.k8s.io"},
		{Name: "k8s.gcr.io", Registry: "registry.k8s.io"},
		{Name: "gcr.io", Registry: "gcr.io"},
		{Name: "ghcr.io", Registry: "ghcr.io"},
		{Name: "quay.io", Registry: "quay.io"},
		{Name: "mcr.microsoft.com", Registry: "mcr.microsoft.com"},
		{Name: "public.ecr.aws", Registry: "public.ecr.aws"},
	}
}

// ResolvePath 解析配置文件路径，优先级：命令行 > 环境变量 > 常见位置。
func ResolvePath(flagPath string) string {
	if flagPath != "" {
		return flagPath
	}
	if v := os.Getenv("CONFIG_FILE"); v != "" {
		return v
	}
	for _, p := range []string{"./config.yaml", "/etc/regway/config.yaml"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// Load 加载并合并配置。path 为空或文件不存在时，仅使用默认值。
func Load(path string) (*Config, error) {
	cfg := &Config{
		Server: ServerConfig{
			Listen:            ":8080",
			LogAccess:         true,
			TrustProxyHeaders: false,
			Metrics:           MetricsConfig{Enabled: true, Path: "/metrics"},
		},
		Cache: CacheConfig{
			Enabled:        true,
			Dir:            "./cache",
			MaxSizeMB:      10240,
			ManifestTTLMin: 60,
		},
	}

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				return nil, fmt.Errorf("读取配置文件失败: %w", err)
			}
			// 文件不存在：使用默认值
		} else {
			if err := yaml.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("解析配置文件失败: %w", err)
			}
		}
	}

	applyEnv(cfg)
	return cfg, nil
}

// applyEnv 用环境变量覆盖 / 补充配置。
func applyEnv(cfg *Config) {
	if v := os.Getenv("LISTEN"); v != "" {
		cfg.Server.Listen = v
	}
	if v := os.Getenv("CACHE_DIR"); v != "" {
		cfg.Cache.Dir = v
	}
	if v := os.Getenv("CACHE_MAX_SIZE_MB"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			cfg.Cache.MaxSizeMB = n
		}
	}
	if v := os.Getenv("METRICS_ENABLED"); v != "" {
		cfg.Server.Metrics.Enabled = v == "true" || v == "1"
	}
	if v := os.Getenv("METRICS_PATH"); v != "" {
		cfg.Server.Metrics.Path = v
	}
	if v := os.Getenv("LOG_ACCESS"); v != "" {
		cfg.Server.LogAccess = v == "true" || v == "1"
	}
	if v := os.Getenv("TRUST_PROXY_HEADERS"); v != "" {
		cfg.Server.TrustProxyHeaders = v == "true" || v == "1"
	}

	// 1) Docker Hub 便捷别名
	user, pass := os.Getenv("DOCKERHUB_USERNAME"), os.Getenv("DOCKERHUB_PASSWORD")
	if user != "" && pass != "" {
		for i := range cfg.Upstreams {
			if cfg.Upstreams[i].Name == "docker.io" {
				cfg.Upstreams[i].AuthUser = user
				cfg.Upstreams[i].AuthPass = pass
			}
		}
	}
	// 2) 通用机制：DMP_AUTH_<NAME_UPPER>_USER / _PASS，NAME 中非法字符替换为 _
	re := regexp.MustCompile(`[^A-Z0-9]+`)
	for i := range cfg.Upstreams {
		key := "DMP_AUTH_" + re.ReplaceAllString(cfg.Upstreams[i].Name, "_") + "_USER"
		if u := os.Getenv(key); u != "" {
			cfg.Upstreams[i].AuthUser = u
			cfg.Upstreams[i].AuthPass = os.Getenv(key[:len(key)-4] + "PASS")
		}
	}
}
