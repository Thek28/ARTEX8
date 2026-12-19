#!/usr/bin/env bash
# ARTEX 0.4.12 一键构建 / 发布脚本
#
# 用法：
#   ./publish.sh build      仅构建：重建前端（可选）→ 内嵌 → 编译 Linux amd64 免授权二进制
#   ./publish.sh deploy     构建后上传并发布到服务器的老魏（laowei）Docker Compose 项目
#   ./publish.sh rollback   回滚服务器上最近一次发布的二进制
#   SKIP_FRONTEND=1 ./publish.sh deploy   只重编 Go 后端，不重新构建前端（更快）
#
# 环境变量（一般不用改）：
#   ARTEX_SSH_HOST=152.53.81.225
#   ARTEX_SSH_PORT=53221
#   ARTEX_SSH_USER=root
#   ARTEX_SSH_KEY=$HOME/.ssh/netcup_artex
#   ARTEX_REMOTE_DIR=/opt/laowei
#   ARTEX_REMOTE_PORT=18800      # 容器映射到宿主机的本地 HTTP 端口
#
# 说明：
# - 免授权改动从相邻的 ../ARTEX-0.4.12-免授权/源码改动/ 自动同步（如存在）。
# - 发布方式：通过 bind mount 把新的 Linux 二进制挂进现有 laowei-artex-1 容器，
#   不改动数据库数据、不重建镜像；首次发布会自动备份 compose 与数据库。
# - 首次发布时会自动从旧容器里提取 0.4.8 原二进制作为兜底回滚副本。

set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT"

SSH_HOST="${ARTEX_SSH_HOST:-152.53.81.225}"
SSH_PORT="${ARTEX_SSH_PORT:-53221}"
SSH_USER="${ARTEX_SSH_USER:-root}"
SSH_KEY="${ARTEX_SSH_KEY:-$HOME/.ssh/netcup_artex}"
REMOTE_DIR="${ARTEX_REMOTE_DIR:-/opt/laowei}"
REMOTE_PORT="${ARTEX_REMOTE_PORT:-18800}"
SERVICE="artex"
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
    -ldflags "-s -w -X main.version=0.4.12" \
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
REMOTE_DIR="$1"
NEW_BIN="$2"
STAMP="$3"
LOCAL_PORT="$4"
cd "$REMOTE_DIR"

log(){ printf '\033[36m[remote]\033[0m %s\n' "$*"; }
ok(){ printf '\033[32m[remote+]\033[0m %s\n' "$*"; }
warn(){ printf '\033[33m[remote!]\033[0m %s\n' "$*" >&2; }
die(){ printf '\033[31m[remote x]\033[0m %s\n' "$*" >&2; exit 1; }

[ -f docker-compose.yml ] || die "缺少 $REMOTE_DIR/docker-compose.yml"
command -v docker >/dev/null || die "服务器没有 docker"
[ -f "$NEW_BIN" ] || die "上传文件不存在：$NEW_BIN"

CONTAINER_ID="$(docker compose ps -q artex | head -1)"
[ -n "$CONTAINER_ID" ] || die "找不到运行中的 artex 服务容器"
CONTAINER_NAME="$(docker inspect -f '{{.Name}}' "$CONTAINER_ID" | sed 's#^/##')"
log "目标容器：$CONTAINER_NAME（$CONTAINER_ID）"

mkdir -p artex-0.4.12
# 首次发布：保存原始 0.4.8 二进制，供失败/回滚使用
if [ ! -f artex-0.4.12/artex.bak-original ]; then
  docker cp "$CONTAINER_ID:/app/artex" artex-0.4.12/artex.bak-original
  chmod 755 artex-0.4.12/artex.bak-original
  ok "已备份原始二进制：$REMOTE_DIR/artex-0.4.12/artex.bak-original"
fi

# 首次发布：在原 compose 的 artex.volumes 下加入二进制 bind mount
if ! grep -q 'artex-0.4.12/artex:/app/artex' docker-compose.yml; then
  cp -p docker-compose.yml "docker-compose.yml.bak-$STAMP"
  python3 - <<'PY'
import sys
p='docker-compose.yml'
lines=open(p,encoding='utf-8').read().splitlines()
try:
    start=next(i for i,l in enumerate(lines) if l.rstrip()=='  artex:')
    v=next(i for i in range(start+1,len(lines)) if lines[i].rstrip()=='    volumes:')
except StopIteration:
    raise SystemExit('compose 中找不到 artex 服务的 volumes')
# 确认 volumes 的下一行是列表缩进（6 空格）
end=v+1
while end < len(lines) and (lines[end].startswith('      ') or not lines[end].strip()):
    end+=1
lines.insert(end,'      - ./artex-0.4.12/artex:/app/artex:ro')
open(p,'w',encoding='utf-8').write('\n'.join(lines)+'\n')
PY
  docker compose config -q || { cp -p "docker-compose.yml.bak-$STAMP" docker-compose.yml; rm -f "$NEW_BIN"; die "compose 校验失败，已还原"; }
  ok "已为 compose 添加新二进制挂载（备份：docker-compose.yml.bak-$STAMP）"
fi

# 首次发布：备份数据库（后续更新不再重复 dump）
if [ ! -f .artex-0.4.12-initialized ]; then
  PG_CID="$(docker compose ps -q postgres | head -1)"
  if [ -n "$PG_CID" ]; then
    log "首次发布，备份 PostgreSQL 到 $REMOTE_DIR/backup-before-0.4.12-$STAMP.dump …"
    docker exec "$PG_CID" pg_dump -U artex -d artex -Fc > "backup-before-0.4.12-$STAMP.dump"
    ok "数据库备份完成"
  fi
fi

# 保留上一个自定义版本（如果之前发布过）
if [ -f artex-0.4.12/artex ]; then
  cp -p artex-0.4.12/artex "artex-0.4.12/artex.bak-$STAMP"
fi
chmod 755 "$NEW_BIN"
mv -f "$NEW_BIN" artex-0.4.12/artex

rollback_bin() {
  warn "新版本健康检查失败，自动回滚……"
  if [ -f "artex-0.4.12/artex.bak-$STAMP" ]; then
    cp -p "artex-0.4.12/artex.bak-$STAMP" artex-0.4.12/artex
  else
    cp -p artex-0.4.12/artex.bak-original artex-0.4.12/artex
  fi
  chmod 755 artex-0.4.12/artex
  docker compose up -d --force-recreate --no-deps artex >/dev/null 2>&1 || true
  docker compose logs --tail=20 artex >&2 || true
}

log "重建 artex 容器（不重建镜像、不动 postgres）…"
if ! docker compose up -d --force-recreate --no-deps artex; then
  rollback_bin
  die "容器重建失败，已回滚旧二进制"
fi

log "等待服务健康检查 http://127.0.0.1:$LOCAL_PORT/api/health …"
healthy=0
for i in $(seq 1 40); do
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$LOCAL_PORT/api/health" 2>/dev/null || true)"
  if [ "$code" = "200" ]; then healthy=1; break; fi
  sleep 1
done
if [ "$healthy" != "1" ]; then
  warn "40 秒内健康检查未通过（最后状态码：${code:-无}）"
  docker compose logs --tail=40 artex >&2 || true
  rollback_bin
  die "发布失败，已恢复旧二进制"
fi

touch .artex-0.4.12-initialized
ok "发布成功：http://127.0.0.1:$LOCAL_PORT/api/health 返回 200"
ok "外网访问：https://artex.oaiopen.cn:18200"
docker compose ps artex
REMOTE
  ok "部署完成"
}

rollback_remote() {
  need_ssh
  remote_sh "bash -s" -- "$REMOTE_DIR" <<'REMOTE'
set -euo pipefail
REMOTE_DIR="$1"; cd "$REMOTE_DIR"
[ -f docker-compose.yml ] || { echo "缺少 compose"; exit 1; }
[ -d artex-0.4.12 ] || { echo "没有可回滚的发布目录"; exit 1; }
prev="$(ls -1t artex-0.4.12/artex.bak-* 2>/dev/null | head -1 || true)"
[ -n "$prev" ] || { echo "没有找到回滚副本"; exit 1; }
cp -p "$prev" artex-0.4.12/artex
chmod 755 artex-0.4.12/artex
docker compose up -d --force-recreate --no-deps artex
echo "已回滚二进制：$prev"
REMOTE
}

case "${1:-build}" in
  build)    build_all ;;
  deploy)   build_all; deploy_binary ;;
  rollback) rollback_remote ;;
  *) die "用法：$0 {build|deploy|rollback}" ;;
esac
