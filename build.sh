#!/usr/bin/env bash
# ssh-mcp 统一构建入口。产物一律输出到根目录 dist/。
#
#   ./build.sh          等价于 all
#   ./build.sh all      检查 + 单测 + 当前平台二进制 + 全平台分发包
#   ./build.sh dev      只构建当前平台二进制（快速迭代）
#   ./build.sh deploy   全平台交叉编译 + 分发包 + SHA256 + 自动安装当前平台包
#   ./build.sh clean    删除 dist/
#
# 自动安装（在 deploy 末尾执行）：
#   INSTALL_ROOT  安装根，默认 Windows=/d/workbench/apps/ssh-mcp，Linux=/opt/ssh-mcp
#   INSTALL=0     跳过自动安装
#
# 分发包命名：<产品>-<版本><阶段>-<OS>-<架构>[-<语言标签>].<扩展名>
#   阶段：STAGE=alpha|beta|rc|final（默认 final，正式版无标记），STAGE_NUM=1..n 可选
#   语言：默认不带标记即为中文；非中文设 LOCALE=en_US 等 CLDR 下划线形式；LOCALE=none 亦省略
# 例：ssh-mcp-1.0.0-linux-amd64.tar.gz（默认中文）
# 解析：- 切顶层字段，_ 只在语言字段内切 language/script/REGION
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
DIST="$ROOT/dist"
PKG="$DIST/packages"
CODE="$ROOT/code"
VERSION="$(sed -n 's/^var Version = "\([^"]*\)"/\1/p' "$CODE/internal/version/version.go" | head -1)"
LDFLAGS="-s -w -X github.com/meanshe/ssh-mcp/internal/version.Version=$VERSION"
PLATFORMS="${PLATFORMS:-linux/amd64 linux/arm64 linux/arm linux/armv7 windows/amd64}"

STAGE="$(printf '%s' "${STAGE:-final}" | tr '[:upper:]' '[:lower:]')"
STAGE_NUM="${STAGE_NUM:-}"
TAG=""
case "$STAGE" in
  alpha|beta|rc) TAG="-${STAGE}${STAGE_NUM}" ;;
  final|release|"") ;;
  *) echo "未知 STAGE: $STAGE（可选 alpha|beta|rc|final）" >&2; exit 1 ;;
esac

# 语言标签：Unicode CLDR locale identifier，下划线分隔，不含 '-'。
# 语法：language(_script)?(_REGION)?，例 zh_CN / zh_Hans_CN / en_US / en。
# 默认省略（LOCALE 未设置或 none）表示默认中文，归档名不带语言字段。
LOCALE="${LOCALE:-}"
if [ -z "$LOCALE" ] || [ "$LOCALE" = none ]; then
  LOCALE=""
elif [[ ! "$LOCALE" =~ ^[a-z]{2,3}(_[A-Z][a-z]{3})?(_[A-Z]{2}|_[0-9]{3})?$ ]]; then
  echo "非法 LOCALE: $LOCALE（需 CLDR 下划线形式，如 zh_CN、zh_Hans_CN、en_US）" >&2
  exit 1
fi
LOCALE_TAG=""; [ -n "$LOCALE" ] && LOCALE_TAG="-${LOCALE}"

# 自动安装目标：按平台给出默认值，可用 INSTALL_ROOT 覆盖；INSTALL=0 关闭。
INSTALL="${INSTALL:-1}"
case "$(go env GOOS)" in
  windows) DEFAULT_INSTALL_ROOT="/d/workbench/apps/ssh-mcp" ;;
  *)       DEFAULT_INSTALL_ROOT="/opt/ssh-mcp" ;;
esac
INSTALL_ROOT="${INSTALL_ROOT:-$DEFAULT_INSTALL_ROOT}"

cd "$CODE"

TMP_STAGE=""
cleanup_stage() {
  [ -n "$TMP_STAGE" ] && [ -d "$TMP_STAGE" ] || return 0
  python3 -c "import shutil,sys; shutil.rmtree(sys.argv[1], ignore_errors=True)" "$TMP_STAGE" 2>/dev/null || true
}
trap cleanup_stage EXIT

cmd_dev() {
  mkdir -p "$DIST"
  local os arch out
  os="$(go env GOOS)"; arch="$(go env GOARCH)"
  out="$DIST/ssh-mcp"; [ "$os" = windows ] && out="$out.exe"
  echo "==> dev ${os}/${arch}"
  CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/ssh-mcp
  echo "    -> $out"
}

# make_layout <阶段目录> <os> <二进制路径>：建立 Unix 风格目录骨架与文件。
make_layout() {
  local stage="$1" os="$2" bin="$3"
  mkdir -p "$stage/bin" "$stage/etc/ssh_mcp" "$stage/man" \
           "$stage/lib" "$stage/includes" "$stage/var/logs"
  if [ "$os" = windows ]; then
    cp "$bin" "$stage/bin/ssh-mcp.exe"
  else
    cp "$bin" "$stage/bin/ssh-mcp"; chmod +x "$stage/bin/ssh-mcp"
  fi
  cp .mcp.json.example .mcp.json.http.example "$stage/etc/ssh_mcp/"
  cp README.md "$stage/"
  cp "$ROOT/LICENSE" "$stage/"
  : > "$stage/lib/.gitkeep"
  : > "$stage/includes/.gitkeep"
  : > "$stage/var/logs/.gitkeep"
  cat > "$stage/man/ssh-mcp.1" <<MAN
.TH SSH-MCP 1 "2026-12-16" "ssh-mcp $VERSION" "User Commands"
.SH NAME
ssh-mcp \- SSH session manager for Model Context Protocol
.SH SYNOPSIS
.B ssh-mcp
[\fIstdio\fR|\fIhttp\fR] [\fIversion\fR]
.SH DESCRIPTION
Serves MCP tools over stdio or HTTP. Connections and tool contracts are
defined in etc/ssh_mcp/ and runtime logs are written to var/logs/.
.SH FILES
bin/ssh-mcp, etc/ssh_mcp/, man/ssh-mcp.1, lib/, includes/, var/logs/
.SH VERSION
$VERSION$TAG
MAN
}

write_sha256() {
  local archive="$1"
  (cd "$PKG" && sha256sum "$(basename "$archive")" > "$(basename "$archive").sha256")
}

cmd_deploy() {
  mkdir -p "$PKG"
  python3 - "$PKG" "$DIST" <<'PY' 2>/dev/null || true
import os, shutil, sys
pkg, dist = sys.argv[1:]
for n in os.listdir(pkg):
    f = os.path.join(pkg, n)
    shutil.rmtree(f, ignore_errors=True) if os.path.isdir(f) else os.remove(f)
# 清理旧版交叉编译裸二进制；deploy 不再把它们留在 dist 根目录。
for n in os.listdir(dist):
    if n.startswith("ssh-mcp-") and n != "ssh-mcp.exe":
        f = os.path.join(dist, n)
        if os.path.isfile(f):
            os.remove(f)
PY

  local p os plat arch goarm suffix goos stage bin out
  for p in $PLATFORMS; do

    os="${p%/*}"; plat="${p##*/}"
    arch="$plat"; goarm=""; suffix="$plat"
    case "$p" in
      */armv7) arch=arm; goarm=7 ;;
      */arm)   arch=arm; goarm=5; suffix=armv5 ;;
    esac
    goos="$os"
    echo "==> ${goos}/${arch} GOARM=${goarm:-n/a}"

    TMP_STAGE="$(mktemp -d)"
    stage="$TMP_STAGE"
    bin="$stage/build-bin"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$arch" GOARM="$goarm" \
      go build -trimpath -ldflags "$LDFLAGS" -o "$bin" ./cmd/ssh-mcp
    make_layout "$stage/layout" "$goos" "$bin"

    if [ "$goos" = windows ]; then
      out="$PKG/ssh-mcp-${VERSION}${TAG}-${goos}-${suffix}${LOCALE_TAG}.zip"
      if command -v bsdtar >/dev/null 2>&1; then
        (cd "$stage/layout" && bsdtar -a -cf "$(realpath -m "$out")" .)
      else
        python3 - "$stage/layout" "$out" <<'PY'
import os, sys, zipfile
src, out = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
    for root, _, files in os.walk(src):
        for f in files:
            p = os.path.join(root, f)
            z.write(p, os.path.relpath(p, src))
PY
      fi
    else
      out="$PKG/ssh-mcp-${VERSION}${TAG}-${goos}-${suffix}${LOCALE_TAG}.tar.gz"
      (cd "$stage/layout" && tar -czf "$(realpath -m "$out")" .)
    fi
    write_sha256 "$out"
    python3 - "$stage" <<'PY' 2>/dev/null || true
import shutil, sys
shutil.rmtree(sys.argv[1], ignore_errors=True)
PY
    echo "    -> $out"
    echo "    -> $out.sha256"
  done

  cmd_install
}

# 自动安装：按当前平台选归档，cd 到安装根后解压；只覆盖受管目录，保留 var/ 下用户数据。
cmd_install() {
  if [ "$INSTALL" = 0 ]; then
    echo "==> install 跳过（INSTALL=0）"
    return 0
  fi

  local goos arch suffix ext arc
  goos="$(go env GOOS)"; arch="$(go env GOARCH)"
  case "$goos/$arch" in
    windows/amd64) suffix=amd64; ext=zip ;;
    linux/amd64)   suffix=amd64; ext=tar.gz ;;
    linux/arm64)   suffix=arm64; ext=tar.gz ;;
    linux/arm)
      if [ "$(go env GOARM)" = 5 ]; then suffix=armv5; else suffix=armv7; fi
      ext=tar.gz ;;
    *) echo "==> install 跳过（无匹配平台 ${goos}/${arch}）"; return 0 ;;
  esac

  arc="$(ls -1t "$PKG"/ssh-mcp-*-"${goos}"-"${suffix}"${LOCALE_TAG}."${ext}" 2>/dev/null | head -1)"
  if [ -z "$arc" ]; then
    echo "==> install 跳过（未找到 ${goos}/${suffix} 归档）"
    return 0
  fi

  echo "==> install ${goos}/${suffix} -> $INSTALL_ROOT"
  mkdir -p "$INSTALL_ROOT"
  # 安装前检查目标二进制是否被占用（Windows 上 MCP 服务进程持有 exe 时，
  # 清理/解压会 PermissionError 并卡住整个 deploy）。占用则跳过安装，
  # 打包产物已经生成，服务可稍后手动替换。
  if ! python3 - "$INSTALL_ROOT" <<'PY'
import os, sys
root = sys.argv[1]
exe = os.path.join(root, "bin", "ssh-mcp.exe" if os.name == "nt" else "ssh-mcp")
if os.path.exists(exe):
    try:
        with open(exe, "r+b"):
            pass
    except OSError:
        sys.exit(1)
sys.exit(0)
PY
  then
    echo "    -> 目标二进制被占用（MCP 服务运行中），跳过安装；归档已生成"
    return 0
  fi
  # 只清理受管目录，var/ 下的用户数据（如 var/lib/ssh-mcp/skills）保持不变。
  python3 - "$INSTALL_ROOT" <<'PY'
import os, shutil, sys
root = sys.argv[1]
for d in ("bin", "etc", "man", "lib", "includes"):
    shutil.rmtree(os.path.join(root, d), ignore_errors=True)
PY
  # 自动 cd 到安装根再解包，归档内相对路径直接落到正确位置。
  if [ "$ext" = zip ]; then
    ( cd "$INSTALL_ROOT" && python3 -c "import sys,zipfile; zipfile.ZipFile(sys.argv[1]).extractall('.')" "$arc" )
  else
    ( cd "$INSTALL_ROOT" && tar -xzf "$arc" )
  fi
  echo "    -> $INSTALL_ROOT/bin/ssh-mcp$([ "$goos" = windows ] && echo .exe)"
}

cmd_clean() {
  python3 - "$DIST" <<'PY' 2>/dev/null || true
import shutil, sys
shutil.rmtree(sys.argv[1], ignore_errors=True)
PY
  echo "==> 已清理 $DIST"
}

case "${1:-all}" in
  all)
    go vet ./...
    go test ./... -count=1
    cmd_dev
    cmd_deploy
    ;;
  dev)    cmd_dev ;;
  deploy) cmd_deploy ;;
  clean)  cmd_clean ;;
  *) echo "用法: $0 {all|dev|deploy|clean}" >&2; exit 1 ;;
esac
