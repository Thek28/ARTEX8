#!/usr/bin/env bash
# ARTEX 0.4.12 一键构建 / 发布脚本（新独立栈：18300 / /opt/laowei4.12）
#
# 用法：
#   ./publish.sh build      仅构建：重建前端 → 内嵌 → 编译 Linux amd64 免授权二进制
#   ./publish.sh deploy     本机构建后上传二进制，重启新栈 laowei412-artex 并做健康检查
#   ./publish.sh update     让服务器拉取 GitHub 最新源码，在服务器上构建免授权版并热更新
#   ./publish.sh rollback   回滚服务器上最近一次发布的二进制
#   SKIP_FRONTEND=1 ./publish.sh deploy   只重编 Go 后端，不重新构建前端（更快）
#
# 环境变量（一般不用改）：
#   ARTEX_SSH_HOST=152.53.81.225
#   ARTEX_SSH_PORT=53221
#   ARTEX_SSH_USER=root
#   ARTEX_SSH_KEY=$HOME/.ssh/netcup_artex
#   ARTEX_REMOTE_DIR=/opt/laowei4.12
#   ARTEX_REMOTE_PORT=18810      # 容器映射到宿主机的本地 HTTP 端口
#
# 注意：此脚本只操作独立的新栈 /opt/laowei4.12 和 18300，不触碰 /opt/laowei（18200）或 artex3（443）。

set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT"

SSH_HOST="${ARTEX_SSH_HOST:-152.53.81.225}"
SSH_PORT="${ARTEX_SSH_PORT:-53221}"
SSH_USER="${ARTEX_SSH_USER:-root}"
SSH_KEY="${ARTEX_SSH_KEY:-$HOME/.ssh/netcup_artex}"
REMOTE_DIR="${ARTEX_REMOTE_DIR:-/opt/laowei4.12}"
REMOTE_PORT="${ARTEX_REMOTE_PORT:-18810}"
STAMP="$(date +%Y%m%d-%H%M%S)"

log() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok()  { printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn(){ printf '\033[33m[!]\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

sync_license_patch() {
  local patch_dir="$ROOT/../ARTEX-0.4.12-免授权/源码改动"
  [ -d "$patch_dir" ] || { warn "未找到免授权改动目录：$patch_dir（假定源码已改好）"; return 0; }
  local f
  for f in server/license.go agent/license_gate.go cmd/artex/main.go; do
    if [ -f "$patch_dir/$f" ] && ! cmp -s "$patch_dir/$f" "$ROOT/$f"; then
      cp "$patch_dir/$f" "$ROOT/$f"
      log "同步免授权改动：$f"
    fi
  done
}

build_frontend() {
  if [ "${SKIP_FRONTEND:-0}" = "1" ] && [ -f server/webui/dist/index.html ]; then
    log "SKIP_FRONTEND=1，复用现有 server/webui/dist"
    return 0
  fi
  command -v npm >/dev/null || die "未找到 npm，请先安装 Node 20+"
  log "构建 Next.js 静态前端…"
  (
    cd web
    [ -d node_modules ] || npm ci --no-audit --no-fund
    NEXT_TELEMETRY_DISABLED=1 NEXT_EXPORT=1 NODE_OPTIONS="${NODE_OPTIONS:---max-old-space-size=4096}" npx next build
  )
  rm -rf server/webui/dist
  cp -r web/out server/webui/dist
  ok "前端已更新到 server/webui/dist"
}

build_backend() {
  command -v go >/dev/null || die "未找到 Go，请先安装 Go 1.26.10+"
  mkdir -p dist
  log "编译 Linux/amd64 免授权单二进制（内嵌新前端）…"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -tags embedui -trimpath \
    -ldflags "-s -w -X main.version=$(tr -d '[:space:]' < VERSION)" \
    -o dist/artex-linux-amd64 ./cmd/artex
  ok "构建完成：$ROOT/dist/artex-linux-amd64 ($(du -h dist/artex-linux-amd64 | cut -f1))"
  sha256sum dist/artex-linux-amd64 2>/dev/null || shasum -a 256 dist/artex-linux-amd64
}

build_all() {
  sync_license_patch
  build_frontend
  build_backend
}

need_ssh() {
  [ -f "$SSH_KEY" ] || die "找不到 SSH 私钥：$SSH_KEY"
  command -v ssh >/dev/null || die "未找到 ssh"
  command -v scp >/dev/null || die "未找到 scp"
}

remote_sh() {
  ssh -i "$SSH_KEY" -p "$SSH_PORT" \
    -o BatchMode=yes -o ConnectTimeout=15 -o StrictHostKeyChecking=accept-new \
    "$SSH_USER@$SSH_HOST" "$@"
}

deploy_binary() {
  need_ssh
  [ -f dist/artex-linux-amd64 ] || die "缺少 dist/artex-linux-amd64，请先执行 ./publish.sh build"
  local remote_tmp="$REMOTE_DIR/.artex.new.$STAMP"
  log "上传二进制到 $SSH_USER@$SSH_HOST:$remote_tmp …"
  scp -i "$SSH_KEY" -P "$SSH_PORT" -o BatchMode=yes -o ConnectTimeout=15 \
    dist/artex-linux-amd64 "$SSH_USER@$SSH_HOST:$remote_tmp" >/dev/null
  remote_sh "bash -s" -- "$REMOTE_DIR" "$remote_tmp" "$STAMP" "$REMOTE_PORT" <<'REMOTE'
set -euo pipefail
REMOTE_DIR="$1"; NEW_BIN="$2"; STAMP="$3"; LOCAL_PORT="$4"
cd "$REMOTE_DIR"
log(){ printf '\033[36m[remote]\033[0m %s\n' "$*"; }
ok(){ printf '\033[32m[remote+]\033[0m %s\n' "$*"; }
warn(){ printf '\033[33m[remote!]\033[0m %s\n' "$*" >&2; }
die(){ printf '\033[31m[remote x]\033[0m %s\n' "$*" >&2; exit 1; }
[ -f docker-compose.yml ] || die "缺少 $REMOTE_DIR/docker-compose.yml"
[ -f "$NEW_BIN" ] || die "上传文件不存在：$NEW_BIN"
grep -q './artex:/app/artex:ro' docker-compose.yml || die "compose 未配置 ./artex:/app/artex:ro，拒绝发布"
mkdir -p backups
if [ -f artex ]; then cp -p artex "backups/artex.bak-$STAMP"; fi
chmod 755 "$NEW_BIN"
mv -f "$NEW_BIN" artex
chmod 755 artex
log "重建 laowei412-artex 容器…"
if ! docker compose up -d --force-recreate --no-deps artex; then
  if [ -f "backups/artex.bak-$STAMP" ]; then cp -p "backups/artex.bak-$STAMP" artex; chmod 755 artex; docker compose up -d --force-recreate --no-deps artex || true; fi
  die "容器重建失败，已回滚"
fi
healthy=0
for i in $(seq 1 40); do
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$LOCAL_PORT/api/health" 2>/dev/null || true)"
  if [ "$code" = "200" ]; then healthy=1; break; fi
  sleep 1
done
if [ "$healthy" != "1" ]; then
  warn "健康检查失败（最后状态码：${code:-无}）"
  docker compose logs --tail=30 artex >&2 || true
  if [ -f "backups/artex.bak-$STAMP" ]; then cp -p "backups/artex.bak-$STAMP" artex; chmod 755 artex; docker compose up -d --force-recreate --no-deps artex >/dev/null 2>&1 || true; fi
  die "发布失败，已恢复旧二进制"
fi
ok "发布成功：http://127.0.0.1:$LOCAL_PORT/api/health 200"
ok "公网入口：https://artex.oaiopen.cn:18300"
docker compose ps artex
REMOTE
  ok "部署完成"
}

update_from_git() {
  need_ssh
  log "让服务器拉取 GitHub 最新代码并构建免授权版（/opt/laowei4.12/update.sh）…"
  remote_sh "bash /opt/laowei4.12/update.sh"
}

rollback_remote() {
  need_ssh
  remote_sh "bash -s" -- "$REMOTE_DIR" "$REMOTE_PORT" <<'REMOTE'
set -euo pipefail
REMOTE_DIR="$1"; LOCAL_PORT="$2"; cd "$REMOTE_DIR"
prev="$(ls -1t backups/artex.bak-* 2>/dev/null | head -1 || true)"
[ -n "$prev" ] || { echo "没有找到回滚副本"; exit 1; }
cp -p "$prev" artex
chmod 755 artex
docker compose up -d --force-recreate --no-deps artex
for i in $(seq 1 40); do
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$LOCAL_PORT/api/health" 2>/dev/null || true)"
  if [ "$code" = "200" ]; then echo "已回滚：$prev"; docker compose ps artex; exit 0; fi
  sleep 1
done
docker compose logs --tail=30 artex >&2 || true
exit 1
REMOTE
}

case "${1:-build}" in
  build)    build_all ;;
  deploy)   build_all; deploy_binary ;;
  update)   update_from_git ;;
  rollback) rollback_remote ;;
  *) die "用法：$0 {build|deploy|update|rollback}" ;;
esac
