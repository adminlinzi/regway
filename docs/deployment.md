# regway 部署文档

本文档面向需要在**海外云主机**上把 regway 跑起来、并在**国内服务器**侧使用镜像加速的管理员。

- 想马上体验：**先看「二、快速部署」**，5 分钟用 EIP + Docker Compose 跑起来。
- 想完整掌控：**再看「三、环境准备」「四、配置详解」「五、部署」**，那里有充分的配置与自定义说明。

示例操作系统以 **Ubuntu 26 LTS** 为基准。

---

## 一、说明（工具简介）

regway 是一个部署在**海外云主机**上的容器镜像**拉取加速（pull-through proxy）**服务。国内服务器无需科学上网，即可高速拉取 Docker Hub、Kubernetes、GitHub、Quay 等海外镜像仓库的镜像。

核心能力：

- **多上游支持**：Docker Hub、registry.k8s.io、k8s.gcr.io、gcr.io、ghcr.io、quay.io、mcr.microsoft.com、public.ecr.aws，并可配置任意私有/自定义上游。
- **内嵌域名路由**：`EIP/k8s.gcr.io/pause` 自动识别为 k8s 上游；`EIP/busybox` 自动补 `library/` 视为 Docker Hub。
- **云端终结鉴权**：代理在海外完成上游 Bearer Token 握手（国内机访问不到上游 realm，必须由代理代持）。
- **本地磁盘缓存**：镜像层（blob）按 digest 永久缓存，manifest 带 TTL，超出容量按 LRU 淘汰。
- **HTTP / HTTPS 双协议**：默认 HTTP（配 `insecure-registries` 或 `http://` 镜像即用），可挂载证书启用 HTTPS。
- **IP 白名单**：可配置仅允许你的国内服务器 IP/CIDR 访问，防带宽盗用。
- **Prometheus 监控**：内置 `/metrics` 端点。
- **全链路日志**：记录每条请求的方法、路径、客户端、上游地址、缓存命中/回源状态（见 `server.log_access`）。

使用形态：

```
国内 docker daemon ──HTTP──▶  海外 regway  ──HTTPS──▶  上游仓库
   docker pull EIP/busybox:1.38.0       (本服务)              (Docker Hub 等)
```

---

## 二、快速部署（EIP + Docker Compose，5 分钟跑通）

本节能让你在**海外主机**用最少的命令把服务起起来，并立刻在**国内侧**拉到镜像。细节先不用管，跑通之后再去「四、配置详解」做自定义。

> 前置：海外主机已安装 Docker 与 Docker Compose v2，安全组放行 `8080/TCP`。

### 步骤 1：取代码、复制配置并改镜像地址

```bash
git clone https://github.com/<你的仓库>/regway.git
cd regway/deploy

# 复制配置文件（Docker Compose 部署必须）
cp config.example.yaml config.yaml
# 可按需编辑：nano config.yaml
```

编辑 `docker-compose.yml`，把 `image:` 行的占位镜像地址改成你自己的（否则 `docker compose up` 会报找不到镜像）：

```yaml
    image: ghcr.io/<你的GitHub用户名或组织>/regway:latest
```

> ⚠️ **必须先执行 `cp config.example.yaml config.yaml`**。`docker-compose.yml` 通过 volumes 挂载 `./config.yaml:/etc/regway/config.yaml:ro`；若宿主机该文件不存在，Docker 会把它**创建成一个目录**，导致容器内读取 `/etc/regway/config.yaml` 时报 `is a directory` 而启动失败。

### 步骤 2：启动

```bash
docker compose up -d
docker compose ps
curl http://localhost:8080/healthz   # 期望输出 ok
```

### 步骤 3：国内侧配置并拉取

在国内服务器上，编辑 `/etc/docker/daemon.json`：

```json
{
  "insecure-registries": ["<EIP>:8080"],
  "registry-mirrors": ["http://<EIP>:8080"]
}
```

```bash
sudo systemctl restart docker
docker info | grep -A 5 "Insecure Registries"   # 确认包含 <EIP>:8080
docker pull busybox:1.38.0                        # 应立即走代理加速
```

### 步骤 4：看服务侧日志

```bash
docker compose logs -f
```

应看到：

```text
[startup] config=/etc/regway/config.yaml log_access=true tls=false
ACCESS HEAD /v2/library/busybox/manifests/1.38.0 ...
[proxy] manifest repo=busybox ref=1.38.0 upstream=registry-1.docker.io upRepo=library/busybox
[proxy] blob repo=busybox digest=sha256:... upstream=registry-1.docker.io upRepo=library/busybox
```

> 到此你已完整跑通。后续要改监听、缓存、白名单、HTTPS、上游等，见下文「四、配置详解」。

---

## 三、环境准备（详细）

### 3.1 硬件与网络

| 资源 | 要求 | 说明 |
| --- | --- | --- |
| 海外云主机 | 1 台，拥有公网 EIP | 建议离源站近、带宽大的区域（如欧美/新加坡） |
| 操作系统 | Ubuntu 26 LTS（本文示例） | 其它 systemd 发行版步骤类似 |
| 端口 | `8080/TCP` | 服务默认端口，需在安全组放行 |
| 域名（可选） | 一个能解析到 EIP 的域名 | 仅在你打算启用 **HTTPS** 时需要 |
| TLS 证书（可选） | `fullchain.pem` + `privkey.pem` | 仅 HTTPS 模式需要；Let's Encrypt 或自签均可 |

> 安全组建议：仅对你**国内服务器出口 IP**（或 CIDR）开放 `8080/TCP`，或配合 regway 的 `allowlist` 限制，避免被第三方蹭带宽。

### 3.2 部署方式选择

| 方式 | 适用场景 | 依赖 |
| --- | --- | --- |
| 二进制 + systemd | 不想跑 Docker、追求最小依赖、生产稳定运行 | 仅需要 `regway` 二进制 |
| Docker Compose | 习惯容器化、一键启停、便于升级 | 需要 Docker 与 Docker Compose v2 |

两种方式的**功能完全一致**。

### 3.3 需要准备的文件 / 资源清单

无论哪种方式，都可能用到以下文件（仓库内已提供）：

- `regway` 二进制 或 `ghcr.io/<你的仓库>/regway:latest` 镜像
- `config.yaml`（**Docker Compose 部署时必须存在**，由 `config.example.yaml` 复制而来；二进制 + systemd 部署时可选）
- `deploy/regway.service`（二进制部署用 systemd unit）
- `deploy/docker-compose.yml`（容器部署用编排文件）
- `deploy/.env.example`（部署环境变量模板，可选）
- `examples/containerd/setup.sh`（containerd 节点一键配置脚本，可选）
- TLS 证书文件（仅 HTTPS 模式）

### 3.4 部署文件作用说明

| 文件 | 用途 | 是否必须 | 说明 |
| --- | --- | --- | --- |
| `docker-compose.yml` | 容器编排 | Docker Compose 部署时必须 | 定义镜像、端口、卷、环境变量、健康检查。**部署前必须把 `image:` 占位符换成你自己仓库构建成功的镜像**。 |
| `config.yaml` | 服务主配置 | Docker Compose 部署时必须存在（可为默认） | 由 `config.example.yaml` 复制而来，控制监听端口、缓存模式、上游、白名单、限流、TLS、admin 端口等。二进制部署时可选。 |
| `config.example.yaml` | 配置模板 | 否 | 参考模板，所有字段均有注释；不要直接挂载此文件，应复制为 `config.yaml` 后按需编辑。 |
| `.env` / `.env.example` | 环境变量 / secrets | 可选但推荐 | Docker Compose 会自动读取同目录 `.env`；用于注入 Docker Hub 凭证、S3 凭证等敏感项，避免写进 `config.yaml` 或 compose 文件。 |
| `regway.service` | systemd unit | 二进制 + systemd 部署时必须 | 定义服务启动、重启策略、环境变量；复制到 `/etc/systemd/system/` 后 `systemctl enable --now regway`。 |
| `cache/` | 缓存数据目录 | 运行后自动创建 | disk 模式下存放 blob/manifest；挂载到容器 `/cache`，建议挂大容量云盘。 |
| `examples/containerd/setup.sh` | containerd 节点配置辅助 | 可选 | 为国内 K8s/containerd 节点一键生成 8 个上游的 `hosts.toml`。 |

> **关键顺序**：容器部署时，务必先 `cp config.example.yaml config.yaml`（并编辑 `docker-compose.yml` 的 image 占位符），再执行 `docker compose up -d`。否则 Docker 会因 volume 挂载把缺失的 `config.yaml` 创建成目录，导致服务无法读取配置。

---

## 四、配置详解（完整案例）

regway 配置以 YAML 为主，敏感项（Docker Hub 凭证）通过环境变量注入，不写入文件。所有字段均可省略，省略即使用内置默认值。

### 4.1 配置项总表

#### server

| 字段 | 默认 | 说明 | 适用场景 |
| --- | --- | --- | --- |
| `listen` | `:8080` | 监听 `address:port` | 容器内/云主机用 `0.0.0.0:8080` 或 `:8080`；指定网卡时用 `192.0.2.1:8080` |
| `log_access` | `true` | 打印访问/代理日志 | 排查问题时开启；高负载且不在乎日志可关闭（环境变量 `LOG_ACCESS=false`） |
| `tls.enabled` | `false` | 启用 HTTPS | 想用域名 + 受信证书、避免国内 `insecure-registries` 配置时启用 |
| `tls.cert_file` | `""` | PEM 证书 | HTTPS 模式必填 |
| `tls.key_file` | `""` | PEM 私钥 | HTTPS 模式必填 |
| `metrics.enabled` | `true` | 暴露 `/metrics` | 接 Prometheus 时保持开启 |
| `metrics.path` | `/metrics` | 指标路径 | 可与代理同端口，建议云防火墙仅对监控网段开放 |

#### cache

| 字段 | 默认 | 说明 | 适用场景 |
| --- | --- | --- | --- |
| `enabled` | `true` | 关闭后变为纯代理（不落盘） | 临时测试、或认为上游足够快时 |
| `dir` | `./cache` | 缓存根目录 | 容器建议挂卷到 `/cache`；二进制建议用大容量云盘如 `/var/cache/regway` |
| `max_size_mb` | `10240` | 上限，超出淘汰最久未访问 blob | 按云盘容量调整 |
| `manifest_ttl_minutes` | `60` | manifest 缓存有效期 | tag 可移动，需定期回源刷新 |

> blob（镜像层）按 `sha256:<hex>` 永久缓存，不受 TTL 影响；manifest 因 tag 可移动，按 TTL 过期后回源刷新。

#### upstreams

不填则使用内置默认列表（docker.io / registry.k8s.io / ghcr.io 等 8 个常用上游）。同名条目覆盖默认值，新增条目追加。

#### allowlist

留空=允许所有来源（注意公网带宽盗用风险）；填写=仅允许列表内的 IP/CIDR。

### 4.2 完整配置案例

#### 案例 A：最小可用（EIP + HTTP，开箱即用）

直接不写 `config.yaml`，或只写极简内容即可：

```yaml
server:
  listen: ":8080"
cache:
  enabled: true
  dir: "/cache"
  max_size_mb: 10240
```

国内侧用 `http://<EIP>:8080` 访问。适合快速验证。

#### 案例 B：HTTPS + 域名（更规范，免改 daemon 的 insecure 配置）

前提：域名 `mirror.example.com` 的 A 记录指向 EIP，证书文件在 `/etc/regway/tls/fullchain.pem` 与 `/etc/regway/tls/privkey.pem`。

```yaml
server:
  listen: ":8443"
  log_access: true
  tls:
    enabled: true
    cert_file: "/etc/regway/tls/fullchain.pem"
    key_file: "/etc/regway/tls/privkey.pem"
  metrics:
    enabled: true
    path: "/metrics"
cache:
  enabled: true
  dir: "/cache"
  max_size_mb: 51200
  manifest_ttl_minutes: 60
```

国内侧直接：

```bash
docker pull mirror.example.com:8443/busybox:1.38.0
```

证书受信时无需 `insecure-registries`。

**配套的 `deploy/docker-compose.yml` 完整样例**（证书目录挂载进容器、端口 `8443:8443`、用环境变量覆盖监听端口）：

```yaml
# HTTPS + 域名模式下的完整 docker-compose.yml
services:
  mirror:
    image: ghcr.io/<你的GitHub用户名或组织>/regway:latest
    container_name: regway
    restart: unless-stopped
    ports:
      - "8443:8443"
    environment:
      LISTEN: ":8443"          # 与 config.yaml 的 server.listen 保持一致
      CACHE_DIR: "/cache"
      CACHE_MAX_SIZE_MB: "51200"
      LOG_ACCESS: "true"
    volumes:
      - ./cache:/cache
      - ./config.yaml:/etc/regway/config.yaml:ro
      - ./tls:/etc/regway/tls:ro   # 把宿主机 ./tls 下的证书挂进容器
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "-", "http://localhost:8443/healthz"]
      interval: 30s
      timeout: 5s
      retries: 3
```

> 证书文件需放在宿主机 `./tls/` 目录下：`fullchain.pem` 与 `privkey.pem`，与上面 `config.yaml` 里的 `cert_file` / `key_file` 路径对应。注意改 HTTPS 后 `healthcheck` 也应指向 `8443`，否则健康检查会失败。

#### 案例 C：白名单加固（仅放行国内 IP/CIDR）

```yaml
server:
  listen: ":8080"
allowlist:
  - "203.0.113.10"        # 单 IP
  - "198.51.100.0/24"     # 整个网段
  - "2001:db8::/32"       # IPv6 网段
```

非列表内的来源会被直接拒绝（返回 403 Forbidden），从源头防蹭带宽。

#### 案例 D：追加私有上游并鉴权

```yaml
server:
  listen: ":8080"
upstreams:
  - name: "registry.example.com"
    registry: "registry.example.com"
```

私有仓库鉴权通过环境变量注入（不写进 YAML）：

```bash
export DMP_AUTH_REGISTRY_EXAMPLE_COM_USER="ci"
export DMP_AUTH_REGISTRY_EXAMPLE_COM_PASS="s3cr3t"
# 启动 regway（二进制或 compose 的 environment 中设置）
```

> 环境变量规则：`DMP_AUTH_<NAME 大写并把非字母数字替换为 _>_USER` 与 `_PASS`。例如 `registry.example.com` → `REGISTRY_EXAMPLE_COM`。

#### 案例 E：关闭缓存的纯代理模式

```yaml
server:
  listen: ":8080"
cache:
  enabled: false
```

每次都回源，不落盘。仅用于临时调试或上游极快且磁盘紧张时。

### 4.3 自定义访问控制（断开/白名单）

- **方式一（推荐）**：在 `config.yaml` 配 `allowlist`，协议层直接拒绝非白名单来源（见案例 C）。
- **方式二**：云安全组仅对国内 IP 开放 `8080/TCP`。
- 二者可叠加。

### 4.4 HTTP 与 HTTPS 模式选择

| 模式 | 国内侧配置 | 优点 | 缺点 |
| --- | --- | --- | --- |
| HTTP（默认） | `daemon.json` 加 `insecure-registries` | 零证书、最简单 | 需国内改 daemon 配置 |
| HTTPS（域名 + 证书） | 直接 `https://域名:端口` | 无需 `insecure-registries`，更标准 | 需域名与证书 |

> 自签证书：国内 daemon 仍需 `insecure-registries` 或把 CA 加入系统信任链。

### 4.5 EIP 还是域名

- **用 EIP**：`server.listen` 仍是 `:8080`，国内侧直接填 `http://<EIP>:8080`。无需域名。
- **用域名**：把域名 A 记录指向 EIP，启用 HTTPS（`server.tls`），国内侧用 `https://域名:端口`（见案例 B）。更规范，适合长期使用。

两种都只在**国内侧**配置地址，regway 自身只管监听 `:8080`（或你指定的端口）。

### 4.6 不同部署方式需要关注的配置

| 配置来源 | 二进制 + systemd | Docker Compose |
| --- | --- | --- |
| 监听地址 | `server.listen` 或环境变量 `LISTEN` | `deploy/docker-compose.yml` 的 `environment.LISTEN` |
| 缓存目录 | `cache.dir`，建议 `/var/cache/regway` | 卷挂载 `./cache:/cache`，对应 `CACHE_DIR=/cache` |
| 配置文件 | 放 `/etc/regway/config.yaml`，`CONFIG_FILE` 指定 | 卷挂载 `./config.yaml:/etc/regway/config.yaml:ro`；**启动前必须存在该文件**，否则 Docker 会创建为目录 |
| TLS 证书 | 直接放服务器路径 | 需额外卷挂载证书目录 |
| 日志 | `journalctl -u regway -f` | `docker compose logs -f` |

---

## 五、部署（详细）

以下示例基于 **Ubuntu 26 LTS**。

### 5.1 二进制 + systemd 部署

#### 步骤 1：获取二进制

```bash
# 方式 A：下载 release 资产
wget https://github.com/<你的仓库>/regway/releases/download/v1.0.1/regway-linux-amd64
mv regway-linux-amd64 regway
chmod +x regway

# 方式 B：本机有 Go 环境时自行构建
# make build   # 产出 ./regway
```

#### 步骤 2：放置二进制与配置

```bash
sudo mv regway /usr/local/bin/regway
sudo chmod +x /usr/local/bin/regway

# 准备配置（可选）
sudo mkdir -p /etc/regway
sudo cp deploy/config.example.yaml /etc/regway/config.yaml
# 按需编辑：sudo nano /etc/regway/config.yaml

# 准备缓存目录（建议大容量云盘）
sudo mkdir -p /var/cache/regway
```

#### 步骤 3：安装 systemd unit

仓库已提供 `deploy/regway.service`，直接复制使用（含 `RestartSec`、`CACHE_DIR` 等生产建议）：

```bash
sudo cp deploy/regway.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now regway
```

如需自定义监听或缓存目录，编辑 `/etc/systemd/system/regway.service` 的 `Environment=` 行后 `systemctl daemon-reload && systemctl restart regway`。

#### 步骤 4：验证

```bash
sudo systemctl status regway
curl http://localhost:8080/healthz   # -> ok
journalctl -u regway -f              # 查看启动日志与请求日志
```

#### 步骤 5：配置热重载（免重启）

修改 `config.yaml` 后无需完全重启服务即可生效：

- **信号方式**：`sudo systemctl kill -s HUP regway`（向进程发 `SIGHUP`）。
- **管理端口方式**：在 `config.yaml` 配置 `server.admin_listen`（务必只监听回环 / 内网，如 `127.0.0.1:18099`），然后：

  ```bash
  curl -X POST http://127.0.0.1:18099/reload   # -> reloaded
  ```

两种方式都在 `sync.RWMutex` 保护下整体替换动态状态（router / 缓存后端 / 白名单 / 限流），**正在传输的镜像层不会被中断**。管理端口刻意不受 `allowlist` 约束，因此**切勿监听在 `0.0.0.0` / 公网**，否则等于把「改配置」的能力暴露给任意能连上的人（监听公网时启动会打印 `[WARN]`）。

---

### 5.2 Docker Compose 部署

#### 步骤 1：准备文件

```bash
git clone https://github.com/<你的仓库>/regway.git
cd regway/deploy

# 准备配置（可选）
cp deploy/config.example.yaml config.yaml
# 按需编辑：nano config.yaml
```

#### 步骤 2：修改镜像地址（关键）

> ⚠️ `deploy/docker-compose.yml` 里的 `image: ghcr.io/<your-org>/regway:latest` 是占位符，必须替换为你自己仓库构建成功的镜像地址（如 `ghcr.io/adminlnxl/regway:latest`）。直接使用默认地址会导致 `docker compose up -d` 报找不到镜像。

#### 步骤 3：启动

```bash
docker compose up -d
docker compose ps
docker compose logs -f
```

验证：

```bash
curl http://localhost:8080/healthz   # -> ok
```

#### 步骤 4：升级

```bash
docker compose pull
docker compose up -d
```

#### 可选：本地构建镜像（不依赖 GitHub 在线镜像）

若你希望临时用本地代码构建（例如验证最新改动），编辑 `deploy/docker-compose.yml`，注释掉 `image` 行、取消 `build` 段注释（其 `context` 指向仓库根目录、`dockerfile` 指向 `build/Dockerfile`），然后：

```bash
docker compose up -d --build
```

验证完成后建议改回 `image: ghcr.io/<你的仓库>/regway:latest`，统一使用 GitHub Actions 自动构建的镜像。

---

## 六、使用方法（国内侧加速）

下面以代理地址 `http://<EIP>:8080` 为例。把 `<EIP>` 换成你的海外主机公网 IP（或域名）。

### 6.1 Docker 守护进程加速

#### 方式 A：显式带代理前缀（无需改 daemon）

```bash
docker pull <EIP>:8080/busybox:1.38.0
docker pull <EIP>:8080/k8s.gcr.io/pause:3.9
docker pull <EIP>:8080/ghcr.io/user/repo:tag
```

> HTTP 下，Docker 把 `<EIP>:8080` 视为一个 registry。需在 `daemon.json` 加入 `insecure-registries`（见方式 B），否则会报 `x509` 或要求登录。

#### 方式 B：配置 `registry-mirrors`（推荐，改一处全局生效）

编辑 `/etc/docker/daemon.json`：

```json
{
  "insecure-registries": ["<EIP>:8080"],
  "registry-mirrors": ["http://<EIP>:8080"]
}
```

> ⚠️ `insecure-registries` 里只写 `<EIP>:8080`，**不要写 `0.0.0.0` 之类无效地址**，否则整个配置不生效、Docker 仍用 HTTPS 导致超时。

重启守护进程：

```bash
sudo systemctl restart docker
docker info | grep -A 5 "Insecure Registries"   # 确认包含 <EIP>:8080
```

之后普通命令自动加速：

```bash
docker pull busybox:1.38.0            # -> 代理自动补 library/ 并回源 Docker Hub
docker pull nginx:alpine
docker pull k8s.gcr.io/pause:3.9
```

### 6.2 K8s / containerd 节点加速

为各上游配置 `hosts.toml`（k8s 1.20+ 推荐）：

```bash
# 以 Docker Hub 为例
sudo mkdir -p /etc/containerd/certs.d/docker.io
sudo tee /etc/containerd/certs.d/docker.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry-1.docker.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF

# k8s 上游
sudo mkdir -p /etc/containerd/certs.d/k8s.gcr.io
sudo tee /etc/containerd/certs.d/k8s.gcr.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry.k8s.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF

sudo systemctl restart containerd
```

仓库提供一键脚本 `examples/containerd/setup.sh`，自动为 8 个主流上游生成 `hosts.toml`：

```bash
sudo ./examples/containerd/setup.sh http://<EIP>:8080
sudo systemctl restart containerd
```

#### `examples/containerd/setup.sh` 作用说明

`examples/containerd/setup.sh` 是一个**可选的一键辅助脚本**，用于 K8s / containerd 节点。它的作用是：为上面手动配置涉及的 **8 个主流上游**自动生成 `hosts.toml`，把镜像拉取请求指向 regway，省去逐个手写。

- 它内部维护的上游列表：`docker.io`、`k8s.gcr.io`、`registry.k8s.io`、`gcr.io`、`ghcr.io`、`quay.io`、`mcr.microsoft.com`、`public.ecr.aws`。
- 用法：`./examples/containerd/setup.sh http://<EIP>:8080`（`<EIP>:8080` 替换为你的代理地址）。
- 执行后会在 `/etc/containerd/certs.d/<registry>/hosts.toml` 写入配置，最后提示 `systemctl restart containerd`。
- 如果你只想加速部分上游，完全可以只用上文「6.2 手动配置」的方式，不依赖此脚本；脚本只是便利性工具，不影响 regway 服务本身。

### 6.3 验证加速效果

```bash
# 海外代理侧：首次拉取会回源并缓存
time curl -s -o /dev/null -w "%{http_code}\n" http://<EIP>:8080/v2/library/busybox/manifests/1.38.0

# 国内侧：第二次拉取应明显快于首次（命中缓存）
time docker pull <EIP>:8080/busybox:1.38.0
```

服务侧（海外）会打印日志：

```text
[startup] config=/etc/regway/config.yaml log_access=true tls=false
ACCESS HEAD /v2/library/busybox/manifests/1.38.0 ...
[proxy] manifest repo=busybox ref=1.38.0 upstream=registry-1.docker.io upRepo=library/busybox
[proxy] blob repo=busybox digest=sha256:... upstream=registry-1.docker.io upRepo=library/busybox
```

- 二进制部署：`journalctl -u regway -f`
- 容器部署：`docker compose logs -f`

---

## 七、运维与排错

### 7.1 监控（Prometheus）

服务内置 `/metrics` 端点（默认开启），原生 Prometheus 文本格式，可被 Prometheus / VictoriaMetrics 直接抓取。

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `dmp_pulls_total{upstream,type}` | counter | 拉取请求数（type: manifest/blob/tags） |
| `dmp_cache_hits_total` | counter | 从本地磁盘缓存命中的次数 |
| `dmp_cache_misses_total` | counter | 回源次数（缓存未命中） |
| `dmp_cache_bytes_total` | counter | 回源落盘的累计字节数 |
| `dmp_errors_total{stage}` | counter | 各阶段错误数 |
| `dmp_upstream_request_duration_seconds{upstream}` | histogram | 上游请求耗时 |
| `dmp_active_requests` | gauge | 在途请求数 |
| `dmp_build_info{version}` | gauge | 构建版本信息 |

Prometheus 抓取配置：

```yaml
scrape_configs:
  - job_name: regway
    metrics_path: /metrics
    static_configs:
      - targets: ["<EIP>:8080"]
```

> 缓存命中率 = `dmp_cache_hits_total / (dmp_cache_hits_total + dmp_cache_misses_total)`，用于评估加速收益。

### 7.2 排错表

| 现象 | 原因 / 解决 |
| --- | --- |
| `x509: certificate signed by unknown authority` | HTTP 模式下未配 `insecure-registries`；补上后重启 docker；或启用 HTTPS 配受信证书 |
| `timeout awaiting response headers` / `connection reset by peer` | daemon.json 的 `insecure-registries` 未生效（如含 `0.0.0.0` 无效项）；用 `docker info \| grep -A 5 "Insecure Registries"` 验证；`systemctl stop docker && start docker` |
| `registry-mirrors` 不生效 | 确认地址带 `http://`；重启 docker；`curl http://<EIP>:8080/healthz` 确认可达 |
| Docker Hub 频繁 `429 Too Many Requests` | 在代理主机设置 `DOCKERHUB_USERNAME` / `DOCKERHUB_PASSWORD` 提升限额 |
| K8s 节点仍走直连 | 检查 `hosts.toml` 路径、`<registry>/hosts.toml`、`capabilities = ["pull"]`；重启 containerd |
| 拉取私有仓库失败 | 在代理 `upstreams` 追加该上游，并用 `DMP_AUTH_<NAME>_USER/PASS` 注入凭证 |
| 缓存撑满磁盘 | 调大 `cache.max_size_mb` 或挂载更大云盘到缓存目录 |
| `read /etc/regway/config.yaml: is a directory` | **Docker 把缺失的 `config.yaml` 挂载源创建成了目录**。解决：`cp config.example.yaml config.yaml` 创建真正的文件后 `docker compose up -d`，再 `docker compose logs` 确认已正常加载 `config=/etc/regway/config.yaml`（详见 §二 步骤 1 与 §3.4）。若之前已生成了目录，先 `rmdir config.yaml` 再复制文件 |
| 服务侧看不到拉取日志 | 默认 `server.log_access=true`；容器执行 `docker compose logs -f`，二进制执行 `journalctl -u regway -f` |

### 7.3 容量与运维

- 缓存目录建议在海外主机挂载大容量云盘，避免占满系统盘。
- 通过 `cache.max_size_mb` 控制上限，超出自动 LRU 淘汰。
- 观察日志：`docker compose logs -f mirror` 或 `journalctl -u regway -f`。
- 更改 `config.yaml` 后：容器部署执行 `docker compose restart`，二进制部署执行 `systemctl restart regway`。

### 7.4 安全建议

- 服务暴露在公网 EIP 上，**默认允许所有人使用**，存在被第三方蹭带宽风险。建议：
  - 在 `config.yaml` 的 `allowlist` 填写你国内服务器的 IP/CIDR；或
  - 在云防火墙仅对国内 IP 开放 8080 端口。
- **仅代理已配置的注册域**：regway 只转发内置 8 个上游与你在 `upstreams` 中显式配置的注册域；
  未配置的注册域会被直接拒绝（404），避免被当作开放代理 / SSRF 跳板去访问云元数据或内网。
  需要代理新 registry 时，记得在 `upstreams` 中追加。
- **blob digest 强制校验**：缓存写入前对 digest 做 OCI 格式强校验，非法 digest 直接返回 400，
  杜绝路径穿越与脏数据写入。
- **IP 白名单与代理头**：`trust_proxy_headers` 默认 `false`（直连暴露安全）；仅当位于可信反向代理
  之后才开启。推荐「云安全组 + `allowlist` + 可信代理才开 `trust_proxy_headers`」的纵深组合。
- 镜像内容按 digest 校验，HTTP 明文下难以被篡改注入（digest 不匹配时客户端会拒绝）。
- 启用 HTTPS 可进一步防中间人，需要为 EIP 绑定域名并配置证书。
