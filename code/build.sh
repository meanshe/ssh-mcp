#!/usr/bin/env bash
# ssh-mcp 多架构交叉编译脚本
#
# 产物：CGO_ENABLED=0 的静态二进制，可直接 scp 到目标板卡运行，
#       目标机不需要装 Go / Python / Node 任何运行时。
#
# 用法：
#   ./build.sh                # 编译全部架构到 dist/
#   ./build.sh linux/arm64    # 只编译指定架构
set -euo pipefail

cd "$(dirname "$0")"

BINARY=ssh-mcp
DIST_DIR=dist
VERSION="${VERSION:-0.4.0}"

# 版本注入：写入 internal/version 包，命令行与 MCP serverInfo 共用同一份来源。
VER_PKG="github.com/meanshe/ssh-mcp/internal/version"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo dev)}"
BUILD_TIME="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)}"
LDFLAGS="-s -w -X ${VER_PKG}.Version=${VERSION} -X ${VER_PKG}.Commit=${COMMIT} -X ${VER_PKG}.BuildTime=${BUILD_TIME}"

ALL_PLATFORMS="linux/amd64 linux/arm64 linux/arm linux/armv7"

TARGETS=("$@")
if [ ${#TARGETS[@]} -eq 0 ]; then
  read -r -a TARGETS <<< "$ALL_PLATFORMS"
fi

if ! command -v go >/dev/null 2>&1; then
  echo "错误：找不到 go 命令" >&2
  exit 1
fi

mkdir -p "$DIST_DIR"

for p in "${TARGETS[@]}"; do
  os="${p%/*}"
  plat="${p##*/}"
  arch="$plat"
  goarm=""
  # 产物文件名后缀：armv5 / armv7 明确标出指令集版本，避免两个产物同名或混淆。
  suffix="$plat"
  case "$p" in
    */armv7)
      arch="arm"
      goarm="7"   # Cortex-A7 及以上，启用 ARMv7 指令集
      ;;
    */arm)
      arch="arm"
      goarm="5"   # 基线 ARMv5，覆盖 Cortex-A7 / A8 / A9 等更老的板卡
      suffix="armv5"
      ;;
  esac
  out="${DIST_DIR}/${BINARY}-${os}-${suffix}"
  echo "==> 编译 ${os}/${arch} GOARM=${goarm}"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" GOARM="$goarm" \
    go build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/ssh-mcp
  echo "    -> ${out} ($(du -h "$out" | cut -f1))"
done

echo
echo "==> 全部完成，产物在 ${DIST_DIR}/"
ls -lh "$DIST_DIR"
