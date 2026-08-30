# 配置说明

本文档详述 `config.yaml` 的全部字段、HTTP 与 HTTPS 两种模式的完整配置示例、路由规则与环境变量。

---

## 1. 配置文件位置

优先级（从高到低）：

1. 命令行 `-config <path>`
2. 环境变量 `CONFIG_FILE`
3. 当前目录 `./config.yaml`
4. `/etc/regway/config.yaml`

文件不存在时，使用全部内置默认值（零配置即可运行，默认是 HTTP 模式监听 `:8080`）。

---

## 2. 字段详解

### server

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `listen` | `:8080` | 监听 `address:port`。容器内/云主机建议 `:8080` 或 `0.0.0.0:8080`；仅监听指定网卡时写 `192.0.2.1:8080` |
| `log_access` | `true` | 打印 HTTP 访问日志与代理处理日志；设为 `false` 关闭 |
| `tls.enabled` | `false` | 启用 HTTPS。为 `true` 时必须同时提供 `cert_file` 与 `key_file` |
| `tls.cert_file` | `""` | PEM 证书文件路径（HTTPS 时必填，含完整证书链） |
| `tls.key_file` | `""` | PEM 私钥文件路径（HTTPS 时必填） |
| `metrics.enabled` | `true` | 暴露 Prometheus 指标端点 |
| `metrics.path` | `/metrics` | 指标端点路径 |

### cache

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `enabled` | `true` | 关闭后变为纯代理（不落盘） |
| `dir` | `./cache` | 缓存根目录。容器建议挂卷到 `/cache`；二进制建议 `/var/cache/regway` |
| `max_size_mb` | `10240` | 缓存上限（MB），超出后淘汰最久未访问的 blob |
| `manifest_ttl_minutes` | `60` | manifest 缓存有效期（分钟） |

> blob（镜像层）按 `sha256:<hex>` 永久缓存，不受 TTL 影响；manifest 因 tag 可移动，按 TTL 过期后回源刷新。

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
  - name: "registry.example.com"      # 镜像名中的注册域
    registry: "registry.example.com"  # 实际 API 主机
```

同名条目会覆盖默认值。

> **安全模型（重要）**：regway 只代理「内置默认列表 + 你显式配置的 `upstreams`」中的注册域。
> 任何**未配置**的注册域（即便在镜像名里写成 `host/repo` 形式）都会被**拒绝（返回 404）**，
> 不会像早期版本那样「best-effort 代为转发」。这是为防止本服务被当作**开放代理 / SSRF 跳板**
> （例如被用来访问云厂商元数据服务 `169.254.169.254`、内网地址等）。
> 因此：**需要代理某个新 registry，请务必在 `upstreams` 中显式追加**，否则请求会被 404 拒绝。

### allowlist

- 留空：允许所有来源（注意带宽盗用风险）。
- 填写：仅允许列表内的 IPv4/IPv6 或 CIDR 访问，其余直接返回 403。

### trust_proxy_headers（IP 白名单相关，安全敏感）

- 作用：控制 IP 白名单判定时**是否信任**客户端发来的 `X-Forwarded-For` / `X-Real-IP` 头。
- 默认值：`false`（安全）。直连暴露时务必保持 `false`，此时一律按 TCP 对端地址（`RemoteAddr`）判定，伪造的代理头无法绕过白名单。
- 仅当 regway 位于**可信反向代理 / 负载均衡之后**（代理会覆盖客户端伪造的 `X-Forwarded-For`，并写入真实客户端 IP）时才设 `true`。
- 如果前置是 LB 导致所有来源 IP 都收敛成 LB 的 IP，则必须开启此项 + 在可信代理后才信任 `XFF`，否则白名单会失效。
- 对应环境变量：`TRUST_PROXY_HEADERS=true|false`。

> 建议组合：云安全组（或防火墙）做网络层主防线 + regway `allowlist` 做应用层纵深；`trust_proxy_headers` 仅在确认处于可信代理之后才开启。

---

## 3. HTTP 模式完整配置示例

**适用场景**：默认且最简单的方式。直接用海外主机 EIP 访问，无需域名与证书。国内侧需要在 Docker/Podman/containerd 里把该地址标记为 insecure registry。

### 3.1 完整 `config.yaml`

```yaml
server:
  listen: ":8080"          # 监听 8080，容器内与宿主机端口映射 8080:8080
  log_access: true         # 打印访问日志，便于排查
  tls:
    enabled: false         # HTTP 模式，不需要证书
    cert_file: ""
    key_file: ""
  metrics:
    enabled: true
    path: "/metrics"

cache:
  enabled: true            # 启用磁盘缓存
  dir: "/cache"            # 容器内路径，由 compose 挂载到宿主机 ./cache
  max_size_mb: 10240       # 缓存上限 10 GB
  manifest_ttl_minutes: 60 # manifest 1 小时过期后回源刷新

# upstreams 省略，使用内置 8 个默认上游
# allowlist 省略，允许所有来源（公网部署建议配置，见 3.3）
```

### 3.2 配套 `deploy/docker-compose.yml`

```yaml
services:
  mirror:
    image: ghcr.io/<你的GitHub用户名或组织>/regway:latest
    container_name: regway
    restart: unless-stopped
    ports:
      - "8080:8080"
    environment:
      LISTEN: ":8080"
      CACHE_DIR: "/cache"
      CACHE_MAX_SIZE_MB: "10240"
      LOG_ACCESS: "true"
    volumes:
      - ./cache:/cache
      - ./config.yaml:/etc/regway/config.yaml:ro
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "-", "http://localhost:8080/healthz"]
      interval: 30s
      timeout: 5s
      retries: 3
```

### 3.3 HTTP 模式下的客户端配置

因为走明文 HTTP，客户端必须把该地址标记为 **insecure registry**（否则会尝试 HTTPS 导致超时或 x509 错误）。

- **Docker**：`/etc/docker/daemon.json` 加 `"insecure-registries": ["<EIP>:8080"]`
- **containerd**：`hosts.toml` 里 host 写成 `http://<EIP>:8080`
- **Podman**：`registries.conf` 里该 registry 设 `insecure = true`，或拉取时加 `--tls-verify=false`

具体命令见 [docs/usage.md](docs/usage.md)。

### 3.4 公网部署建议：加白名单

```yaml
server:
  listen: ":8080"
allowlist:
  - "203.0.113.10"      # 单 IP
  - "198.51.100.0/24"   # 网段
  - "2001:db8::/32"     # IPv6 网段
```

填写后仅列表内来源可访问，其余返回 403，从源头防止被蹭带宽。

---

## 4. HTTPS 模式完整配置示例

**适用场景**：域名 + 受信证书。国内侧无需配置 `insecure-registries`，直接 `https://域名:端口` 拉取，更规范也更安全。需要你为 EIP 绑定一个域名并准备 TLS 证书。

### 4.1 前置条件

1. 域名（如 `mirror.example.com`）A 记录指向海外主机 EIP。
2. 证书文件：`fullchain.pem`（含完整证书链）与 `privkey.pem`（私钥）。
   - 推荐使用 Let's Encrypt：`certbot certonly --standalone -d mirror.example.com`，产出在 `/etc/letsencrypt/live/mirror.example.com/`。
3. 安全组放行 HTTPS 端口（示例用 `8443`）。

### 4.2 完整 `config.yaml`

```yaml
server:
  listen: ":8443"                                    # HTTPS 监听端口
  log_access: true
  tls:
    enabled: true                                    # 启用 HTTPS
    cert_file: "/etc/regway/tls/fullchain.pem"       # 容器内证书路径
    key_file: "/etc/regway/tls/privkey.pem"          # 容器内私钥路径
  metrics:
    enabled: true
    path: "/metrics"

cache:
  enabled: true
  dir: "/cache"
  max_size_mb: 51200        # 生产建议更大，如 50 GB
  manifest_ttl_minutes: 60

allowlist:
  - "203.0.113.0/24"        # 建议配置，防蹭带宽
```

### 4.3 配套 `deploy/docker-compose.yml`

关键差异：端口改为 `8443:8443`、把证书目录挂进容器、`healthcheck` 也指向 8443。

```yaml
services:
  mirror:
    image: ghcr.io/<你的GitHub用户名或组织>/regway:latest
    container_name: regway
    restart: unless-stopped
    ports:
      - "8443:8443"
    environment:
      LISTEN: ":8443"          # 必须与 config.yaml 的 server.listen 一致
      CACHE_DIR: "/cache"
      CACHE_MAX_SIZE_MB: "51200"
      LOG_ACCESS: "true"
    volumes:
      - ./cache:/cache
      - ./config.yaml:/etc/regway/config.yaml:ro
      - ./tls:/etc/regway/tls:ro   # 宿主机 ./tls 下放 fullchain.pem 与 privkey.pem
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "-", "http://localhost:8443/healthz"]
      interval: 30s
      timeout: 5s
      retries: 3
```

> 宿主机准备证书目录：
> ```bash
> mkdir -p ./tls
> cp /etc/letsencrypt/live/mirror.example.com/fullchain.pem ./tls/
> cp /etc/letsencrypt/live/mirror.example.com/privkey.pem   ./tls/
> ```

### 4.4 HTTPS 模式下的客户端配置

证书**受信**（Let's Encrypt 等公共 CA 签发）时，客户端无需任何额外配置：

```bash
docker pull mirror.example.com:8443/busybox:1.38.0
```

证书**自签**时，仍需按 HTTP 模式那样标记 insecure，或把自签 CA 加入系统信任链。

### 4.5 HTTP 与 HTTPS 模式对比

| 对比项 | HTTP（默认） | HTTPS（域名 + 证书） |
| --- | --- | --- |
| 需要域名 | 否 | 是 |
| 需要证书 | 否 | 是 |
| 客户端配置 | 必须配 insecure-registries | 受信证书时无需配置 |
| 防中间人 | 弱（依赖 digest 校验） | 强 |
| 推荐场景 | 快速验证、内部可信网络 | 生产、公网长期使用 |

---

## 5. 路由规则

代理按「仓库路径第一个分段」判定上游：

| 镜像请求（国内侧） | 解析结果 |
| --- | --- |
| `EIP/busybox:1.38.0` | Docker Hub `library/busybox` |
| `EIP/user/repo:tag` | Docker Hub `user/repo` |
| `EIP/docker.io/user/repo` | Docker Hub `user/repo` |
| `EIP/k8s.gcr.io/pause:3.9` | `registry.k8s.io/pause` |
| `EIP/ghcr.io/user/repo:tag` | `ghcr.io/user/repo` |
| `EIP/unknown.registry.io/foo` | **拒绝（404，未配置的注册域不代理）** |

规则：

- 首个分段**命中内置 / 已配置上游** → 视为注册域，其余为上游仓库名。
- 首个分段含 `.` 但**未配置** → **拒绝代理（返回 404）**，不向上游转发（防开放代理 / SSRF）。
- 首个分段**不含 `.`** → 视为 Docker Hub（单段自动补 `library/`）。

---

## 6. 环境变量（覆盖/注入敏感项）

| 变量 | 作用 |
| --- | --- |
| `CONFIG_FILE` | 指定配置文件路径 |
| `LISTEN` | 覆盖监听地址 |
| `CACHE_DIR` | 覆盖缓存目录 |
| `CACHE_MAX_SIZE_MB` | 覆盖缓存上限 |
| `LOG_ACCESS` | 覆盖访问日志开关（`true`/`false`） |
| `METRICS_ENABLED` | 覆盖指标开关（`true`/`false`） |
| `METRICS_PATH` | 覆盖指标端点路径 |
| `DOCKERHUB_USERNAME` / `DOCKERHUB_PASSWORD` | Docker Hub 账号/Token（提升限额） |
| `DMP_AUTH_<NAME>_USER` / `DMP_AUTH_<NAME>_PASS` | 任意上游凭证（`<NAME>` 为上游 name，非字母数字替换为 `_`，例如 `DOCKER_IO`） |

> 凭证只走环境变量，不写入 `config.yaml`，符合「敏感配置外置」原则。

私有上游鉴权示例（`registry.example.com`）：

```bash
export DMP_AUTH_REGISTRY_EXAMPLE_COM_USER="ci"
export DMP_AUTH_REGISTRY_EXAMPLE_COM_PASS="s3cr3t"
```

---

## 7. 其他常用配置组合

### 7.1 关闭缓存的纯代理模式

```yaml
server:
  listen: ":8080"
cache:
  enabled: false
```

每次都回源、不落盘。适合临时调试或磁盘紧张时。

### 7.2 追��私有 Harbor 并鉴权

```yaml
server:
  listen: ":8080"
upstreams:
  - name: "harbor.internal"
    registry: "harbor.internal:5000"
```

配合环境变量 `DMP_AUTH_HARBOR_INTERNAL_USER/PASS` 注入凭证。

### 7.3 高缓存容量生产配置

```yaml
server:
  listen: ":8080"
cache:
  enabled: true
  dir: "/cache"
  max_size_mb: 102400      # 100 GB
  manifest_ttl_minutes: 30 # tag 更新频繁时缩短 TTL
allowlist:
  - "203.0.113.0/24"
```

---

## 8. 安全加固说明

regway 在设计上默认「安全优先」。以下是与部署安全相关的关键加固项，建议部署前通读。

### 8.1 仅代理已配置的注册域（防开放代理 / SSRF）

- 代理只转发**内置 8 个默认上游**与**你在 `upstreams` 中显式配置**的注册域。
- 任何未配置的注册域（含点的未知主机）一律**拒绝，返回 404**，不会代为向上游发起请求。
- 这一限制消除了「开放代理 / SSRF 跳板」风险：否则攻击者可借未知主机让本服务访问任意
  HTTPS 端点，例如云厂商元数据服务 `169.254.169.254`、内网地址 `192.168.x.x` 等。
- **部署影响**：若需代理某个新 registry（私有 Harbor、自建仓库等），必须在 `upstreams` 中追加，
  否则请求会被 404 拒绝。这是预期的安全行为，不是故障。

### 8.2 blob digest 强制校验（防路径穿越）

- 缓存写入前，blob 的 digest 会按 OCI 规范严格校验：`^[a-z0-9]+:[a-zA-Z0-9=_-]+$`。
- 该正则天然排除 `/` 与 `..`，并在此之外额外做「最终路径必须位于缓存目录内」的兜底校验。
- 任何非法 digest（如 `sha256:../../etc/passwd`）在 HTTP 层直接返回 **400**，
  既不会写入磁盘，也绝无路径穿越可能。
- 校验函数 `cache.IsValidDigest` 同时被传输层（`proxy.handleBlob`）与缓存层（`cache.blobPath`）
  复用，形成**双层拦截**。

### 8.3 IP 白名单与代理头信任（防御纵深）

- `allowlist`：应用层 IP/CIDR 白名单，未命中返回 403。
- `trust_proxy_headers`：控制是否信任 `X-Forwarded-For` / `X-Real-IP`。
  - 默认 `false`（安全）：直连暴露时一律按 TCP 对端地址（`RemoteAddr`）判定，伪造的代理头无法绕过白名单。
  - 仅当 regway 位于**可信反向代理 / 负载均衡之后**才设 `true`。
- **推荐组合**：云安全组（网络层主防线）+ `allowlist`（应用层纵深）+ `trust_proxy_headers` 仅在确认处于可信代理之后才开启。
- 详见上文 `### trust_proxy_headers（IP 白名单相关，安全敏感）` 小节。
