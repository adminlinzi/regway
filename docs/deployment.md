# 部署说明

本文档覆盖海外云主机上的一键部署、HTTPS、systemd 备选方案，以及 GitHub 发布流程。

## 一、海外主机一键部署

### 1. 前置条件

- 一台**中国大陆以外**的云主机（带宽越大、离源站越近越好），拥有公网 EIP。
- 已安装 Docker 与 Docker Compose v2。
- 防火墙放行 `8080/TCP`（建议仅对你国内 IP 开放，或配合 `allowlist`）。

### 2. 启动

```bash
git clone https://github.com/<your-org>/docker-mirror-proxy.git
cd docker-mirror-proxy
cp config.example.yaml config.yaml   # 可选
docker compose up -d
```

### 3. 验证

```bash
curl http://localhost:8080/healthz   # -> ok
```

### 4. 升级

```bash
docker compose pull
docker compose up -d
```

## 二、HTTPS（可选，推荐用于生产）

默认 HTTP 即可工作（国内需配 `insecure-registries` 或 `http://` 镜像）。若要 HTTPS：

1. 为 EIP 绑定一个域名（如 `mirror.example.com`），把 A 记录指向 EIP。
2. 申请证书（Let's Encrypt 或自签），得到 `fullchain.pem` 与 `privkey.pem`。
3. 修改 `config.yaml`：

```yaml
server:
  listen: ":8443"
  tls:
    enabled: true
    cert_file: "/etc/docker-mirror-proxy/fullchain.pem"
    key_file: "/etc/docker-mirror-proxy/privkey.pem"
```

4. 挂载证书并调整 `docker-compose.yml` 端口映射（`8443:8443`），重启。
5. 国内侧使用 `https://mirror.example.com:8443` 作为镜像地址，且无需 `insecure-registries`（证书受信时）。

> 自签证书：国内 daemon 需配置 `insecure-registries` 或把 CA 加入系统信任链。

## 三、systemd 部署（不使用 compose）

若希望以二进制直接运行，仓库已提供开箱即用的 unit 文件 `deploy/docker-mirror-proxy.service`，可直接复制使用（含 `RestartSec`、`CACHE_DIR` 等生产建议）：

```bash
# 下载 release 中的 docker-mirror-proxy-linux-amd64
sudo mv docker-mirror-proxy-linux-amd64 /usr/local/bin/docker-mirror-proxy
sudo chmod +x /usr/local/bin/docker-mirror-proxy

# 复制随仓库提供的 systemd unit（按需调整 Environment）
sudo cp deploy/docker-mirror-proxy.service /etc/systemd/system/
sudo mkdir -p /var/cache/docker-mirror-proxy
sudo systemctl daemon-reload
sudo systemctl enable --now docker-mirror-proxy
```

也可手写下述最小 unit（功能相同，仅缺 `RestartSec` 等加固项）：

```bash
sudo tee /etc/systemd/system/docker-mirror-proxy.service > /dev/null <<'EOF'
[Unit]
Description=docker-mirror-proxy
After=network.target

[Service]
ExecStart=/usr/local/bin/docker-mirror-proxy
Restart=on-failure
Environment=LISTEN=:8080
Environment=CACHE_DIR=/var/cache/docker-mirror-proxy
# Environment=DOCKERHUB_USERNAME=...
# Environment=DOCKERHUB_PASSWORD=...

[Install]
WantedBy=multi-user.target
EOF

sudo mkdir -p /var/cache/docker-mirror-proxy
sudo systemctl daemon-reload
sudo systemctl enable --now docker-mirror-proxy
```

## 四、GitHub 发布流程

项目已内置 `.github/workflows/release.yml`，实现「打 tag 自动发布」：

1. 在 GitHub 上 **Fork / 创建仓库**（建议名 `docker-mirror-proxy`）。
2. 推送代码：

```bash
git remote add origin git@github.com:<your-org>/docker-mirror-proxy.git
git push -u origin master
```

3. 打语义化 tag 并推送，触发 Actions：

```bash
git tag v1.0.0
git push origin v1.0.0
```

4. Actions 自动完成：
   - 构建 `linux/amd64` + `linux/arm64` 二进制，作为 Release 资产；
   - 构建多架构镜像推送到 `ghcr.io/<org>/docker-mirror-proxy:latest` 与 `:v1.0.0`；
   - 创建正式 Release，二进制资产附加上，并自动生成 release notes。
5. 首次推送镜像到 GHCR 需确保仓库的 **Actions 权限**允许 `packages: write`（workflow 已声明）。

> 镜像 tag 默认 `latest` + 版本号；国内主机 `docker compose pull` 即可获取最新版。

## 五、容量与运维

- 缓存目录建议在海外主机挂载大容量云盘，避免占满系统盘。
- 通过 `cache.max_size_mb` 控制上限，超出自动 LRU 淘汰。
- 观察日志：`docker compose logs -f mirror`。
- 更改 `config.yaml` 后 `docker compose restart mirror` 生效。

## 六、监控（Prometheus）

服务内置 Prometheus 指标端点（默认 `/metrics`，可通过 `server.metrics` 开关与改路径）。
指标均为零外部依赖的原生 Prometheus 文本格式，可被 Prometheus / VictoriaMetrics 直接抓取。

可用指标：

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `dmp_pulls_total{upstream,type}` | counter | 拉取请求数（type: manifest/blob/tags） |
| `dmp_cache_hits_total` | counter | 从本地磁盘缓存命中的次数 |
| `dmp_cache_misses_total` | counter | 回源次数（缓存未命中） |
| `dmp_cache_bytes_total` | counter | 回源落盘的累计字节数 |
| `dmp_errors_total{stage}` | counter | 各阶段错误数（manifest/blob/proxy/cache_write） |
| `dmp_upstream_request_duration_seconds{upstream}` | histogram | 上游请求耗时（秒） |
| `dmp_active_requests` | gauge | 在途请求数 |
| `dmp_build_info{version}` | gauge | 构建版本信息 |

Prometheus 抓取配置示例：

```yaml
scrape_configs:
  - job_name: docker-mirror-proxy
    metrics_path: /metrics
    static_configs:
      - targets: ["<EIP>:8080"]
```

> 指标端点默认与代理同端口暴露。若公网可达，建议在云防火墙仅对监控网段开放，或用反向代理加 Basic Auth 保护。
> 缓存命中率 = `dmp_cache_hits_total / (dmp_cache_hits_total + dmp_cache_misses_total)`，可用于评估加速收益。
