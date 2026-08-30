# 三种客户端配置速查（Docker / containerd / Podman）

本文档是**国内服务器侧（客户端）**接入 `regway` 的纯配置速查表：只给可复制的片段与关键字段，省略原理。

- 服务端部署、HTTPS、域名、排错详见 [docs/deployment.md](deployment.md)；完整配置项见 [docs/configuration.md](configuration.md)。
- 约定：`<EIP>` 为海外代理主机公网 IP（或域名）；端口默认 `8080`；默认服务为 HTTP。
- HTTP 下，三种客户端都需把代理地址标记为 **insecure**（否则客户端走 HTTPS 导致超时 / x509）。

---

## 一、Docker

### 方式 A：显式带代理前缀（不改 daemon）

```bash
docker pull <EIP>:8080/busybox:1.38.0
docker pull <EIP>:8080/k8s.gcr.io/pause:3.9
docker pull <EIP>:8080/ghcr.io/user/repo:tag
```

### 方式 B：`registry-mirrors` + `insecure-registries`（推荐，改一处全局生效）

编辑 `/etc/docker/daemon.json`：

```json
{
  "insecure-registries": ["<EIP>:8080"],
  "registry-mirrors": ["http://<EIP>:8080"]
}
```

```bash
sudo systemctl daemon-reload
sudo systemctl restart docker
docker info | grep -A 5 "Insecure Registries"   # 确认包含 <EIP>:8080
```

之后普通命令自动加速：

```bash
docker pull busybox:1.38.0
docker pull nginx:alpine
docker pull k8s.gcr.io/pause:3.9
```

> ⚠️ `insecure-registries` 里只写 `<EIP>:8080`，**不要写 `0.0.0.0`** 等无效地址，否则整个配置被 Docker 忽略、仍走 HTTPS 导致超时。

---

## 二、containerd（K8s 节点）

为各上游创建 `hosts.toml`（k8s 1.20+ 推荐，无需改主配置）：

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

> 同理可为 `ghcr.io`、`quay.io`、`gcr.io`、`mcr.microsoft.com`、`public.ecr.aws` 各建一份 `hosts.toml`，把 `server` 设为对应上游官方地址即可，所有上游共用同一个代理地址。

一键脚本（自动为 8 个主流上游生成配置）：

```bash
sudo ./examples/containerd/setup.sh http://<EIP>:8080
sudo systemctl restart containerd
```

验证：

```bash
ctr images pull --plain-http <EIP>:8080/library/busybox:1.38.0
crictl pull <EIP>:8080/library/busybox:1.38.0
# 配置 hosts.toml 后，Pod 直接写 docker.io/library/xxx 即自动加速
```

---

## 三、Podman

### 方式 A：显式拉取（HTTP 需加 `--tls-verify=false`）

```bash
podman pull --tls-verify=false <EIP>:8080/busybox:1.38.0
```

### 方式 B：配置镜像加速（推荐，之后无需每次加参数）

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

之后直接拉取即自动加速：

```bash
podman pull busybox:1.38.0
```

> rootless 模式下配置文件路径为 `~/.config/containers/registries.conf.d/`。
> 需要加速其它注册域（如 `ghcr.io`）时，再追加一段 `[[registry]]` + `[[registry.mirror]]`，把 `prefix` / `location` 换成对应上游即可。

---

## 四、速查对比表

| 客户端 | 配置文件 | 关键配置 | HTTP 是否需 insecure | 验证命令 | 适用场景 |
| --- | --- | --- | --- | --- | --- |
| **Docker** | `/etc/docker/daemon.json` | `registry-mirrors` / `insecure-registries` | 是 | `docker pull` + `docker info \| grep Insecure` | 通用，单机 / CI |
| **containerd** | `/etc/containerd/certs.d/<reg>/hosts.toml` | `server` + `host."http://<EIP>:8080"` `capabilities=["pull"]` | 是（host 用 `http://`） | `ctr` / `crictl pull` | K8s 节点 |
| **Podman** | `/etc/containers/registries.conf.d/*.conf` | `[[registry.mirror]]` `location` `insecure=true` | 是（`insecure=true`） | `podman pull` | 无 daemon 的 RHEL / CoreOS / rootless |

---

## 五、排错速查

| 现象 | 原因 / 解决 |
| --- | --- |
| `x509: certificate signed by unknown authority` | HTTP 模式未标记 insecure；按上表把代理地址设为 insecure 后重启客户端 |
| `registry-mirrors` 不生效 | 地址带 `http://`；重启客户端；`curl http://<EIP>:8080/healthz` 确认可达 |
| Docker Hub 频繁 `429 Too Many Requests` | 代理主机设置 `DOCKERHUB_USERNAME` / `DOCKERHUB_PASSWORD` 提升限额 |
| K8s 节点仍走直连 | 检查 `hosts.toml` 路径（`<registry>/hosts.toml`）、`capabilities = ["pull"]`；重启 containerd |
| 拉取私有仓库失败 | 代理 `upstreams` 追加该上游，并用 `DMP_AUTH_<NAME>_USER/PASS` 注入凭证 |
| 缓存撑满磁盘 | 调大 `cache.max_size_mb` 或挂载更大云盘到 `/cache` |
| 想看每客户端拉取流量 / 排查大流量来源 | 访问 `/metrics`，看 `dmp_client_bytes_total{client="<IP>"}`；配合 `ratelimit` 限流生效时可见 429 |
| 国内侧 `Client.Timeout exceeded` / `x509` | `insecure-registries` 只写 `"<EIP>:8080"`，不要写 `"0.0.0.0"`；重启后用 `docker info` 验证 |
| 服务侧看不到拉取日志 | 默认 `server.log_access=true`；`docker compose logs -f mirror` 查看实时请求与上游回源日志 |
| 开启 `s3_presign_redirect` 后客户端拉取失败 / 超时 | 该开关会让 blob 命中时 307 到对象存储预签名 URL，**要求客户端能直接访问对象存储**。若客户端位于只能访问 regway 的内网，请关闭 `s3_presign_redirect`（disk 模式缓存命中仍由网关流式返回，不受影响） |
| 多节点同时拉取同一镜像层，上游压力仍偏高 | 并发「相同 digest」回源已自动合并（singleflight）：仅一名领导者真正回源，其余等待者从缓存服务。若仍偏高，多为不同层 / 不同 digest 的并发，属正常回源 |

---

## 六、验证加速效果

```bash
# 海外代理侧：首次拉取会回源并缓存
time curl -s -o /dev/null -w "%{http_code}\n" http://<EIP>:8080/v2/library/busybox/manifests/1.38.0

# 国内侧：第二次拉取应明显快于首次（命中缓存）
time docker pull <EIP>:8080/busybox:1.38.0
```
