# 多阶段构建：构建阶段使用官方 golang 镜像，运行阶段使用极简 alpine。
FROM golang:1.27.0-alpine AS build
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
    -ldflags "-s -w -X regway/internal/version.Version=${VERSION} -X regway/internal/version.Commit=${COMMIT} -X regway/internal/version.Date=${DATE}" \
    -o /out/regway .

FROM alpine:3.23.5
RUN adduser -D -u 10001 dmp
COPY --from=build /out/regway /usr/local/bin/regway
VOLUME ["/cache"]
EXPOSE 8080
USER dmp
ENTRYPOINT ["regway"]
