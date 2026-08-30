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

> **⚠️ Docker Compose 部署的特例**：本文档提供的 `deploy/docker-compose.yml` 把宿主机的 `./config.yaml` 以只读方式挂载进容器（`./config.yaml:/etc/regway/config.yaml:ro`）。**若该文件在宿主机上不存在，Docker 会自动把它创建成一个目录**，于是容器内读到的 `/etc/regway/config.yaml` 是一个目录而非文件，服务启动会报 `read /etc/regway/config.yaml: is a directory` 并无法加载任何配置。
>
> 因此 **Docker Compose 部署前必须先创建该文件**：`cp config.example.yaml config.yaml`（即使保持示例默认、不改动任何字段，也要让文件存在）。二进制直跑或 systemd 部署则无此限制——文件不存在时会自动回退到内置默认值。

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
| `admin_listen` | `""`（禁用） | **独立管理端口**，用于热重载配置（`POST /reload`）。与代理端口隔离、不受 `allowlist` 约束；留空则不启用。务必只监听回环或内网地址（详见 §8.4） |

### cache

缓存以 `mode` 为**单一开关**，决定「是否缓存、缓存在哪里」：

| `mode` | 含义 |
| --- | --- |
| `off` | **零磁盘纯流式**：不作任何缓存（连 manifest 也不缓存），数据边拉边回传给客户端。适合「仅拉取一次新镜像」或磁盘紧张的场景 |
| `disk`（默认） | 本地磁盘缓存。blob 按 digest 落盘、manifest 带 TTL，超出容量按 LRU 淘汰 |
| `s3` | 对象存储后端（S3 / MinIO / 阿里云 OSS / 华为云 OBS 等），通过零依赖的 AWS SigV4 签名访问，无需第三方 SDK |

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `mode` | `""`（由 `enabled` 推导，默认 `disk`） | `off` / `disk` / `s3`。为空时：旧配置 `enabled: false` → `off`，否则 → `disk`（`mode` 优先级高于 `enabled`） |
| `enabled` | `true` | 兼容旧配置：由 `mode` 推导（`off` 时为 `false`）。新配置请直接用 `mode` |
| `dir` | `./cache` | `disk` 模式缓存根目录。容器建议挂卷到 `/cache`；二进制建议 `/var/cache/regway` |
| `max_size_mb` | `10240` | `disk` 模式缓存上限（MB），超出后淘汰最久未访问的 blob |
| `manifest_ttl_minutes` | `60` | manifest 缓存有效期（分钟） |
| `s3.endpoint` | `""` | `s3` 模式必填，如 `https://s3.amazonaws.com` 或 `http://minio:9000` |
| `s3.region` | `""` | 如 `us-east-1` |
| `s3.bucket` | `""` | 缓存桶名（需提前创建） |
| `s3.prefix` | `""` | 对象键前缀（可选，用于多实例共享同一桶时隔离） |
| `s3.access_key_id` | `""` | 由环境变量 `S3_ACCESS_KEY_ID` 注入，不写明文 |
| `s3.secret_access_key` | `""` | 由环境变量 `S3_SECRET_ACCESS_KEY` 注入，绝不写明文 |
| `s3.use_path_style` | `false` | `true` 用于 MinIO 等自建服务（path-style `http://minio:9000/bucket/key`）；AWS S3 等用默认 virtual-hosted-style |

> blob（镜像层）按 `sha256:<hex>` 永久缓存，不受 TTL 影响；manifest 因 tag 可移动，按 TTL 过期后回源刷新。
> `off` 模式下 `Cache` 层所有读写入口均短路返回，保证「零落盘」契约由存储层自身强制，不会因调用方遗漏而触盘。

#### 5.1 `s3` 模式示例（MinIO）

```yaml
cache:
  mode: s3
  manifest_ttl_minutes: 60
  s3:
    endpoint: "http://minio.internal:9000"
    region: "us-east-1"
    bucket: "regway-cache"
    prefix: "prod"
    use_path_style: true
    # access_key_id / secret_access_key 通过环境变量注入，见 §6
```

> 对象存储的 blob 以「流式单 PUT」上传，适配绝大多数镜像层；超大层（需 multipart）不在本次范围。
> 实时读写依赖真实对象存储，部署前请确保桶已创建且凭证有读写权限。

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
    auth_type: token                  # token(默认) | anonymous | basic
```

- `auth_type: token`（默认）：向上游发起请求遇 401 的 `Bearer` 挑战时，代理自动换取 Bearer Token 并重试（适用于 Docker Hub、ghcr.io 等）。
- `auth_type: anonymous`：**不携带任何凭证**直连上游。仅用于真正公开的仓库；配合 `proxy.redirect_blob_links: true` 时，blob 会 307 重定向到上游、本机不再搬运字节（见下文 `proxy`）。
- `auth_type: basic`：向上游发送 HTTP Basic 凭证（适用于 htpasswd 式私有仓库），凭证通过 `DMP_AUTH_<NAME>_USER/PASS` 注入。

同名条目会覆盖默认值。

> **安全模型（重要）**：regway 只代理「内置默认列表 + 你显式配置的 `upstreams`」中的注册域。
> 任何**未配置**的注册域（即便在镜像名里写成 `host/repo` 形式）都会被**拒绝（返回 404）**，
> 不会像早期版本那样「best-effort 代为转发」。这是为防止本服务被当作**开放代理 / SSRF 跳板**
> （例如被用来访问云厂商元数据服务 `169.254.169.254`、内网地址等）。
> 因此：**需要代理某个新 registry，请务必在 `upstreams` 中显式追加**，否则请求会被 404 拒绝。

### proxy

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `redirect_blob_links` | `false` | **blob 回源重定向**：开启后，对 `auth_type: anonymous` 的上游，blob 缓存未命中将 **307 重定向**到上游 URL，本机不再搬运字节（大幅降低带宽与内存压力）。**仅对匿名上游生效**——私有 / token 上游开启也不会重定向，避免客户端直连上游时丢失服务端凭证 |
| `s3_presign_redirect` | `false` | **S3 缓存命中预签名重定向**：仅当 `cache.mode: s3` 时生效。开启后，blob 若已落入对象存储，GET 将 **307 重定向**到对象存储的 **预签名 GET URL**，客户端直接到 S3 / MinIO / OSS / OBS 拉取字节，网关不再搬运数据（进一步降低带宽与内存压力）。**仅 s3 模式有效**；disk 模式缓存命中仍由网关流式返回（磁盘文件没有公开可访问的 URL）。需确保客户端能直接访问该对象存储（网络可达） |

```yaml
proxy:
  redirect_blob_links: true   # 仅建议对「公开 + 匿名」上游开启
  s3_presign_redirect: true  # 仅 s3 模式生效：命中即 307 到对象存储，网关零搬运
```

> **安全提示（redirect_blob_links）**：重定向会把客户端直接指向上游，因此**只有 `auth_type: anonymous` 的上游才允许重定向**。若对需要鉴权的上游开启了重定向，客户端绕过了代理的凭证代持，将因缺少凭证而拉取失败（且无安全风险，只是不可用）。
>
> **部署提示（s3_presign_redirect）**：预签名 URL 指向你自己的对象存储（使用代理的服务端凭证签发，客户端无需、也不会拿到对象存储密钥），因此**对任意鉴权方式的上游都安全**。但客户端必须能直接连通该对象存储端点；若客户端位于只能访问 regway 的内网，请勿开启。预签名 URL 默认有效期 **1 小时**（`X-Amz-Expires=3600`）。

#### 回源合并（singleflight）

无论是否开启上述重定向，**并发的「相同 digest」blob 拉取请求会自动合并**：缓存未命中时，仅由一名「领导者」真正回源并填充缓存，其余「等待者」在填充完成后直接从缓存服务，避免缓存填充期间对上游的重复拉取。该机制零额外依赖（标准库 `sync` 实现），在大规模并发拉取同一镜像层（如多节点同时拉取同一基础镜像）时显著降低上游压力与回源带宽。HEAD 请求、带 `Range` 的 GET、以及 `cache.mode: off` 模式走直接回源（不参与合并）。

### ratelimit

基础请求速率限流（纯标准库，无外部依赖）。支持 **每 IP** 与 **全局** 两个维度，超限行为有两种模式：

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `enabled` | `false` | 关闭后不限制速率 |
| `per_ip_rps` | `0` | 每 IP 每秒最大请求数（`0` = 不限） |
| `global_rps` | `0` | 全局每秒最大请求数（`0` = 不限） |
| `mode` | `reject` | `reject`：超限制直接返回 **429**；`delay`：按速率延迟处理（不拒绝） |

两个维度可同时启用；只要 `enabled: true` 且任一速率 > 0 即生效，否则限流器整体禁用。

```yaml
ratelimit:
  enabled: true
  per_ip_rps: 10        # 单 IP 每秒最多 10 个请求
  global_rps: 200       # 全服每秒最多 200 个请求
  mode: reject          # 超限返回 429
```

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

> **部署前必做**：先把示例复制为正式配置（Docker Compose 模式这一步是强制的，原因见 §1）：
> ```bash
> cp config.example.yaml config.yaml
> ```
> 下方内容即 `config.yaml` 应包含的字段；你可以直接沿用示例文件，按需在 `allowlist`、端口、缓存上限等处微调。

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
  mode: disk               # 磁盘缓存模式（等效于旧写法 enabled: true）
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

> **部署前必做**：同 §3.1，先 `cp config.example.yaml config.yaml` 确保文件存在（Docker Compose 模式强制），再按需填入域名证书路径与白名单。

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
  mode: disk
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
| `CACHE_MODE` | 覆盖 `cache.mode`（`off` / `disk` / `s3`） |
| `ADMIN_LISTEN` | 覆盖 `server.admin_listen`（独立管理端口，如 `127.0.0.1:18099`） |
| `S3_ENDPOINT` / `S3_REGION` / `S3_BUCKET` / `S3_PREFIX` | 覆盖 `cache.s3` 对应字段（`s3` 模式使用） |
| `S3_ACCESS_KEY_ID` / `S3_SECRET_ACCESS_KEY` | 对象存储凭证（**务必走环境变量**，绝不写明文） |
| `S3_USE_PATH_STYLE` | 覆盖 `cache.s3.use_path_style`（`true`/`false`） |
| `REDIRECT_BLOB_LINKS` | 覆盖 `proxy.redirect_blob_links`（`true`/`false`） |
| `S3_PRESIGN_REDIRECT` | 覆盖 `proxy.s3_presign_redirect`（`true`/`false`，仅 s3 模式生效） |
| `RATELIMIT_ENABLED` / `RATELIMIT_PER_IP_RPS` / `RATELIMIT_GLOBAL_RPS` / `RATELIMIT_MODE` | 覆盖 `ratelimit` 各字段 |

> 凭证只走环境变量，不写入 `config.yaml`，符合「敏感配置外置」原则。

私有上游鉴权示例（`registry.example.com`）：

```bash
export DMP_AUTH_REGISTRY_EXAMPLE_COM_USER="ci"
export DMP_AUTH_REGISTRY_EXAMPLE_COM_PASS="s3cr3t"
```

---

## 7. 其他常用配置组合

### 7.1 关闭缓存的纯代理模式（零磁盘流式）

```yaml
server:
  listen: ":8080"
cache:
  mode: off          # 零磁盘纯流式：不作任何缓存，边拉边回传
```

每次都回源、不落盘。适合「仅拉取一次新镜像」、临时调试或磁盘紧张时。（旧写法 `enabled: false` 仍兼容，会被自动推导为 `mode: off`。）

### 7.2 追加私有 Harbor 并鉴权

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

### 8.4 管理端口暴露告警（热重载）

`server.admin_listen` 提供独立的配置热重载入口（`POST /reload`，同时支持 `SIGHUP` 信号）。该端口**刻意不受代理层 `allowlist` 约束**——否则一旦把白名单改错，会把自己锁在门外无法恢复。

- **风险**：管理端口一旦监听在 `0.0.0.0` / 公网地址，任何能连上该端口的人都能触发配置热重载，等同于获得「修改本服务配置」的能力。
- **要求**：务必只监听回环或内网地址，例如 `127.0.0.1:18099` 或 `10.0.0.5:18099`。
- 服务启动时会自动检测：若 `admin_listen` 命中通配 / 公网地址，会在日志打印 `[WARN]` 告警（只告警、不阻断）。
- 热重载**不中断在途请求**：在 `sync.RWMutex` 保护下整体替换动态状态（router / 缓存后端 / 白名单 / 限流），正在传输的镜像层不会中断。

### 8.5 凭据隔离（客户端 Authorization 剥离 + 上游鉴权三态）

- **客户端凭据绝不透传**：代理在向上游转发请求前，会用 `copyHeaderNoAuth` 剥离 `Authorization` / `Proxy-Authorization`，只使用「服务端自己的上游凭证」。即使客户端在请求里塞入自己的 token，也不会被当作上游凭证，杜绝凭据泄漏与越权。
- **上游鉴权三态**（`upstreams[].auth_type`）：
  - `token`（默认）：遇 401 的 `Bearer` 挑战时，代理自动换取 Bearer Token 并重试；
  - `anonymous`：不携带任何凭证直连（仅用于公开仓库）；
  - `basic`：向私有仓库发送 HTTP Basic 凭证（凭证经 `DMP_AUTH_<NAME>_USER/PASS` 注入）。
- 这套设计借鉴自 dqzboy/Docker-Proxy 的凭据隔离思路，并结合本服务的「代理代持上游鉴权」模型做了加固。

---

## 8.6 已知限制与设计取舍

以下为当前版本在「保持简单、低依赖」前提下有意保留的设计取舍，部署时请知悉：

- **预签名 URL 有效期固定 1 小时且不可配置**：`s3_presign_redirect` 开启后，307 返回的预签名 GET URL 在 `X-Amz-Expires=3600`（1 小时）内可被任何持有者直接访问对应对象（URL 含服务端凭证签名，但 secret 不在 URL 中）。对象多为公开镜像层；若经本服务缓存了敏感私有内容，请注意该时间窗。
- **blob 写入不做内容完整性复算**：缓存写入按 digest 命名，但未对写入字节做 sha256 复算校验。磁盘/S3 写入采用「临时文件 + 成功后才 rename / 分片前不提交」避免半截文件落地，但极端情况下（如上游返回了与 digest 不符但完整的数据）可能缓存错误内容。取舍：避免额外 CPU/IO 开销、保持简单；如需强一致性可后续增加写入后校验。
- **Range 请求不命中缓存**：带 `Range` 的 GET 与 `HEAD` 不参与回源合并，也不从缓存服务，直接回源——这是为兼容上游 Range 语义的取舍（缓存对象以完整 blob 存储，按需切片会破坏缓存复用）。
- **回源合并等待者会阻塞**：并发相同 digest 的 GET 中，等待者在领导者完成回源并填充缓存前会阻塞（领导者流式写给自己客户端的同时填充缓存）。上游 `http.Client` 已有 `ResponseHeaderTimeout`（60s）兜底，正常网络下等待时间约等于一次回源耗时。
- **上游错误文案回显**：回源失败时错误文案（可能含上游主机名）会回显给客户端，便于排查；对错误信息敏感的场景建议在前置反向代理处屏蔽。
- **日志未做注入过滤**：访问/代理日志直接记录客户端 `User-Agent`、路径等，攻击者可借换行伪造日志行；建议将日志接入集中收集（如 Loki）并对换行做归一化。
- **指标端点无认证**：`/metrics` 暴露聚合计数（不含敏感内容），但建议仅在内网或经反向代理暴露，避免泄露拉取规模。
