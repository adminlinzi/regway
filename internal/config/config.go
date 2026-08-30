// Package config 负责加载与解析 regway 的配置。
//
// 设计要点：
//   - 配置以 YAML 为主，敏感项（如上游凭证）通过环境变量注入，避免写入文件。
//   - 所有字段均可省略，省略时使用内置默认值，保证「零配置即可运行」。
//   - 上游仓库（upstreams）不填时使用内置默认列表；填写后按 name 覆盖 / 追加。
//   - 缓存以 cache.mode 为单一开关：off（零磁盘流式）/ disk（本地盘）/ s3（对象存储）。
package config

import (
	"fmt"
	"os"
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

// 缓存模式：off=零磁盘纯流式；disk=本地磁盘；s3=对象存储（MinIO/S3/OSS 兼容）。
const (
	CacheModeOff  = "off"
	CacheModeDisk = "disk"
	CacheModeS3   = "s3"
)

// 上游鉴权方式：token=Bearer 挑战换 token（默认）；anonymous=匿名；basic=HTTP Basic。
const (
	AuthTypeToken     = "token"
	AuthTypeAnonymous = "anonymous"
	AuthTypeBasic     = "basic"
)

// 限流模式：reject=超限制直接 429；delay=按速度延迟处理。
const (
	RateLimitReject = "reject"
	RateLimitDelay  = "delay"
)

// Config 是顶层配置结构。
type Config struct {
	Server    ServerConfig     `yaml:"server"`
	Cache     CacheConfig      `yaml:"cache"`
	Proxy     ProxyConfig      `yaml:"proxy"`
	Ratelimit RatelimitConfig  `yaml:"ratelimit"`
	Upstreams []UpstreamConfig `yaml:"upstreams"`
	Allowlist []string         `yaml:"allowlist"`
}

// ServerConfig 描述监听、TLS 与访问日志。
type ServerConfig struct {
	Listen      string        `yaml:"listen"`
	TLS         TLSConfig     `yaml:"tls"`
	Metrics     MetricsConfig `yaml:"metrics"`
	LogAccess   bool          `yaml:"log_access"`
	AdminListen string        `yaml:"admin_listen"` // 管理端口（独立于代理端口），用于热重载，默认不启用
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

// CacheConfig 描述缓存。mode 为单一开关；s3 仅在 mode=s3 时生效。
type CacheConfig struct {
	Enabled        bool     `yaml:"enabled"`     // 兼容旧配置：由 mode 推导；off 时为 false
	Mode           string   `yaml:"mode"`        // off | disk | s3（空时由 enabled 推导）
	Dir            string   `yaml:"dir"`         // 本地缓存目录（disk 模式）
	MaxSizeMB      int64    `yaml:"max_size_mb"` // 缓存上限(MB)，disk 模式按 LRU 淘汰
	ManifestTTLMin int      `yaml:"manifest_ttl_minutes"`
	S3             S3Config `yaml:"s3"` // mode=s3 时的对象存储配置
}

// S3Config 描述对象存储后端（兼容 S3 / MinIO / 阿里云 OSS / 华为云 OBS 等）。
type S3Config struct {
	Endpoint        string `yaml:"endpoint"`       // 如 https://s3.amazonaws.com 或 http://minio:9000
	Region          string `yaml:"region"`         // 如 us-east-1
	Bucket          string `yaml:"bucket"`         // 缓存桶名
	Prefix          string `yaml:"prefix"`         // 对象键前缀（可选）
	AccessKeyID     string `yaml:"access_key_id"`  // 由环境变量注入，yaml 中不写明文
	SecretAccessKey string `yaml:"-"`              // 由环境变量注入，绝不入 YAML
	UsePathStyle    bool   `yaml:"use_path_style"` // MinIO 等自建服务需 true
}

// ProxyConfig 描述代理层行为开关。
type ProxyConfig struct {
	// RedirectBlobLinks 为 true 时，blob 缓存未命中将 307 重定向到上游 URL，
	// 本机不再搬运字节（大幅度降低带宽与内存压力）。
	// 注意：仅建议对「公开」上游开启；私有仓库开启后客户端直连上游会丢失服务端凭证。
	RedirectBlobLinks bool `yaml:"redirect_blob_links"`
	// S3PresignRedirect 为 true 且缓存后端为 s3 时，blob 缓存命中将 307 重定向到
	// 对象存储的预签名 GET URL，客户端直接从 S3 / MinIO / OSS / OBS 拉取字节，
	// 网关不再搬运数据（进一步降低带宽与内存压力）。
	// 仅 s3 模式生效；disk 模式缓存命中仍由网关流式返回（磁盘文件没有公开可访问的 URL）。
	// 注意：预签名 URL 指向对象存储，需确保客户端具备访问该对象存储的网络条件（可达、已授权）。
	S3PresignRedirect bool `yaml:"s3_presign_redirect"`
}

// RatelimitConfig 描述基础限流（请求速率）。
type RatelimitConfig struct {
	Enabled   bool   `yaml:"enabled"`
	PerIPRPS  int    `yaml:"per_ip_rps"` // 每 IP 每秒最大请求数（0=不限）
	GlobalRPS int    `yaml:"global_rps"` // 全局每秒最大请求数（0=不限）
	Mode      string `yaml:"mode"`       // reject(默认) | delay
}

// UpstreamConfig 描述一个上游仓库。
// AuthUser / AuthPass 仅由环境变量填充，yaml:"-" 保证不会被写入 YAML。
// AuthType 控制向上游鉴权的方式：token（默认）/ anonymous / basic。
type UpstreamConfig struct {
	Name     string `yaml:"name"`
	Registry string `yaml:"registry"`
	AuthType string `yaml:"auth_type"` // token | anonymous | basic

	// 以下字段由环境变量注入（见 applyEnv），不出现于 YAML。
	AuthUser string `yaml:"-"`
	AuthPass string `yaml:"-"`
}

// DefaultUpstreams 返回内置的常用海外上游仓库。
// name 为镜像名中的「注册域」，registry 为实际 API 主机。
func DefaultUpstreams() []UpstreamConfig {
	return []UpstreamConfig{
		{Name: "docker.io", Registry: "registry-1.docker.io", AuthType: AuthTypeToken},
		{Name: "registry.k8s.io", Registry: "registry.k8s.io", AuthType: AuthTypeToken},
		{Name: "k8s.gcr.io", Registry: "registry.k8s.io", AuthType: AuthTypeToken},
		{Name: "gcr.io", Registry: "gcr.io", AuthType: AuthTypeToken},
		{Name: "ghcr.io", Registry: "ghcr.io", AuthType: AuthTypeToken},
		{Name: "quay.io", Registry: "quay.io", AuthType: AuthTypeToken},
		{Name: "mcr.microsoft.com", Registry: "mcr.microsoft.com", AuthType: AuthTypeToken},
		{Name: "public.ecr.aws", Registry: "public.ecr.aws", AuthType: AuthTypeToken},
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
		// 注意：此处刻意不预置 Mode，留空交由 normalizeConfig 依据 Enabled 推导，
		// 否则旧配置里的 `cache.enabled: false` 会被预置值覆盖，导致缓存被静默启用。
		Cache: CacheConfig{
			Enabled:        true,
			Dir:            "./cache",
			MaxSizeMB:      10240,
			ManifestTTLMin: 60,
		},
		Proxy:     ProxyConfig{RedirectBlobLinks: false},
		Ratelimit: RatelimitConfig{Enabled: false, Mode: RateLimitReject},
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

	normalizeConfig(cfg)
	applyEnv(cfg)
	return cfg, nil
}

// normalizeConfig 推导缓存模式、补齐默认值、校验枚举值。
func normalizeConfig(cfg *Config) {
	// 缓存模式推导：mode 优先；为空时由 enabled 推导（向后兼容）。
	switch cfg.Cache.Mode {
	case "":
		if cfg.Cache.Enabled {
			cfg.Cache.Mode = CacheModeDisk
		} else {
			cfg.Cache.Mode = CacheModeOff
		}
	case CacheModeOff, CacheModeDisk, CacheModeS3:
		// 合法
	default:
		cfg.Cache.Mode = CacheModeDisk
	}
	// enabled 与 mode 保持一致：off 即不缓存；disk/s3 即启用缓存。
	cfg.Cache.Enabled = cfg.Cache.Mode != CacheModeOff

	// 上游鉴权方式默认值
	for i := range cfg.Upstreams {
		if cfg.Upstreams[i].AuthType == "" {
			cfg.Upstreams[i].AuthType = AuthTypeToken
		}
	}

	// 限流模式默认 reject
	if cfg.Ratelimit.Mode == "" {
		cfg.Ratelimit.Mode = RateLimitReject
	}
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
	if v := os.Getenv("CACHE_MODE"); v != "" {
		cfg.Cache.Mode = v
		normalizeConfig(cfg)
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
	if v := os.Getenv("ADMIN_LISTEN"); v != "" {
		cfg.Server.AdminListen = v
	}

	// S3 对象存储凭证（mode=s3 时使用）
	if v := os.Getenv("S3_ENDPOINT"); v != "" {
		cfg.Cache.S3.Endpoint = v
	}
	if v := os.Getenv("S3_REGION"); v != "" {
		cfg.Cache.S3.Region = v
	}
	if v := os.Getenv("S3_BUCKET"); v != "" {
		cfg.Cache.S3.Bucket = v
	}
	if v := os.Getenv("S3_PREFIX"); v != "" {
		cfg.Cache.S3.Prefix = v
	}
	if v := os.Getenv("S3_ACCESS_KEY_ID"); v != "" {
		cfg.Cache.S3.AccessKeyID = v
	}
	if v := os.Getenv("S3_SECRET_ACCESS_KEY"); v != "" {
		cfg.Cache.S3.SecretAccessKey = v
	}
	if v := os.Getenv("S3_USE_PATH_STYLE"); v != "" {
		cfg.Cache.S3.UsePathStyle = v == "true" || v == "1"
	}

	if v := os.Getenv("REDIRECT_BLOB_LINKS"); v != "" {
		cfg.Proxy.RedirectBlobLinks = v == "true" || v == "1"
	}
	if v := os.Getenv("S3_PRESIGN_REDIRECT"); v != "" {
		cfg.Proxy.S3PresignRedirect = v == "true" || v == "1"
	}

	if v := os.Getenv("RATELIMIT_ENABLED"); v != "" {
		cfg.Ratelimit.Enabled = v == "true" || v == "1"
	}
	if v := os.Getenv("RATELIMIT_PER_IP_RPS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Ratelimit.PerIPRPS = n
		}
	}
	if v := os.Getenv("RATELIMIT_GLOBAL_RPS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Ratelimit.GlobalRPS = n
		}
	}
	if v := os.Getenv("RATELIMIT_MODE"); v != "" {
		cfg.Ratelimit.Mode = v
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
