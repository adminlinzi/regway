# regway

一个部署在**海外云主机**上的容器镜像拉取加速服务，让**国内服务器**无需科学上网即可高速拉取 Docker Hub、Kubernetes、GitHub、Quay 等海外镜像仓库的镜像。

---

## 一、说明

### 1.1 用途与功能

regway 通过在海外云主机上运行一个 Registry V2 协议的**拉取代理（pull-through proxy）**，把国内服务器的镜像请求转发到海外上游仓库，并在云端完成鉴权、缓存与回传。

| 能力 | 说明 |
| --- | --- |
| 多上游支持 | Docker Hub、registry.k8s.io、k8s.gcr.io、gcr.io、ghcr.io、quay.io、mcr.microsoft.com、public.ecr.aws，并可通过配置追加任意私有/自定义上游 |
| 内嵌域名路由 | `EIP/k8s.gcr.io/pause` 自动识别为 k8s 上游；`EIP/busybox` 自动补 `library/` 视为 Docker Hub |
| 云端终结鉴权 | 代理在海外完成上游 Bearer Token 握手（国内机访问不到 `auth.docker.io` 等 realm，必须由代理代持） |
| 上游鉴权三态 | `token`（默认，Bearer 挑战自动换 token）/ `anonymous`（不带凭证）/ `basic`（HTTP Basic 私有仓库）；**客户端 `Authorization` 绝不透传**，仅用服务端自己的上游凭证（凭据隔离） |
| Docker Hub 限额提升 | 可选注入 Docker Hub 账号/Token，规避匿名 100 次/6h/IP 限流 |
| **可切换缓存模式** | `off`（零磁盘纯流式）/ `disk`（本地磁盘，默认）/ `s3`（对象存储 S3 / MinIO / OSS / OBS，零依赖 AWS SigV4 签名）——按需应对「频繁拉取」与「仅拉一次」两类场景 |
| blob 回源重定向 | 对 `anonymous` 上游开启后，blob 缓存未命中直接 **307 重定向**到上游，本机不再搬运字节，大幅降带宽与内存压力 |
| **基础限流** | 每 IP + 全局双维度请求速率限制；`reject`（超限 429）/ `delay`（限速）两种模式 |
| **独立管理端口 + 热重载** | 独立 `admin_listen` 端口提供 `POST /reload`（兼 `SIGHUP`），不中断在途请求即可改配置 |
| HTTP / HTTPS 双协议 | 默认 HTTP（配合 `insecure-registries` 或 `http://` 镜像即用），可挂载证书启用 HTTPS |
| IP 白名单 | 默认开放，可配置仅允许你的国内服务器 IP/CIDR 访问，防带宽盗用 |
| Prometheus 监控 | 内置 `/metrics` 端点：拉取数、缓存命中/未命中、回源字节、**每客户端流量** `dmp_client_bytes_total`、上游耗时直方图、在途请求、错误数 |
| 全链路日志 | 记录每条请求的方法、路径、客户端、上游地址、缓存命中/回源状态 |
| 一键部署 | `docker compose up -d` 即可在海外主机启动 |

### 1.2 环境要求与限制

**服务端（海外云主机）**

| 项目 | 要求 | 说明 |
| --- | --- | --- |
| 地理位置 | 中国大陆以外 | 必须能直连 Docker Hub / ghcr.io 等上游，这是加速的前提 |
| 公网地址 | 拥有公网 EIP | 国内服务器需要能访问到它 |
| 操作系统 | 任意 systemd 发行版 | 文档以 Ubuntu 26 LTS 为例 |
| 容器运行时 | Docker + Docker Compose v2 | 二进制部署方式则不需要 |
| 端口 | 放行 `8080/TCP` | 建议仅对国内 IP 开放 |
| 磁盘 | 建议大容量云盘 | 缓存镜像层用，容量决定能缓存多少镜像 |

**客户端（国内服务器）**

- 支持 Docker、containerd（K8s 节点）、Podman。
- HTTP 模式下必须把代理地址配置为 **insecure registry**（否则客户端会尝试 HTTPS 导致超时或 x509 错误）。

**已知限制**

- 仅加速**拉取（pull）**，不支持推送（push），也不支持 `docker search`。
- 上游私有仓库需要显式配置 `upstreams` 并注入凭证。
- 缓存淘汰按 LRU 执行，容量不足时较早缓存的镜像层会被清理并重新回源。

### 1.3 工作原理

```
国内 docker daemon ──HTTP──▶  海外 regway  ──HTTPS──▶  上游仓库
   docker pull EIP/busybox:1.38.0        (本服务)                         (Docker Hub 等)
                                  ├─ 解析路由: busybox → docker.io/library/busybox
                                  ├─ 代持上游 Token 鉴权
                                  ├─ 拉取并缓存镜像层
                                  └─ 回传国内
```

1. 国内 daemon 把镜像请求发到海外主机的 `EIP:8080`（形如 `/v2/<repo>/manifests/...`）。
2. 代理根据仓库名解析出真实上游（内嵌域名路由），并在云端完成上游的 Bearer Token 鉴权握手。
3. 代理向上游拉取 manifest 与 blob，写入本地磁盘缓存后回传给国内。
4. 国内重复拉取同一镜像层时直接命中缓存，不再回源，既加速又省海外带宽。

> 为什么不能直接让国内 daemon 用反向代理？因为上游在 401 响应里返回的 `WWW-Authenticate: Bearer realm=...` 指向国内机无法访问的认证服务。必须由懂 Registry V2 协议的智能代理在云端终结鉴权。

### 1.4 本次更新亮点

借鉴 [DaoCloud/crproxy](https://github.com/DaoCloud/crproxy) 与 [dqzboy/Docker-Proxy](https://github.com/dqzboy/Docker-Proxy) 的优秀思路，本次重点增强「缓存可控性」「可观测性」「安全性」与「运维友好度」：

| 编号 | 功能 | 要点 |
| --- | --- | --- |
| A | **对象存储后端（S3 / MinIO / OSS / OBS）** | `cache.mode: s3` 把缓存放进对象存储；零依赖 AWS SigV4 签名（仅标准库），无需第三方 SDK |
| B | **blob 回源重定向** | `proxy.redirect_blob_links: true` 时，对 `anonymous` 上游的 blob 307 重定向到上游，本机不搬运字节（仅对匿名上游生效，防凭证泄漏） |
| C | **凭据隔离 + 上游鉴权三态** | 剥离客户端 `Authorization`/`Proxy-Authorization`，只用服务端自己的上游凭证；上游支持 `token` / `anonymous` / `basic` 三态 |
| D | **基础限流** | 每 IP + 全局双维度，令牌桶实现；`reject`（429）/ `delay` 两模式 |
| E | **独立管理端口 + 热重载** | `server.admin_listen` 提供 `POST /reload` 与 `SIGHUP`，整体替换动态状态、**不中断在途请求** |
| F | **按客户端流量指标** | Prometheus `dmp_client_bytes_total{client=...}`，定位高频/大流量客户端 |
| ① | **GET 路径缓存命中服务 + 回源合并（singleflight）** | 修复此前 blob 缓存「只写不读」：GET 命中即直接返回；并发同 digest 回源请求自动合并，仅一名领导者真正回源、其余等待者从缓存服务，显著降低上游压力 |
| ② | **S3 缓存命中预签名重定向** | 仅 `cache.mode: s3` 生效：`proxy.s3_presign_redirect: true` 时，blob 命中即 307 到对象存储预签名 GET URL，客户端直连对象存储拉取、网关零搬运（需客户端可达对象存储） |

缓存模式开关设计：`off`（零磁盘纯流式，应对「仅拉一次新镜像」）/ `disk`（默认，应对「频繁拉取」）/ `s3`（应对大容量、多实例共享缓存）。详见 [docs/configuration.md](docs/configuration.md)。

> ① 借鉴 [OpenCIDN/ocimirror](https://github.com/OpenCIDN/ocimirror) 的回源合并思路（singleflight），并以零依赖标准库 `sync` 自实现；② 借鉴其 blob 缓存命中预签名重定向（SigV4 查询参数预签名）做法，同样零依赖实现。

---

## 二、快速开始（HTTP + EIP，最快跑通）

本节用最简单的方式：**海外主机直接用 EIP + HTTP**，国内侧配置后即可拉取。想用 HTTPS、域名、自定义端口等，见「四、自定义部署」。

> 变量约定：`<EIP>` = 你的海外主机公网 IP；代理端口默认 `8080`。

### 2.1 服务端快速部署（海外主机）

```bash
# 1. 取代码
git clone https://github.com/<your-org>/regway.git
cd regway/deploy

# 2. 复制配置文件（必须，否则 Docker 会把它创建成目录）
cp config.example.yaml config.yaml
#    可按需编辑：nano config.yaml（端口、缓存大小、白名单等）

# 3. 修改镜像地址（关键）
#    编辑当前目录下的 docker-compose.yml（位于 deploy/），把占位镜像改成你自己仓库构建成功的镜像：
#      image: ghcr.io/<你的GitHub用户名或组织>/regway:latest
#    未替换会导致 docker compose up -d 报找不到镜像。

# 4. 启动
docker compose up -d

# 5. 健康检查
curl http://localhost:8080/healthz   # 期望输出 ok
```

服务端启动完成。默认即为 HTTP 模式；`config.yaml` 已由示例复制，即使不编辑也能用内置默认值启动。

### 2.2 用户侧配置使用（国内服务器）

以下三种客户端**任选其一**，按你的实际环境选择。

#### 方式一：Docker

编辑 `/etc/docker/daemon.json`：

```json
{
  "insecure-registries": ["<EIP>:8080"],
  "registry-mirrors": ["http://<EIP>:8080"]
}
```

```bash
sudo systemctl restart docker
docker info | grep -A 5 "Insecure Registries"   # 确认输出包含 <EIP>:8080
```

拉取镜像：

```bash
# 自动经 mirror 加速
docker pull busybox:1.38.0

# 或显式指定代理前缀
docker pull <EIP>:8080/busybox:1.38.0
docker pull <EIP>:8080/k8s.gcr.io/pause:3.9
docker pull <EIP>:8080/ghcr.io/user/repo:tag
```

> ⚠️ `insecure-registries` 里只写 `<EIP>:8080`，**不要写 `0.0.0.0` 之类无效地址**，否则整个配置不生效、Docker 仍走 HTTPS 导致超时。

#### 方式二：containerd（K8s 节点）

为需要加速的上游创建 `hosts.toml`：

```bash
# Docker Hub
sudo mkdir -p /etc/containerd/certs.d/docker.io
sudo tee /etc/containerd/certs.d/docker.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry-1.docker.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF

# Kubernetes 上游
sudo mkdir -p /etc/containerd/certs.d/k8s.gcr.io
sudo tee /etc/containerd/certs.d/k8s.gcr.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry.k8s.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF

sudo systemctl restart containerd
```

拉取镜像：

```bash
# containerd
ctr images pull --plain-http <EIP>:8080/library/busybox:1.38.0

# crictl（K8s 节点常用）
crictl pull <EIP>:8080/library/busybox:1.38.0

# 配置了 hosts.toml 后，Pod 里直接写 docker.io/library/xxx 即可自动加速
```

仓库也提供一键脚本，自动为 8 个主流上游生成配置：

```bash
sudo ./examples/containerd/setup.sh http://<EIP>:8080
sudo systemctl restart containerd
```

#### 方式三：Podman

**方式 A：显式拉取**（HTTP 需加 `--tls-verify=false`）

```bash
podman pull --tls-verify=false <EIP>:8080/busybox:1.38.0
```

**方式 B：配置镜像加速（推荐，之后无需每次加参数）**

```bash
sudo tee /etc/containers/registries.conf.d/regway.conf > /dev/null <<'EOF'
[[registry]]
prefix = "docker.io"
location = "registry-1.docker.io"

[[registry.mirror]]
location = "<EIP>:8080"
insecure = true
EOF
```

之后直接拉取即可自动加速：

```bash
podman pull busybox:1.38.0
```

> rootless 模式下配置文件路径为 `~/.config/containers/registries.conf.d/`。

### 2.3 验证

国内侧拉取后，在海外主机查看日志，应看到请求记录：

```bash
docker compose logs -f
```

```text
[startup] config=/etc/regway/config.yaml log_access=true tls=false
ACCESS HEAD /v2/library/busybox/manifests/1.38.0 ...
[proxy] manifest repo=busybox ref=1.38.0 upstream=registry-1.docker.io upRepo=library/busybox
[proxy] blob repo=busybox digest=sha256:... upstream=registry-1.docker.io upRepo=library/busybox
```

第二次拉取同一镜像会命中缓存，速度明显更快。

> 三种客户端的纯配置速查（省略原理、只给可复制片段与对比表）见 [docs/usage.md](docs/usage.md)。

---

## 三、配置说明

全部配置项、HTTP / HTTPS 完整示例、路由规则与环境变量，详见 [docs/configuration.md](docs/configuration.md)。

---

## 四、自定义部署

环境准备、二进制 + systemd 部署、Docker Compose 部署、HTTPS 与域名配置、使用方法、运维与排错，详见 [docs/deployment.md](docs/deployment.md)。

---

## 五、安全说明

- 服务暴露在公网 EIP 上，**默认允许所有人使用**，存在被第三方蹭带宽的风险。建议：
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
- 启用 HTTPS 可进一步防中间人，但需要你为 EIP 绑定域名并配置证书（修改 `server.tls`）。
- **凭据隔离**：代理向上游转发前会剥离客户端的 `Authorization` / `Proxy-Authorization`，仅使用服务端自己的上游凭证；上游支持 `token` / `anonymous` / `basic` 三态（见 [docs/configuration.md](docs/configuration.md) 的 `upstreams.auth_type`）。
- **管理端口暴露告警**：`server.admin_listen` 提供配置热重载，**刻意不受 `allowlist` 约束**。务必只监听回环或内网地址（如 `127.0.0.1:18099`），监听在 `0.0.0.0` / 公网时启动会打印 `[WARN]`。该端口一旦公网可达，等于把「改配置」的能力交给了任意能连上的人。
- Docker Hub 凭证等敏感项只通过环境变量注入，不写入配置文件。

---

## 六、开发

开发环境搭建、代码架构、测试与调试、CI/CD 与发布流程，详见 [docs/development.md](docs/development.md)。

---

## 七、常见问题

**Q：为什么 `docker pull <EIP>:8080/busybox` 报 x509 / 超时 / 要求登录？**
A：默认 HTTP。需在 `/etc/docker/daemon.json` 加入 `"insecure-registries": ["<EIP>:8080"]` 后重启 docker；**不要**把 `"0.0.0.0"` 等无效地址写进该数组，否则 Docker 仍走 HTTPS 导致超时。

**Q：配置了 `registry-mirrors` 但不生效？**
A：确认地址是 `http://<EIP>:8080`（HTTP 需显式 `http://`）；`insecure-registries` 中只写实际代理地址；重启 docker 守护进程；检查 `curl http://<EIP>:8080/healthz` 是否可达。

**Q：服务侧看不到拉取日志？**
A：默认开启 `server.log_access=true`。容器部署执行 `docker compose logs -f mirror`；二进制部署执行 `journalctl -u regway -f`。日志会输出每条请求的方法、路径、客户端 IP、上游地址、缓存命中/回源状态。

**Q：Docker Hub 拉取频繁 429？**
A：在海外代理主机设置 `DOCKERHUB_USERNAME` / `DOCKERHUB_PASSWORD` 环境变量注入账号，提升限额。

**Q：能否代理私有仓库？**
A：可在 `upstreams` 追加私有上游；需要账号鉴权时通过 `DMP_AUTH_<NAME>_USER/PASS` 注入。注意私有仓库流量与凭证安全。

**Q：缓存占满磁盘？**
A：设置 `cache.max_size_mb`，超出后按 LRU 自动淘汰；也可挂载大容量云盘到 `/cache`。

**Q：只想「拉一次新镜像」、不想落盘缓存？**
A：把 `cache.mode` 设为 `off`（零磁盘纯流式）。也可选 `s3` 把缓存放进对象存储，多实例共享、容量弹性。详见 [docs/configuration.md](docs/configuration.md) 的 `cache.mode`。

**Q：被单一客户端打满带宽？**
A：开启 `ratelimit`（每 IP + 全局双维度，`reject` 模式超限返回 429）；配合 `allowlist` 与云防火墙做纵深。另外 `/metrics` 的 `dmp_client_bytes_total{client=...}` 可定位大流量客户端。

**Q：改了配置必须重启服务？**
A：不需要完全重启。向独立管理端口发 `POST /reload`，或对进程发 `SIGHUP`，即可热重载（不中断在途请求）。管理端口由 `server.admin_listen` 配置，务必只监听回环/内网。

---

## 许可证

[MIT](LICENSE)
