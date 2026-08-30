# 配置说明

本文档详述 `config.yaml` 的全部字段、路由规则与环境变量。

## 1. 配置文件位置

优先级（从高到低）：

1. 命令行 `-config <path>`
2. 环境变量 `CONFIG_FILE`
3. 当前目录 `./config.yaml`
4. `/etc/regway/config.yaml`

文件不存在时，使用全部内置默认值（零配置即可运行）。

## 2. 字段详解

```yaml
server:
  listen: ":8080"          # 监听地址，容器内/海外主机建议 0.0.0.0:8080
  tls:
    enabled: false         # true 时启用 HTTPS（需 cert_file / key_file）
    cert_file: ""          # 证书文件路径
    key_file: ""           # 私钥文件路径
  metrics:
    enabled: true          # 暴露 Prometheus 指标端点
    path: "/metrics"       # 指标端点路径

cache:
  enabled: true            # 是否启用磁盘缓存
  dir: "./cache"           # 缓存目录
  max_size_mb: 10240       # 缓存上限(MB)，超出按 LRU 淘汰
  manifest_ttl_minutes: 60 # manifest 有效期(分钟)，tag 会移动故需 TTL

upstreams:                 # 可选，覆盖/追加上游
  - name: "registry.example.com"
    registry: "registry.example.com"

allowlist:                 # 可选，留空=允许所有
  - "203.0.113.10"
  - "10.0.0.0/8"
```

### server

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `listen` | `:8080` | 监听 address:port |
| `tls.enabled` | `false` | 启用 HTTPS |
| `tls.cert_file` | `""` | PEM 证书（HTTPS 时必填） |
| `tls.key_file` | `""` | PEM 私钥（HTTPS 时必填） |
| `metrics.enabled` | `true` | 暴露 Prometheus 指标端点 |
| `metrics.path` | `/metrics` | 指标端点路径 |

### cache

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `enabled` | `true` | 关闭后变为纯代理（不落盘） |
| `dir` | `./cache` | 缓存根目录，容器建议挂卷到 `/cache` |
| `max_size_mb` | `10240` | 上限，超出淘汰最久未访问 blob |
| `manifest_ttl_minutes` | `60` | manifest 缓存有效期 |

blob（镜像层）按 `sha256:<hex>` 永久缓存，不受 TTL 影响；manifest 因 tag 可移动，按 TTL 过期后回源刷新。

### upstreams

不填则使用内置默认列表：

| name | registry（实际 API 主机） |
| --- | --- |
| `docker.io` | `registry-1.docker.io` |
| `registry.k8s.io` | `registry.k8s.io` |
| `k8s.gcr.io` | `registry.k8s.io` |
| `gcr.io` | `gcr.io` |
| `ghcr.io` | `ghcr.io` |
| `quay.io` | `quay.io` |
| `mcr.microsoft.com` | `mcr.microsoft.com` |
| `public.ecr.aws` | `public.ecr.aws` |

追加自定义上游：

```yaml
upstreams:
  - name: "registry.example.com"   # 镜像名中的注册域
    registry: "registry.example.com"  # 实际 API 主机
```

同名条目会覆盖默认值。

### allowlist

- 留空：允许所有来源（注意带宽盗用风险）。
- 填写：仅允许列表内的 IPv4/IPv6 或 CIDR 访问。

## 3. 路由规则

代理按「仓库路径第一个分段」判定上游：

| 镜像请求（国内侧） | 解析结果 |
| --- | --- |
| `EIP/mysql:8.0` | Docker Hub `library/mysql` |
| `EIP/user/repo:tag` | Docker Hub `user/repo` |
| `EIP/docker.io/user/repo` | Docker Hub `user/repo` |
| `EIP/k8s.gcr.io/pause:3.9` | `registry.k8s.io/pause` |
| `EIP/ghcr.io/user/repo:tag` | `ghcr.io/user/repo` |

规则：首个分段含 `.` 或命中已配置上游 → 视为注册域，其余为上游仓库名；否则视为 Docker Hub（单段自动补 `library/`）。

## 4. 环境变量（覆盖/注入敏感项）

| 变量 | 作用 |
| --- | --- |
| `CONFIG_FILE` | 指定配置文件路径 |
| `LISTEN` | 覆盖监听地址 |
| `CACHE_DIR` | 覆盖缓存目录 |
| `CACHE_MAX_SIZE_MB` | 覆盖缓存上限 |
| `METRICS_ENABLED` | 覆盖指标开关（`true`/`false`） |
| `METRICS_PATH` | 覆盖指标端点路径 |
| `DOCKERHUB_USERNAME` / `DOCKERHUB_PASSWORD` | Docker Hub 账号/Token（提升限额） |
| `DMP_AUTH_<NAME>_USER` / `DMP_AUTH_<NAME>_PASS` | 任意上游凭证（`<NAME>` 为上游 name，非字母数字替换为 `_`，例如 `DOCKER_IO`） |

> 凭证只走环境变量，不写入 `config.yaml`，符合「敏感配置外置」原则。

## 5. 完整示例

```yaml
server:
  listen: ":8080"
  tls:
    enabled: false
cache:
  enabled: true
  dir: "/cache"
  max_size_mb: 20480
  manifest_ttl_minutes: 30
upstreams:
  - name: "harbor.internal"
    registry: "harbor.internal:5000"
allowlist:
  - "203.0.113.0/24"
```
