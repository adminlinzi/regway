# 使用说明（Docker & K8s 加速配置）

本文档详述国内服务器侧如何让镜像流量经由 `regway` 加速。

- 约定：`<EIP>` 为海外代理主机公网 IP（或域名）；端口默认 `8080`。
- 默认服务为 HTTP；若启用 HTTPS，把下文的 `http://` 换成 `https://` 并确保证书受信。

---

## 一、Docker 守护进程加速

### 方式 A：显式带代理前缀

直接把镜像名前缀写成代理地址，无需改 daemon 配置：

```bash
docker pull <EIP>:8080/busybox:1.38.0
docker pull <EIP>:8080/k8s.gcr.io/pause:3.9
docker pull <EIP>:8080/ghcr.io/user/repo:tag
```

> HTTP 下，Docker 把 `<EIP>:8080` 视为一个 registry。需在 `daemon.json` 加入 `insecure-registries`（见方式 B），否则会报 `x509` 或要求登录。

### 方式 B：配置 `registry-mirrors`（推荐，改一处全局生效）

编辑 `/etc/docker/daemon.json`：

```json
{
  "registry-mirrors": ["http://<EIP>:8080"]
}
```

重启守护进程：

```bash
sudo systemctl daemon-reload
sudo systemctl restart docker
```

之后普通命令自动加速：

```bash
docker pull busybox:1.38.0            # -> 代理自动补 library/ 并回源 Docker Hub
docker pull nginx:alpine         # 同上
docker pull k8s.gcr.io/pause:3.9 # -> 代理自动识别 k8s 上游
```

> 若代理启用 HTTPS 且证书受信，把 `http://` 改为 `https://`；自签证书仍需 `insecure-registries`。

---

## 二、K8s / containerd 节点加速

K8s 节点通常使用 containerd。为各上游配置 `hosts.toml`（k8s 1.20+ 推荐，无需修改 kubelet、无需改主配置）。

### 2.1 Docker Hub

```bash
sudo mkdir -p /etc/containerd/certs.d/docker.io
sudo tee /etc/containerd/certs.d/docker.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry-1.docker.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF
```

### 2.2 Kubernetes 镜像（k8s.gcr.io / registry.k8s.io）

```bash
sudo mkdir -p /etc/containerd/certs.d/k8s.gcr.io
sudo tee /etc/containerd/certs.d/k8s.gcr.io/hosts.toml > /dev/null <<'EOF'
server = "https://registry.k8s.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
EOF
```

> 同理可为 `ghcr.io`、`quay.io`、`gcr.io`、`mcr.microsoft.com`、`public.ecr.aws` 各建一份 `hosts.toml`，把 `server` 设为对应上游官方地址、`host."http://<EIP>:8080"` 指向代理。所有上游共用同一个代理地址即可。

为免去逐份手写，仓库提供一键脚本 `examples/containerd/setup.sh`，自动为上述 8 个主流上游生成 `hosts.toml`：

```bash
# 用法：./setup.sh <代理地址>
sudo ./examples/containerd/setup.sh http://<EIP>:8080
# 脚本会在 /etc/containerd/certs.d/<registry>/hosts.toml 写入配置
sudo systemctl restart containerd
```

### 2.3 生效

```bash
sudo systemctl restart containerd
```

containerd 会即时读取 `certs.d` 配置；必要时再重启 `kubelet`。随后 Pod 拉取镜像将经代理加速：

```bash
kubectl run test --image=k8s.gcr.io/pause:3.9 --restart=Never
kubectl describe pod test   # 观察 Image 拉取是否经代理、是否变快
```

### 2.4 仅加速 Docker Hub 的简写

若只配 `docker.io` 的 `hosts.toml`，大部分 K8s 基础镜像（命名含 `docker.io/library/...` 或显式 `docker.io/...`）也会经代理。需要拉取其它注册域时再补对应 `hosts.toml`。

---

## 三、排错

| 现象 | 原因 / 解决 |
| --- | --- |
| `x509: certificate signed by unknown authority` | HTTP 模式下未配 `insecure-registries`；或在 `daemon.json` 加入 `"insecure-registries": ["<EIP>:8080"]` 后重启；或启用 HTTPS 并配受信证书 |
| `registry-mirrors` 不生效 | 确认地址带 `http://`；重启 docker；`curl http://<EIP>:8080/healthz` 确认可达 |
| Docker Hub 频繁 `429 Too Many Requests` | 在代理主机设置 `DOCKERHUB_USERNAME` / `DOCKERHUB_PASSWORD` 提升限额 |
| K8s 节点仍走直连 | 检查 `hosts.toml` 路径（`<registry>/hosts.toml`）、`capabilities = ["pull"]`；重启 containerd |
| 拉取私有仓库失败 | 在代理 `upstreams` 追加该上游，并用 `DMP_AUTH_<NAME>_USER/PASS` 注入凭证 |
| 缓存撑满磁盘 | 调大 `cache.max_size_mb` 或挂载更大云盘到 `/cache` |
| 国内侧报 `Client.Timeout exceeded` / `x509` | 确认 `daemon.json` 的 `insecure-registries` 只写 `"<EIP>:8080"`，不要写 `"0.0.0.0"`；重启 docker 后用 `docker info \| grep -A 5 "Insecure Registries"` 验证 |
| 服务侧看不到拉取日志 | 默认 `server.log_access=true`；容器内执行 `docker compose logs -f mirror` 查看实时请求与上游回源日志 |

---

## 四、验证加速效果

```bash
# 海外代理侧：首次拉取会回源并缓存
time curl -s -o /dev/null -w "%{http_code}\n" http://<EIP>:8080/v2/library/busybox/manifests/1.38.0

# 国内侧：第二次拉取应明显快于首次（命中缓存）
time docker pull <EIP>:8080/busybox:1.38.0
```
