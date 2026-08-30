# 开发文档

本文档面向 regway 的开发者与贡献者，目标是让你**从零复现开发环境**、**理解代码架构**、**能够快速开发、调试与测试**。

---

## 1. 开发环境要求

| 组件 | 版本要求 | 说明 |
| --- | --- | --- |
| Go | **1.27 或更高** | `go.mod` 声明 `go 1.27` |
| Git | 任意现代版本 | 获取代码、版本注入依赖 `git describe` |
| Make | 可选 | 项目提供 `Makefile` 统一入口，非必需 |
| Docker | 可选 | 仅在构建镜像 / 容器化调试时需要 |
| 网络 | 能访问上游 registry | 需要访问 `registry-1.docker.io`、`ghcr.io` 等做联调 |

验证 Go 环境：

```bash
go version   # 期望 go1.27.x 或更高
```

> 国内开发者建议配置模块代理加速依赖下载：
> ```bash
> go env -w GOPROXY=https://goproxy.cn,direct
> ```

---

## 2. 获取代码与目录结构

```bash
git clone https://github.com/<你的仓库>/regway.git
cd regway
```

目录结构：

```
regway/
├── main.go                         # 程序入口：配置加载、路由注册、HTTP Server、访问日志中间件
├── go.mod / go.sum                 # Go 模块定义（唯一外部依赖 gopkg.in/yaml.v3）
├── Makefile                        # build / test / vet / run / docker 等常用命令
├── build/                          # 容器镜像构建专用目录
│   └── Dockerfile                  # 多阶段构建（golang:1.27.0-alpine → alpine:3.23.5）
├── deploy/                         # 部署专用目录（与代码分离）
│   ├── docker-compose.yml          # 一键部署编排
│   ├── config.example.yaml         # 配置文件示例
│   ├── .env.example                # 部署环境变量模板
│   └── regway.service             # systemd unit 模板
├── internal/                       # 内部包（不对外暴露）
│   ├── config/                     # 配置加载、默认值、环境变量注入
│   │   ├── config.go
│   │   └── config_test.go
│   ├── registry/                   # Registry V2 代理核心
│   │   ├── proxy.go               # HTTP handler：manifest / blob / tags 处理
│   │   ├── router.go              # 仓库路径 → 上游的路由解析
│   │   ├── upstream.go            # 上游请求 + Bearer Token 鉴权
│   │   └── *_test.go
│   ├── cache/                     # 本地磁盘缓存（blob 永久 + manifest TTL + LRU）
│   │   ├── cache.go
│   │   └── cache_test.go
│   ├── metrics/                   # Prometheus 指标（零依赖原生文本格式）
│   │   ├── metrics.go
│   │   └── metrics_test.go
│   └── version/                   # 版本信息（由 ldflags 注入）
│       └── version.go
├── examples/
│   └── containerd/setup.sh         # containerd hosts.toml 一键配置脚本（可选）
├── docs/                           # 文档
└── .github/workflows/
    └── release.yml                # GitHub Actions 发布流水线
```

---

## 3. 依赖说明

项目**刻意保持极低的外部依赖**，只有 1 个：

```
require gopkg.in/yaml.v3 v3.0.1
```

其余全部使用 Go 标准库：

- `net/http`：HTTP 服务与上游请求
- `log`：日志输出
- `net`：IP / CIDR 解析（白名单）
- `io` / `os`：缓存文件读写
- `regexp`：路径解析与环境变量 key 规范化
- `sync`：token 缓存与指标并发保护

> **设计约束**：新增功能请优先使用标准库。引入外部依赖需要在 PR 中说明理由（体积、安全性、维护活跃度）。

安装 / 同步依赖：

```bash
go mod download    # 下载依赖
go mod tidy        # 整理 go.mod / go.sum
```

---

## 4. 快速开始（5 分钟跑起开发环境）

### 4.1 运行测试确认环境正常

```bash
go test ./...
```

期望输出：

```
ok  	regway/internal/cache
ok  	regway/internal/config
ok  	regway/internal/metrics
ok  	regway/internal/registry
```

### 4.2 本地编译并运行

```bash
# 编译（Makefile 会自动注入版本/Commit/Date）
make build
# 等价于：
# go build -ldflags "-s -w -X regway/internal/version.Version=$(git describe --tags --always) \
#                    -X regway/internal/version.Commit=$(git rev-parse --short HEAD) \
#                    -X regway/internal/version.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o regway .

# 直接运行（使用默认配置，监听 :8080）
./regway

# 或指定配置文件
./regway -config ./deploy/config.example.yaml

# 或用 go run（开发时最快）
go run . -config ./deploy/config.example.yaml
```

### 4.3 验证服务可用

另开一个终端：

```bash
# 健康检查
curl http://localhost:8080/healthz
# -> ok

# 拉取 manifest（会真实回源 Docker Hub）
curl -s http://localhost:8080/v2/library/busybox/manifests/1.38.0 | head -c 300

# 查看指标
curl http://localhost:8080/metrics | head -20

# 查看版本
./regway -version
```

此时终端里应能看到访问日志与 `[proxy]` 处理日志：

```text
[startup] config=./deploy/config.example.yaml log_access=true tls=false
ACCESS GET /v2/library/busybox/manifests/1.38.0 ...
[proxy] manifest repo=busybox ref=1.38.0 upstream=registry-1.docker.io upRepo=library/busybox
[proxy] upstream response ... status=200
```

### 4.4 用真实 docker pull 联调

```bash
# 在本机 /etc/docker/daemon.json 加入 insecure-registries 后重启 docker
# {"insecure-registries": ["127.0.0.1:8080"]}

docker pull 127.0.0.1:8080/busybox:1.38.0
```

这是最接近生产的验证方式，会完整走 manifest → blob 的流程。

---

## 5. Makefile 命令详解

```bash
make build    # 编译二进制，输出 ./regway（注入版本信息）
make test     # 运行全部单元测试
make vet      # 静态检查
make run      # go run . -config config.yaml（该文件可不存在：缺失时自动用内置默认值；也可改为指向 deploy/config.example.yaml）
make tidy     # go mod tidy
make docker   # 构建本地镜像 regway:<version>
make clean    # 删除编译产物
```

常用组合（提交前必跑）：

```bash
make vet && make test
```

---

## 6. 测试

### 6.1 运行测试

```bash
# 全部测试
go test ./...

# 单个包
go test ./internal/registry -v

# 单个用例
go test ./internal/registry -run TestResolve -v

# 带覆盖率
go test ./... -cover

# 生成覆盖率 HTML 报告
go test ./... -coverprofile=cover.out && go tool cover -html=cover.out
```

### 6.2 现有测试覆盖

| 包 | 测试文件 | 覆盖内容 |
| --- | --- | --- |
| `internal/registry` | `router_test.go` | 路由解析：Docker Hub 单段/多段、注册域识别、**未知注册域拒绝（SSRF 防护）** |
| `internal/registry` | `proxy_test.go` | 路径正则、IP 白名单、**未知注册域/SSRF 向量返回 404、非法 digest 返回 400** |
| `internal/registry` | `upstream_test.go` | `WWW-Authenticate` Bearer 挑战头解析 |
| `internal/cache` | `cache_test.go` | 缓存读写、**digest 校验与 blob 路径穿越拒绝**（`IsValidDigest` / `blobPath`） |
| `internal/config` | `config_test.go` | 配置默认值与环境变量注入 |
| `internal/metrics` | `metrics_test.go` | 指标累加与文本格式输出 |

### 6.3 编写测试的原则

- 测试**不要真实访问网络**。上游相关的测试用本地 `httptest.Server` 模拟。
- 路径解析、路由、配置这类纯逻辑必须有单元测试。
- 修改 `proxy.go` 的处理逻辑后，同步更新对应断言（例如 manifest 路径里的 ref 必须和期望值一致，否则测试会失败）。

示例（模拟上游）：

```go
srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
    w.WriteHeader(http.StatusOK)
    _, _ = w.Write([]byte(`{"schemaVersion":2}`))
}))
defer srv.Close()
```

---

## 7. 代码架构

### 7.1 包职责

| 包 | 职责 |
| --- | --- |
| `main` | 启动流程：加载配置 → 创建 cache/metrics/proxy → 注册路由 → 挂访问日志中间件 → 启动 HTTP(S) Server |
| `internal/config` | 配置加载、内置默认值、环境变量覆盖与凭证注入 |
| `internal/registry` | Registry V2 协议代理：路径解析、上游路由、Bearer 鉴权、缓存读写 |
| `internal/cache` | 本地磁盘缓存：blob 永久存储、manifest TTL、LRU 淘汰 |
| `internal/metrics` | Prometheus 指标：计数器、直方图、Gauge，输出原生文本格式 |
| `internal/version` | 版本信息占位变量，由 `-ldflags -X` 在构建时注入 |

### 7.2 请求处理流程

```
HTTP 请求 (GET/HEAD /v2/<repo>/manifests/<ref>)
   │
   ├─ accessLogMiddleware（main.go）：记录方法/路径/客户端/状态码/耗时
   │
   └─ Proxy.ServeHTTP（proxy.go）
        ├─ allowed()：IP 白名单校验，不通过返回 403
        ├─ /v2 ping：返回 200 + Docker-Distribution-Api-Version
        ├─ 正则匹配路径 → handleTags / handleManifest / handleBlob
        │
        └─ 以 manifest 为例：
             ├─ router.Resolve(repo) → (Upstream, upRepo, err)
             │    └─ err != nil（未知注册域）→ 返回 404，不向上游转发（防开放代理 / SSRF）
             ├─ HEAD：直接透传上游（不缓存）
             ├─ GET：查缓存
             │    ├─ 命中 → 直接返回，IncCacheHit
             │    └─ 未命中 → 请求上游
             │         ├─ Upstream.Do：401 → 解析 Bearer 挑战 → 取 token → 重试
             │         ├─ 非 200：原样透传状态码
             │         └─ 200：写回客户端 + 写入缓存，IncCacheMiss
             └─ 记录 [proxy] 日志与 Prometheus 指标
```

### 7.3 核心实现要点

#### 路由解析（`router.go`）

规则：路径首个分段**命中内置 / 已配置上游** → 视为注册域；含 `.` 但**未配置** → **拒绝（404）**；否则视为 Docker Hub（单段自动补 `library/`）。

| 输入 | 解析结果 |
| --- | --- |
| `busybox` | `docker.io` + `library/busybox` |
| `user/repo` | `docker.io` + `user/repo` |
| `k8s.gcr.io/pause` | `registry.k8s.io` + `pause` |
| `unknown.registry.io/foo` | **拒绝（404）**，必须在 `upstreams` 配置后才代理 |

#### Bearer 鉴权（`upstream.go`）

上游返回 401 时，从 `WWW-Authenticate` 解析 `realm` / `service` / `scope`，到 realm 换取 token 后重试。token 按 `service|scope` 缓存，提前 10 秒过期。

> 这是本项目的核心价值：国内机访问不到上游 realm，必须由代理在云端代持鉴权。
> `CheckRedirect` 会保留 `Authorization` 头，因为上游常 307 重定向到 CDN 签名地址。

#### 缓存策略（`cache.go`）

- **blob（镜像层）**：按 `sha256:<hex>` 永久缓存，不受 TTL 影响（内容寻址，不可变）。
- **digest 强校验**：写入前 `cache.IsValidDigest` 按 OCI 规范 `^[a-z0-9]+:[a-zA-Z0-9=_-]+$` 校验，
  非法 digest（含 `../` 穿越）在 `blobPath` 阶段直接报错，HTTP 层返回 400，绝不落盘、绝不穿越。
- **manifest**：带 TTL（默认 60 分钟），因为 tag 可移动。
- **淘汰**：超过 `max_size_mb` 时按 LRU（最近最少访问）淘汰 blob。
- 写入走流式（`PutBlobStream`），边下边传给客户端边落盘，不占用额外内存。

#### 指标（`metrics.go`）

零依赖实现 Prometheus 文本格式。所有指标前缀 `dmp_`。新增指标时：

1. 在 `metrics.go` 定义字段与累加方法
2. 在输出函数中追加文本行
3. 在 `metrics_test.go` 补断言
4. 在 `docs/deployment.md` 的指标表补充说明

---

## 8. 如何添加新功能

### 8.1 新增一个上游 registry

内置上游在 `internal/config/config.go` 的 `DefaultUpstreams()`：

```go
func DefaultUpstreams() []UpstreamConfig {
    return []UpstreamConfig{
        {Name: "docker.io", Registry: "registry-1.docker.io"},
        // 追加：
        // {Name: "new.registry.io", Registry: "new.registry.io"},
    }
}
```

或者在用户 `config.yaml` 里追加（无需改代码）。

### 8.2 新增一个配置项

1. 在 `internal/config/config.go` 的对应结构体加字段与 `yaml` tag
2. 在 `Load()` 的默认值里设置默认
3. 如需环境变量覆盖，在 `applyEnv()` 追加读取逻辑
4. 在 `deploy/config.example.yaml` 与 `docs/configuration.md` 补充说明
5. 在 `config_test.go` 补断言

### 8.3 新增一个指标

见 7.3「指标」小节的步骤。

---

## 9. 调试技巧

### 9.1 打开详细日志

默认 `server.log_access=true` 已输出访问日志与 `[proxy]` 处理日志。若被关闭：

```bash
LOG_ACCESS=true ./regway -config ./config.yaml
```

### 9.2 观察单个请求

```bash
# 终端 1
./regway -config ./config.yaml

# 终端 2
curl -v http://localhost:8080/v2/library/busybox/manifests/1.38.0
```

日志会显示：路由解析结果 → 缓存命中/未命中 → 上游 URL → 上游状态码。

### 9.3 模拟上游 401 鉴权流程

用 `httptest` 写一个先返回 401 + `WWW-Authenticate`、再返回 200 的假上游，验证 `Upstream.Do` 的取 token 重试逻辑（参见 `upstream_test.go` 的写法）。

### 9.4 缓存目录排查

```bash
# 二进制模式默认缓存目录按 config.yaml 的 cache.dir
ls -la ./cache
du -sh ./cache
```

### 9.5 常见问题：修改了代码但容器里没生效

容器运行的是**已构建的镜像**。改完代码必须重新构建：

```bash
# 进入部署目录（compose 文件与 config.yaml 都在 deploy/ 下）
cd deploy

# ⚠️ 构建/启动前必须保证 config.yaml 已存在：
#    cp config.example.yaml config.yaml
#    否则 Docker 会把缺失的文件挂载点创建成目录，导致
#    "read /etc/regway/config.yaml: is a directory" 启动失败。

# 本地构建并启动（--build 重新构建镜像以纳入代码改动）
docker compose up -d --build

# 或走 GitHub Actions：提交代码 → 打新 tag → 拉取新镜像
```

---

## 10. 代码规范

提交前必跑：

```bash
gofmt -l .        # 检查格式，不应有输出
gofmt -w .        # 自动格式化
go vet ./...      # 静态检查
go test ./...     # 单元测试
```

约定：

- **Go 版本**：保持 `go.mod` 的 `go 1.27`，不使用更高版本才有的语法。
- **依赖**：优先标准库，新增外部依赖需说明理由。
- **日志**：统一使用标准库 `log`，前缀 `[proxy]`（代理逻辑）/ `[startup]`（启动）/ `ACCESS`（访问日志）。
- **错误处理**：不要忽略错误；向上游返回 5xx 时同时在日志中记录原因。
- **敏感信息**：凭证只通过环境变量注入，绝不写入 `config.yaml` 或代码。
- **注释**：导出的函数与类型必须有中文注释说明职责。

---

## 11. 构建与打包

### 11.1 本地构建

```bash
make build                    # 当前平台
GOOS=linux GOARCH=amd64 make build   # 交叉编译 amd64
GOOS=linux GOARCH=arm64 make build   # 交叉编译 arm64
```

### 11.2 构建镜像

```bash
make docker             # 产出 regway:<version>
# 或
docker build -f build/Dockerfile -t regway:dev .
```

`Dockerfile` 是多阶段构建：

1. `golang:1.27.0-alpine` 编译（注入 `VERSION` / `COMMIT` / `DATE`）
2. `alpine:3.23.5` 运行，非 root 用户（`dmp`，uid 10001），声明 `VOLUME /cache` 与 `EXPOSE 8080`

构建参数：

```bash
docker build -f build/Dockerfile \
  --build-arg VERSION=v1.0.1 \
  --build-arg COMMIT=$(git rev-parse --short HEAD) \
  --build-arg DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ) \
  -t regway:v1.0.1 .
```

---

## 12. CI/CD 与发布流程

### 12.1 流水线触发条件

`.github/workflows/release.yml` **仅在推送 `v*` tag 时触发**，普通分支推送不会触发。

### 12.2 流水线三个 Job

| Job | 作用 |
| --- | --- |
| `build` | matrix 构建 `amd64` / `arm64` 二进制，文件名携带 tag（如 `regway-linux-amd64-v1.0.1`），上传为 artifact |
| `image` | 用 buildx 构建多架构镜像，推送到 GHCR：`ghcr.io/<org>/regway:latest` 与 `:<tag>` |
| `release` | 按名下载两个 artifact 到 `dist/`，用 `softprops/action-gh-release` 创建 Release 并附加二进制资产 |

### 12.3 发布步骤

```bash
# 1. 提交代码
git add -A
git commit -m "feat: 某某功能"
git push origin master

# 2. 打 tag 并推送（触发流水线）
git tag v1.0.1
git push origin v1.0.1

# 3. 等待 Actions 完成，检查：
#    - Releases 页有 regway-linux-amd64-v1.0.1 / regway-linux-arm64-v1.0.1
#    - Packages 页有 ghcr.io/<org>/regway:latest 与 :v1.0.1
```

### 12.4 关键约定（改动流水线时注意）

- **镜像 tag 必须与代码 tag 一致**：`tags` 里同时写 `latest` 与 `${{ github.ref_name }}`。
- **制品文件名必须携带 tag**：构建后 `mv regway regway-linux-<arch>-<tag>`。
- **下载 artifact 必须按名逐个下载**：不要批量下载（大文件在批量解压时容易重试失败）。
- **不要生成 provenance/SBOM**：已设 `provenance: false` 与 `sbom: false`，否则 GHCR 会出现 `unknown/unknown` 平台 tag。

---

## 13. 贡献流程

1. Fork 仓库并创建特性分支：`git checkout -b feat/your-feature`
2. 编写代码 + 单元测试
3. 本地通过：`gofmt -l .` + `go vet ./...` + `go test ./...`
4. 提交（commit message 建议 `feat:` / `fix:` / `docs:` / `ci:` 前缀）
5. 推送分支并开 Pull Request，描述改动内容与测试方式
6. CI 通过后由维护者合并

---

## 14. 参考链接

- [配置说明](docs/configuration.md)
- [部署文档](docs/deployment.md)
- [使用说明（Docker / containerd）](docs/usage.md)
- Docker Registry V2 API：https://docs.docker.com/registry/spec/api/
- Docker Registry Token 鉴权：https://docs.docker.com/registry/spec/auth/token/
- OCI Distribution Specification：https://github.com/opencontainers/distribution-spec
