# regway Makefile
# 常用开发 / 构建 / 发布命令。

BINARY  := regway
PKG     := regway
VERSION ?= $(shell git describe --tags --always 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X $(PKG)/internal/version.Version=$(VERSION) \
	-X $(PKG)/internal/version.Commit=$(COMMIT) \
	-X $(PKG)/internal/version.Date=$(DATE)

.PHONY: all build test vet run tidy clean docker image

all: build

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) .

test:
	go test ./...

vet:
	go vet ./...

run:
	go run . -config config.yaml

tidy:
	go mod tidy

clean:
	rm -f $(BINARY)

docker:
	docker build -f build/Dockerfile -t $(BINARY):$(VERSION) .
