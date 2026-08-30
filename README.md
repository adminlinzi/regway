# regway

一个部署在**海外云主机**上的容器镜像代理加速服务，让**国内服务器**无需科学上网即可高速拉取 Docker Hub、Kubernetes、GitHub、Quay 等海外镜像仓库的镜像。

- 国内服务器执行 `docker pull <EIP>:8080/busybox:1.38.0` 即可拉到 Docker Hub 原版镜像
- 或在国内 `daemon.json` 中配置镜像加速地址后，`docker pull busybox:1.38.0` 自动加速
- K8s 节点通过 containerd `hosts.toml` 配置同样的加速
- 代码开源、GitHub Actions 自动构建多平台镜像与正式 Release

---

## 一、功能特性

| 能力 | 说明 |
| --- | --- |
| 多上游支持 | Docker Hub、registry.k8s.io、k8s.gcr.io、gcr.io、ghcr.io、quay.io、mcr.microsoft.com、public.ecr.aws，并可通过配置追加任意私有/自定义上游 |
| 内嵌域名路由 | `EIP/k8s.gcr.io/pause` 自动识别为 k8s 上游；`EIP/busybox` 自动补 `library/` 视为 Docker Hub |
| 云端终结鉴权 | 代理在海外完成上游 Bearer Token 握手（国内机访问不到 `auth.docker.io` 等 realm，必须由代理代持） |
| Docker Hub 限额提升 | 可选注入 Docker Hub 账号/Token，规避匿名 100 次/6h/IP 限流 |
| 本地磁盘缓存 | 镜像层(blob)按 digest 永久缓存，manifest 带 TTL，超出容量按 LRU 淘汰 |
| HTTP / HTTPS 双协议 | 默认 HTTP（配合 `insecure-registries` 或 `http://` 镜像即用），可挂载证书启用 HTTPS |
| IP 白名单 | 默认开放，可配置仅允许你的国内服务器 IP/CIDR 访问，防带宽盗用 |
| Prometheus 监控 | 内置 `/metrics` 端点：拉取数、缓存命中/未命中、回源字节、上游耗时直方图、在途请求、错误数 |
| 一键部署 | `docker compose up -d` 即可在海外主机启动 |
| 自动化发布 | 打 `v*` tag 自动构建多平台镜像推 GHCR、产出二进制 release 资产、自动生成 release notes |

---

## 二、工作原理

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

---

## 三、快速开始（海外主机）

```bash
# 1. 取代码
git clone https://github.com/<your-org>/regway.git
cd regway

# 2.（可选）准备配置
cp config.example.yaml config.yaml

# 3. 修改镜像地址（关键）
# docker-compose.yml 中默认是 ghcr.io/<your-org>/regway:latest
# 请替换 <your-org> 为你的 GitHub 用户名或组织名，
# 并确保已通过 Actions 构建推送对应镜像（README 下方有发布流程）。
# 若未替换，docker compose up -d 会报找不到镜像。

# 4. 启动
docker compose up -d

# 5. 健康检查
curl http://localhost:8080/healthz   # -> ok
```

镜像默认从 GHCR 拉取。首次部署前必须先完成一次 GitHub Actions 构建，或编辑 `docker-compose.yml` 取消 `build: .` 注释改为本地构建。

---

## 四、配置说明

配置以 `config.yaml` 为主，**敏感项（Docker Hub 凭证）通过环境变量注入**，不写入文件。所有字段均可省略，省略即使用内置默认值。

```yaml
server:
  listen: ":8080"
  tls:
    enabled: false
    cert_file: ""
    key_file: ""

cache:
  enabled: true
  dir: "./cache"
  max_size_mb: 10240
  manifest_ttl_minutes: 60

upstreams:
  # - name: "registry.example.com"
  #   registry: "registry.example.com"

allowlist:
  # - "203.0.113.10"
  # - "10.0.0.0/8"
```

字段含义详见 [docs/configuration.md](docs/configuration.md)。

环境变量覆盖：

| 变量 | 作用 |
| --- | --- |
| `CONFIG_FILE` | 指定配置文件路径 |
| `LISTEN` | 覆盖监听地址 |
| `CACHE_DIR` | 覆盖缓存目录 |
| `CACHE_MAX_SIZE_MB` | 覆盖缓存上限 |
| `DOCKERHUB_USERNAME` / `DOCKERHUB_PASSWORD` | Docker Hub 账号/Token，提升限额 |
| `DMP_AUTH_<NAME>_USER` / `DMP_AUTH_<NAME>_PASS` | 任意上游的账号/密码（`<NAME>` 为上游 name，点等非法字符替换为 `_`，如 `DOCKER_IO`） |
| `METRICS_ENABLED` / `METRICS_PATH` | 覆盖 Prometheus 指标端点开关与路径 |

---

## 五、部署

完整部署步骤（海外云主机准备、防火墙、HTTPS、systemd 备选方案）见 [docs/deployment.md](docs/deployment.md)。

最小步骤：

1. 海外主机开放入站 `8080/TCP`（建议仅对你的国内 IP 开放，或配合 `allowlist`）。
2. `docker compose up -d` 启动服务。
3. 验证：`curl http://<EIP>:8080/healthz`。

---

## 六、使用方法

### 6.1 方式 A：显式指定代理仓库（Docker）

国内服务器直接把镜像名前缀写成 `EIP:8080`：

```bash
docker pull <EIP>:8080/busybox:1.38.0
docker pull <EIP>:8080/k8s.gcr.io/pause:3.9
docker pull <EIP>:8080/ghcr.io/user/repo:tag
```

> 注意：Docker 把 `EIP:8080` 视为一个 registry。默认走 HTTP 时，需把该地址加入 `insecure-registries`（见下）。

### 6.2 方式 B：配置 daemon.json 镜像加速（Docker）

编辑 `/etc/docker/daemon.json`：

```json
{
  "insecure-registries": ["<EIP>:8080"],
  "registry-mirrors": ["http://<EIP>:8080"]
}
```

> ⚠️ `insecure-registries` 里只写 `<EIP>:8080`，不要写 `0.0.0.0` 之类无效地址，否则整个配置不生效、Docker 仍用 HTTPS 导致超时。

```bash
sudo systemctl restart docker
```

重启后，`docker pull busybox:1.38.0` 会自动经代理加速（代理自动补 `library/`）。

若启用 HTTPS，把 `http://` 换成 `https://`，并确保证书受信任（自签仍需 `insecure-registries` 或把 CA 加入系统信任链）。

### 6.3 K8s / containerd 节点加速

在 K8s 节点上，为各上游配置 containerd 镜像（`hosts.toml`，k8s 1.20+ 推荐，无需改 kubelet）：

```bash
# 以 Docker Hub 为例
sudo mkdir -p /etc/containerd/certs.d/docker.io
sudo tee /etc/containerd/certs.d/docker.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry-1.docker.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF
```

其它上游同理，例如 k8s.gcr.io：

```bash
sudo mkdir -p /etc/containerd/certs.d/k8s.gcr.io
sudo tee /etc/containerd/certs.d/k8s.gcr.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry.k8s.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF
```

> 简写：把所有上游都指向同一个代理时，也可只为 `docker.io` 配 mirror，多数 K8s 镜像经此加速；需要拉取 `k8s.gcr.io`/`ghcr.io` 等时再分别加 `hosts.toml`。
> 改完无需重启节点，containerd 会即时生效（必要时 `systemctl restart containerd`）。

更详细的 Docker / K8s / containerd 配置见 [docs/usage.md](docs/usage.md)。

### 6.4 监控（Prometheus）

服务内置 `/metrics` 端点（默认开启，可用 `server.metrics` 关闭或改路径），输出原生 Prometheus 文本格式，可被 Prometheus / VictoriaMetrics 直接抓取：

- `dmp_pulls_total{upstream,type}`：拉取请求数
- `dmp_cache_hits_total` / `dmp_cache_misses_total`：缓存命中 / 回源次数（命中率 = 命中 / (命中+未命中)）
- `dmp_cache_bytes_total`：回源落盘累计字节
- `dmp_upstream_request_duration_seconds{upstream}`：上游耗时直方图
- `dmp_active_requests` / `dmp_errors_total{stage}`：在途请求与错误数

抓取配置与指标详解见 [docs/deployment.md](docs/deployment.md) 的「监控」一节。

---

## 七、安全说明

- 服务暴露在公网 EIP 上，**默认允许所有人使用**，存在被第三方蹭带宽的风险。建议：
  - 在 `config.yaml` 的 `allowlist` 填写你国内服务器的 IP/CIDR；或
  - 在云防火墙仅对国内 IP 开放 8080 端口。
- 镜像内容按 digest 校验，HTTP 明文下难以被篡改注入（digest 不匹配时客户端会拒绝）。
- 启用 HTTPS 可进一步防中间人，但需要你为 EIP 绑定域名并配置证书（修改 `server.tls`）。

---

## 八、开发与 CI

项目提供 `Makefile` 统一管理构建、测试、打包：

```bash
make build   # 编译二进制（注入版本/Commit/Date，输出 ./regway）
make test    # 运行全部单元测试（go test ./...）
make vet     # 静态检查（go vet ./...）
make run     # 以 config.yaml 直接运行
make docker  # 构建本地镜像 regway:<version>
make clean   # 删除编译产物
```

- 本地运行：`go run . -config config.yaml`
- 单元测试：`go test ./...`
- 打 tag 发布：`git tag v1.0.0 && git push origin v1.0.0`
  - Actions 自动构建 `linux/amd64` + `linux/arm64` 镜像推送到 `ghcr.io/<org>/regway`；
  - 同时产出二进制 release 资产并自动生成 release notes；
  - 二进制与镜像 tag 均对齐 `v1.0.0`。

详见 [docs/deployment.md](docs/deployment.md) 的部署章节。

---

## 九、常见问题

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

---

## 许可证

[MIT](LICENSE)
