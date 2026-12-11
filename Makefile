# 贾维斯 · Makefile
# 常用目标；所有目标都能在 Alpine/Debian 上直接跑（纯 Go，无 CGO）。

SHELL := /bin/sh
BINARY := jarvis
BIN_DIR := bin
WEB_DIR := web
EMBED_DIR := internal/web/webdist
GO ?= go

.PHONY: all build run dev test test-go test-e2e clean fmt vet web web-install tidy \
        build-all release docker

all: build

## 构建二进制（自动先构建前端，前端产物被 go:embed 内嵌）
build: web
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/$(BINARY) ./cmd/jarvis
	@echo "✓ $(BIN_DIR)/$(BINARY) 已生成"

## 只构建后端（不重建前端，用于后端迭代）
build-go:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -o $(BIN_DIR)/$(BINARY) ./cmd/jarvis

## 运行
run: build
	./$(BIN_DIR)/$(BINARY)

## 开发模式：后端带 --static 指向 vite 的 dist，或直接用两个终端
dev:
	@echo "终端 1:  make build-go && ./bin/jarvis -addr 127.0.0.1:8080"
	@echo "终端 2:  cd web && npm run dev"
	@echo "然后打开 http://127.0.0.1:5173"

## 测试
test: test-go test-e2e

test-go:
	$(GO) test ./... -count=1

test-e2e:
	$(GO) test ./internal/e2e/ -count=1 -v

## 静态检查
vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

## 前端
web: web-install
	cd $(WEB_DIR) && npm run build

web-install:
	@if [ ! -d "$(WEB_DIR)/node_modules" ]; then \
		echo "安装前端依赖…"; cd $(WEB_DIR) && npm install --no-audit --no-fund; \
	fi

## 交叉编译（发布用）
build-all:
	@mkdir -p $(BIN_DIR)
	GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/$(BINARY)-linux-amd64 ./cmd/jarvis
	GOOS=linux   GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/$(BINARY)-linux-arm64 ./cmd/jarvis
	GOOS=darwin  GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/$(BINARY)-darwin-amd64 ./cmd/jarvis
	GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/$(BINARY)-darwin-arm64 ./cmd/jarvis
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/$(BINARY)-windows-amd64.exe ./cmd/jarvis
	@ls -lh $(BIN_DIR)/

## 本地 Docker 镜像
docker:
	docker build -t jarvis:latest .

tidy:
	$(GO) mod tidy

clean:
	rm -rf $(BIN_DIR) $(WEB_DIR)/dist
	find $(EMBED_DIR) -mindepth 1 -delete 2>/dev/null || true
	@echo "✓ 已清理（data/ 目录保留）"
