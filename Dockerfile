# 多阶段构建：构建阶段使用官方 golang 镜像，运行阶段使用极简 alpine。
FROM golang:1.23-alpine AS build
WORKDIR /src

# 优先使用国内 Go 模块代理，加速依赖下载。
ENV GOPROXY=https://goproxy.cn,direct GOSUMDB=sum.golang.org

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
RUN CGO_ENABLED=0 GOOS=linux go build \
    -ldflags "-s -w -X docker-mirror-proxy/internal/version.Version=${VERSION} -X docker-mirror-proxy/internal/version.Commit=${COMMIT} -X docker-mirror-proxy/internal/version.Date=${DATE}" \
    -o /out/docker-mirror-proxy .

FROM alpine:3.20
RUN adduser -D -u 10001 dmp
COPY --from=build /out/docker-mirror-proxy /usr/local/bin/docker-mirror-proxy
VOLUME ["/cache"]
EXPOSE 8080
USER dmp
ENTRYPOINT ["docker-mirror-proxy"]
