# ssh-mcp 构建脚本
#
# 常用目标：
#   make build     编译当前平台二进制到 bin/
#   make dist      多架构交叉编译到 dist/
#   make test      跑单元 + 集成测试
#   make race      跑 -race 并发检测
#   make vet       静态检查
#   make check     vet + test 一把梭（CI 用）
#   make clean     清理产物

BINARY      := ssh-mcp
PKG         := ./cmd/ssh-mcp
BIN_DIR     := bin
DIST_DIR    := dist
VERSION     ?= 0.4.0

# 版本注入：写入 internal/version 包，命令行与 MCP serverInfo 共用同一份来源。
# COMMIT / BUILD_TIME 留空时由 git 与构建时间自动填充。
COMMIT      ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILD_TIME  ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)
VER_PKG     := github.com/meanshe/ssh-mcp/internal/version
LDFLAGS     := -s -w \
	-X $(VER_PKG).Version=$(VERSION) \
	-X $(VER_PKG).Commit=$(COMMIT) \
	-X $(VER_PKG).BuildTime=$(BUILD_TIME)

# 交叉编译目标：目标板卡常见架构
PLATFORMS := linux/amd64 linux/arm64 linux/arm linux/armv7

.PHONY: all build dist test race vet check clean fmt tidy

all: check

## build: 编译当前平台二进制
build:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(PKG)
	@echo "==> $(BIN_DIR)/$(BINARY)"

## dist: 多架构静态交叉编译
#
# linux/arm 用 GOARM=5 作为最低指令集基线，linux/armv7 用 GOARM=7，
# 两者产物文件名带后缀区分，避免互相覆盖。
dist:
	@mkdir -p $(DIST_DIR)
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; plat=$${p#*/}; arch=$$plat; goarm=""; \
		case "$$plat" in \
			armv7) arch=arm; goarm=7; suffix=armv7; \
			arm)   arch=arm; goarm=5; suffix=armv5; \
			*)     suffix=$$plat; \
		esac; \
		out=$(DIST_DIR)/$(BINARY)-$$os-$$suffix; \
		echo "==> $$os/$$arch GOARM=$$goarm"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch GOARM=$$goarm \
			go build -trimpath -ldflags "$(LDFLAGS)" -o $$out $(PKG) || exit 1; \
	done
	@echo "==> 产物在 $(DIST_DIR)/"

## test: 跑全部测试
test:
	go test ./... -count=1 -timeout 600s

## race: 并发竞态检测
race:
	go test -race ./... -count=1 -timeout 300s

## vet: 静态检查
vet:
	go vet ./...

## fmt: 格式化
fmt:
	gofmt -l -w ./cmd ./internal ./tests

## tidy: 整理依赖
tidy:
	go mod tidy

## check: CI 门禁
check: vet test

## clean: 清理产物
clean:
	@rm -rf $(BIN_DIR) $(DIST_DIR)
	@echo "==> 清理完成"
