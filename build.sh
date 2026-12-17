#!/usr/bin/env bash
#
# modelscope-ratelimit 编译脚本
#
# 用法:
#   ./build.sh              # 编译当前平台原生动态库 (Linux->.so / macOS->.dylib)
#   ./build.sh windows      # 交叉编译 Windows/amd64 .dll (需 zig 0.13+)
#   ./build.sh linux-amd64  # 交叉编译 Linux/amd64 .so (需 zig 0.13+)
#   ./build.sh linux-arm64  # 交叉编译 Linux/arm64 .so (需 zig 0.13+)
#   ./build.sh darwin-amd64 # 交叉编译 macOS/amd64 .dylib (需 zig 0.13+)
#   ./build.sh darwin-arm64 # 交叉编译 macOS/arm64 .dylib (需 zig 0.13+)
#   ./build.sh all          # 原生 + Windows 都编译
#   ./build.sh release      # 全部 5 平台编译 + 打包 .zip + 计算 SHA256
#   ./build.sh vet          # 仅 go vet ./...
#   ./build.sh test         # 仅核心状态机单测 (含 -race)
#   ./build.sh bench        # 运行核心层和胶水层基准测试
#
# 可在调用前覆盖的环境变量:
#   GOPROXY / GOCACHE / GOPATH / GOFLAGS / CGO_ENABLED / GOTOOLCHAIN / ZIG
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

# ---- Go 工具链环境 (本机 go 不在默认 PATH 时回退 /tmp/go/bin) ----
if ! command -v go >/dev/null 2>&1; then
  export PATH="/tmp/go/bin:${PATH}"
fi
: "${GOCACHE:=/tmp/gocache}"
: "${GOPATH:=/tmp/gopath}"
: "${GOPROXY:=https://goproxy.cn,direct}"   # 国内 proxy.golang.org 被墙, 用 goproxy.cn
: "${GOFLAGS:=-mod=mod}"
: "${CGO_ENABLED:=1}"
: "${GOTOOLCHAIN:=auto}"                     # go.mod 要求 go 1.26, 首次构建自动下载 toolchain
export PATH GOCACHE GOPATH GOPROXY GOFLAGS CGO_ENABLED GOTOOLCHAIN

PKG="./cmd/plugin"
OUT_DIR="$SCRIPT_DIR/cmd/plugin"
NAME="modelscope-ratelimit"
RELEASE_DIR="$SCRIPT_DIR/release"

log() { printf '>> %s\n' "$*"; }

# mkzip <zip_path> <file_to_add> — 把动态库放在 zip 根目录。
mkzip() {
  command -v zip >/dev/null 2>&1 || {
    printf '错误: 未找到 zip 命令\n' >&2
    return 1
  }
  rm -f "$1"
  zip -j -X -q "$1" "$2"
}

sha256_file() {
  shasum -a 256 "$1" | awk '{print $1}'
}

file_size() {
  stat -f '%z' "$1" 2>/dev/null || stat -c '%s' "$1"
}

update_build_time() {
  local html="$SCRIPT_DIR/cmd/plugin/status_page.html"
  local now=$(TZ=Asia/Shanghai date "+%Y-%m-%d %H:%M:%S")
  if [ -f "$html" ]; then
    local tmp
    tmp="$(mktemp "${html}.XXXXXX")"
    sed "s|构建于.*CST|构建于 ${now} CST|g" "$html" > "$tmp"
    chmod 0644 "$tmp"
    mv "$tmp" "$html"
    log "构建时间已更新: ${now} CST"
  fi
}

build_native() {
  local ext out
  case "$(go env GOOS)" in
    linux)   ext="so"    ;;
    windows) ext="dll"   ;;
    darwin)  ext="dylib" ;;
    *)       ext="so"    ;;
  esac
  out="${BUILD_OUT:-$OUT_DIR/$NAME.$ext}"
  log "编译原生动态库 ($(go env GOOS)/$(go env GOARCH)) -> $out"
  [ "${SKIP_BUILD_TIME_UPDATE:-0}" = "1" ] || update_build_time
  go build -buildmode=c-shared -trimpath -o "$out" "$PKG"
  log "完成: $out"
}

# 解析 zig C 交叉编译器路径: $ZIG -> PATH(command -v zig) -> /opt/zig/zig -> /tmp/zig/zig
resolve_zig() {
  local cand
  for cand in "${ZIG:-}" "$(command -v zig 2>/dev/null)" /opt/zig/zig /tmp/zig/zig; do
    [ -n "$cand" ] && [ -x "$cand" ] && { printf '%s' "$cand"; return 0; }
  done
  return 1
}

build_windows() {
  local zig out="${BUILD_OUT:-$OUT_DIR/$NAME.dll}"
  zig="$(resolve_zig)" || {
    printf '错误: 未找到 zig C 交叉编译器。请安装 zig (0.13+), 或设置 ZIG=/path/to/zig\n' >&2
    printf '       查找顺序: $ZIG -> PATH(zig) -> /opt/zig/zig -> /tmp/zig/zig\n' >&2
    exit 1
  }
  log "交叉编译 Windows/amd64 (zig=$zig) -> $out"
  [ "${SKIP_BUILD_TIME_UPDATE:-0}" = "1" ] || update_build_time
  GOOS=windows GOARCH=amd64 GOAMD64=v1 \
    CC="$zig cc -target x86_64-windows-gnu" \
    go build -buildmode=c-shared -trimpath -o "$out" "$PKG"
  log "完成: $out"
}

# 通用交叉编译: Darwin 优先用 Xcode SDK + Apple clang，其余平台用 zig。
build_cross() {
  local goos="$1" goarch="$2" zig_target="$3" ext="$4"
  local out="${BUILD_OUT:-$OUT_DIR/$NAME.$ext}" cc cgo_cflags="-O2"
  local arch_env=()
  case "$goarch" in
    amd64) arch_env=(GOAMD64=v1) ;;
    arm64) arch_env=(GOARM64=v8.0) ;;
  esac
  if [ "$goos" = "darwin" ] && command -v xcrun >/dev/null 2>&1; then
    local sdk clang arch
    sdk="$(xcrun --sdk macosx --show-sdk-path)"
    clang="$(xcrun --sdk macosx --find clang)"
    case "$goarch" in
      amd64) arch=x86_64 ;;
      arm64) arch=arm64 ;;
    esac
    cc="$clang -arch $arch -isysroot $sdk"
    cgo_cflags="-O2 -mmacosx-version-min=11.0"
    log "交叉编译 $goos/$goarch (Apple clang, sdk=$sdk) -> $out"
  else
    local zig
    zig="$(resolve_zig)" || {
      printf '错误: 未找到 zig C 交叉编译器。请安装 zig (0.13+), 或设置 ZIG=/path/to/zig\n' >&2
      exit 1
    }
    cc="$zig cc -target $zig_target"
    case "$goarch" in
      amd64) cgo_cflags="-O2 -march=x86_64" ;;
      arm64) cgo_cflags="-O2 -mcpu=generic" ;;
    esac
    log "交叉编译 $goos/$goarch (zig=$zig) -> $out"
  fi
  [ "${SKIP_BUILD_TIME_UPDATE:-0}" = "1" ] || update_build_time
  env "${arch_env[@]}" GOOS="$goos" GOARCH="$goarch" \
    CC="$cc" \
    CGO_CFLAGS="$cgo_cflags" \
    go build -buildmode=c-shared -trimpath -o "$out" "$PKG"
  log "完成: $out"
}

build_linux_amd64()  { build_cross linux amd64 x86_64-linux-gnu so; }
build_linux_arm64()  { build_cross linux arm64 aarch64-linux-gnu so; }
build_darwin_amd64() { build_cross darwin amd64 x86_64-macos dylib; }
build_darwin_arm64() { build_cross darwin arm64 aarch64-macos dylib; }

# build_and_package: 编译单个平台并立即打包 (避免 .so 产物互相覆盖)
build_and_package() {
  local goos="$1" goarch="$2" zig_target="$3" ext="$4"
  local lib_name="$NAME.$ext"
  local zip_name="$NAME-$goos-$goarch.zip"
  local out="$OUT_DIR/$lib_name"
  # 编译到固定名, 打包后删除, 避免文件名冲突。
  BUILD_OUT="$out" build_cross "$goos" "$goarch" "$zig_target" "$ext"
  (cd "$OUT_DIR" && mkzip "$RELEASE_DIR/$zip_name" "$lib_name")
  rm -f "$out"
  printf '  %s  sha256: %s  size: %s\n' "$zip_name" "$(sha256_file "$RELEASE_DIR/$zip_name")" "$(file_size "$RELEASE_DIR/$zip_name")"
}


run_vet()  { log "go vet ./..."; go vet ./...; }
run_test() { log "go test -race ./internal/ratelimit/"; go test -race -timeout 120s ./internal/ratelimit/; }
run_bench() { log "go test -bench=. -benchmem ./..."; go test -run '^$' -bench=. -benchmem ./...; }

target="${1:-native}"
case "$target" in
  native|"") build_native ;;
  windows|win) build_windows ;;
  linux-amd64) build_linux_amd64 ;;
  linux-arm64) build_linux_arm64 ;;
  darwin-amd64) build_darwin_amd64 ;;
  darwin-arm64) build_darwin_arm64 ;;
  all) build_native; build_windows ;;
  release)
    rm -rf "$RELEASE_DIR"
    mkdir -p "$RELEASE_DIR"
    update_build_time
    export SKIP_BUILD_TIME_UPDATE=1
    echo ""
    log "========== 编译 + 打包 release =========="
    build_and_package linux  amd64 x86_64-linux-gnu   so
    build_and_package linux  arm64 aarch64-linux-gnu  so
    build_and_package windows amd64 x86_64-windows-gnu dll
    build_and_package darwin amd64 x86_64-macos       dylib
    build_and_package darwin arm64 aarch64-macos      dylib
    (cd "$RELEASE_DIR" && shasum -a 256 *.zip > checksums.txt)
    echo ""
    log "所有 release 产物: $RELEASE_DIR/"
    ls -la "$RELEASE_DIR/"
    ;;
  vet)  run_vet ;;
  test) run_test ;;
  bench) run_bench ;;
  *) printf '用法: %s [native|windows|linux-amd64|linux-arm64|darwin-amd64|darwin-arm64|all|release|vet|test|bench]\n' "$0" >&2; exit 2 ;;
esac
