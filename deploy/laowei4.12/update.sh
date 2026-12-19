#!/usr/bin/env bash
# 服务器端一键更新：拉取 GitHub 最新源码 → 构建前端 → Docker 内 Go 构建 → 原子替换二进制 → 重启独立容器 → 健康检查/失败回滚
# 只操作 /opt/laowei4.12 的 laowei412-artex，不影响 /opt/laowei 或 artex3。
set -euo pipefail

ROOT="${ARTEX_DEPLOY_ROOT:-/opt/laowei4.12}"
SRC="$ROOT/src"
REPO="${ARTEX_REPO:-https://github.com/Thek28/ARTEX8.git}"
BRANCH="${ARTEX_BRANCH:-source-0.4.12}"
HEALTH_URL="${ARTEX_HEALTH_URL:-http://127.0.0.1:18810/api/health}"
GO_IMAGE="${ARTEX_GO_IMAGE:-golang:1.26-alpine}"

cd "$ROOT"
log(){ printf '\033[36m[update]\033[0m %s\n' "$*"; }
ok(){ printf '\033[32m[update+]\033[0m %s\n' "$*"; }
die(){ printf '\033[31m[update x]\033[0m %s\n' "$*" >&2; exit 1; }

log "1/5 拉取最新源码：$REPO [$BRANCH]"
if [ ! -d "$SRC/.git" ]; then
  rm -rf "$SRC"
  git clone --depth 1 -b "$BRANCH" "$REPO" "$SRC"
else
  git -c safe.directory="$SRC" -C "$SRC" fetch --depth 1 origin "$BRANCH"
  git -c safe.directory="$SRC" -C "$SRC" reset --hard FETCH_HEAD
fi

# 重新覆盖免授权改动（防止上游/分支更新把授权校验带回来）
if [ -d "$ROOT/patches" ]; then
  for f in server/license.go agent/license_gate.go cmd/artex/main.go; do
    if [ -f "$ROOT/patches/$f" ]; then cp -f "$ROOT/patches/$f" "$SRC/$f"; fi
  done
  ok "免授权改动已应用"
else
  die "缺少 $ROOT/patches（免授权改动副本）"
fi

log "2/5 构建前端静态资源"
cd "$SRC/web"
if [ ! -d node_modules ]; then npm ci --no-audit --no-fund >/dev/null 2>&1 || npm ci --no-audit --no-fund; fi
NEXT_TELEMETRY_DISABLED=1 NEXT_EXPORT=1 NODE_OPTIONS="${NODE_OPTIONS:---max-old-space-size=4096}" npm run build:static
cd "$SRC"
rm -rf server/webui/dist
cp -r web/out server/webui/dist
ok "前端构建完成"

log "3/5 Docker 内编译 Linux/amd64 免授权单二进制（$GO_IMAGE）"
mkdir -p "$ROOT/.cache/go-build" "$ROOT/.cache/gomod"
VER="$(tr -d '[:space:]' < "$SRC/VERSION")"
docker run --rm \
  -v "$ROOT:/deploy" -w /deploy/src \
  -v "$ROOT/.cache/go-build:/root/.cache/go-build" \
  -v "$ROOT/.cache/gomod:/go/pkg/mod" \
  -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 \
  "$GO_IMAGE" go build -tags embedui -trimpath \
  -ldflags "-s -w -X main.version=$VER" \
  -o /deploy/artex.new ./cmd/artex
chmod 755 "$ROOT/artex.new"
ok "编译完成：$(du -h "$ROOT/artex.new" | cut -f1)"

log "4/5 原子替换二进制并重启 laowei412-artex"
STAMP="$(date +%Y%m%d-%H%M%S)"
mkdir -p "$ROOT/backups"
if [ -f "$ROOT/artex" ]; then cp -p "$ROOT/artex" "$ROOT/backups/artex.bak-$STAMP"; fi
mv -f "$ROOT/artex.new" "$ROOT/artex"
cd "$ROOT"
if ! docker compose up -d --force-recreate --no-deps artex; then
  if [ -f "$ROOT/backups/artex.bak-$STAMP" ]; then
    cp -p "$ROOT/backups/artex.bak-$STAMP" "$ROOT/artex"; chmod 755 "$ROOT/artex"
    docker compose up -d --force-recreate --no-deps artex >/dev/null 2>&1 || true
  fi
  die "容器启动失败，已尝试回滚"
fi

log "5/5 健康检查"
healthy=0
for i in $(seq 1 45); do
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "$HEALTH_URL" 2>/dev/null || true)"
  if [ "$code" = "200" ]; then healthy=1; break; fi
  sleep 1
done
if [ "$healthy" != "1" ]; then
  printf '\033[33m[update!]\033[0m 健康检查失败，最后状态 %s\n' "${code:-无}" >&2
  docker compose logs --tail=40 artex >&2 || true
  if [ -f "$ROOT/backups/artex.bak-$STAMP" ]; then
    cp -p "$ROOT/backups/artex.bak-$STAMP" "$ROOT/artex"; chmod 755 "$ROOT/artex"
    docker compose up -d --force-recreate --no-deps artex >/dev/null 2>&1 || true
    printf '\033[33m[update!]\033[0m 已回滚上一版本二进制\n' >&2
  fi
  exit 1
fi
ok "更新成功：$HEALTH_URL 返回 200"
ok "公网入口：https://artex.oaiopen.cn:18300"
docker compose ps artex
