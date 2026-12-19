#!/usr/bin/env bash
# ARTEX 服务器一键部署（Linux x86_64，Ubuntu/Debian）
#
# 用法：
#   bash scripts/deploy-server.sh <ARTEX_HOST> <SSH_USER> <SSH_PASS> [VERSION]
#
# 做的事（幂等，可重复跑）：
#   1. apt 依赖 + PostgreSQL + 建库 artex
#   2. 上传 linux-amd64 二进制（scripts/../artex-rel/linux-x64）到 /opt/artex/artex
#   3. 上传知识库资产：knowledge.db / skills / pocs / kb-tgsec
#   4. config.json + systemd 服务（开机自启）
#   5. 工具链：nuclei/httpx/subfinder/naabu/dnsx/katana/chisel/suo5/fscan/gogo/
#      ffuf/gospider/frpc/frps/ligolo-* + impacket 套件（pip）
#   6. mihomo（代理池内核）
#   7. nuclei-templates
#   8. Node 22 + @playwright/mcp + chromium（browser MCP）
#   9. 启动，输出门控入口 / 设备 ID
#
# 部署完还需人工做三件事（脚本不碰密钥）：
#   - 打开门控入口设管理员密码
#   - 签名授权码并激活（设备 ID 脚本会打印）
#   - 配 LLM key / 代理池 / 通知
set -euo pipefail

HOST="${1:?用法: deploy-server.sh <host> <user> <pass> [version]}"
SSH_USER="${2:-root}"
SSH_PASS="${3:?需要 SSH 密码}"
VERSION="${4:-0.4.12}"

BIN="${BIN:-$(cd "$(dirname "$0")/.." && pwd)/artex-rel/linux-x64}"
KB_DIR="${KB_DIR:-$(cd "$(dirname "$0")/.." && pwd)/redteam}"
SKILLS_TGZ="${SKILLS_TGZ:-/tmp/artex-skills.tgz}"
POCS_TGZ="${POCS_TGZ:-/tmp/artex-pocs.tgz}"
KBTG_TGZ="${KBTG_TGZ:-/tmp/artex-kbtg.tgz}"

say() { printf '\n\033[1;36m== %s ==\033[0m\n' "$*"; }
run() { sshpass -p "$SSH_PASS" ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "$SSH_USER@$HOST" "$@"; }
put() { sshpass -p "$SSH_PASS" scp -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "$1" "$SSH_USER@$HOST:$2"; }

command -v sshpass >/dev/null || { echo "本机缺 sshpass：apt install sshpass / brew install hudochenkov/sshpass/sshpass"; exit 1; }
[ -f "$BIN" ] || { echo "缺二进制：$BIN（先 go build -tags embedui -o artex-rel/linux-x64 ./cmd/artex）"; exit 1; }

say "1/9 系统依赖与数据库"
run "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq \
  postgresql postgresql-client curl ca-certificates unzip git python3-pip xz-utils >/tmp/apt.log 2>&1; \
  sudo -u postgres psql -tAc \"select 1 from pg_roles where rolname='artex'\" | grep -q 1 || \
  sudo -u postgres psql -c \"CREATE USER artex WITH PASSWORD 'Artex#2026'\"; \
  sudo -u postgres psql -tAc \"select 1 from pg_database where datname='artex'\" | grep -q 1 || \
  sudo -u postgres createdb -O artex artex; mkdir -p /opt/artex/data /opt/artex/redteam; echo db-ok"

say "2/9 二进制"
put "$BIN" /opt/artex/artex.new
run "chmod +x /opt/artex/artex.new && mv /opt/artex/artex.new /opt/artex/artex && echo bin-ok"

say "3/9 知识库资产"
[ -f "$KB_DIR/knowledge.db" ] && put "$KB_DIR/knowledge.db" /opt/artex/redteam/knowledge.db
for f in config.json mcp-servers.json preset-declare.json settings.json; do
  [ -f "$KB_DIR/$f" ] && put "$KB_DIR/$f" "/opt/artex/redteam/$f"
done
for tgz in "$SKILLS_TGZ" "$POCS_TGZ" "$KBTG_TGZ"; do
  [ -f "$tgz" ] && put "$tgz" "/root/$(basename "$tgz")"
done
run "cd /opt/artex && \
  [ -f /root/artex-skills.tgz ] && tar xzf /root/artex-skills.tgz; \
  [ -f /root/artex-pocs.tgz ] && tar xzf /root/artex-pocs.tgz; \
  [ -f /root/artex-kbtg.tgz ] && tar xzf /root/artex-kbtg.tgz -C /opt/artex; \
  if [ -d /opt/artex/redteam/redteam/kb-tgsec ]; then mv /opt/artex/redteam/redteam/kb-tgsec /opt/artex/redteam/ && rmdir /opt/artex/redteam/redteam; fi; \
  echo assets-ok"

say "4/9 配置与 systemd"
run "cat > /opt/artex/config.json <<'EOF'
{\"database\":{\"host\":\"127.0.0.1\",\"port\":5432,\"user\":\"artex\",\"password\":\"Artex#2026\",\"dbname\":\"artex\",\"sslmode\":\"disable\"},\"knowledge_dir\":\"redteam\"}
EOF
cat > /etc/systemd/system/artex.service <<'EOF'
[Unit]
Description=ARTEX autonomous pentest platform
After=network-online.target postgresql.service
Wants=postgresql.service

[Service]
Type=simple
WorkingDirectory=/opt/artex
Environment=ARTEX_HOME=/opt/artex
Environment=DSH_HOME=/opt/artex
Environment=ARTEX_KB_DIR=/opt/artex/redteam
Environment=HOME=/root
ExecStart=/opt/artex/artex -addr 0.0.0.0:8787 -data /opt/artex/data
Restart=always
RestartSec=5
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload && echo unit-ok"

say "5/9 工具链"
run "mkdir -p /opt/artex/data/tools && cd /opt/artex/data/tools && \
 for spec in nuclei httpx subfinder naabu dnsx katana; do \
   if [ ! -x \$spec ]; then \
     tag=\$(curl -sS -o /dev/null -w '%{redirect_url}' --max-time 20 https://github.com/projectdiscovery/\$spec/releases/latest | sed -n 's#.*/tag/##p'); \
     ver=\${tag#v}; \
     curl -sSL --retry 3 -o /\$spec.zip \"https://github.com/projectdiscovery/\$spec/releases/download/\$tag/\${spec}_\${ver}_linux_amd64.zip\" && \
     unzip -o -q /\$spec.zip \$spec -d . && chmod +x \$spec; \
   fi; \
 done; \
 [ -x chisel ] || (curl -sSL --retry 3 -o chisel https://github.com/jpillora/chisel/releases/latest/download/chisel_\$(curl -sS -o /dev/null -w '%{redirect_url}' https://github.com/jpillora/chisel/releases/latest | sed -n 's#.*/tag/v##p')_linux_amd64.gz && gunzip -f chisel && chmod +x chisel); \
 [ -x gogo ] || (curl -sSL --retry 3 -o gogo https://github.com/chainreactors/gogo/releases/latest/download/gogo_linux_amd64 && chmod +x gogo); \
 [ -x fscan ] || (curl -sSL --retry 3 -o fscan https://github.com/shadow1ng/fscan/releases/latest/download/fscan-linux-amd64 && chmod +x fscan || \
   curl -sSL --retry 3 -o fscan https://github.com/shadow1ng/fscan/releases/download/v2.2.3/fscan-nolocal_2.2.3_linux_x64 && chmod +x fscan); \
 [ -x ffuf ] || (curl -sSL --retry 3 -o /ffuf.tgz https://github.com/ffuf/ffuf/releases/latest/download/ffuf_2.1.0_linux_amd64.tar.gz && tar xzf /ffuf.tgz -C / ffuf && install -m755 /ffuf ffuf); \
 [ -x gospider ] || (curl -sSL --retry 3 -o /gs.zip https://github.com/jaeles-project/gospider/releases/latest/download/gospider_v1.1.6_linux_x86_64.zip && unzip -o -q /gs.zip -d /gs && install -m755 /gs/gospider_v1.1.6_linux_x86_64/gospider .); \
 [ -x frpc ] || (curl -sSL --retry 3 -o /frp.tgz https://github.com/fatedier/frp/releases/latest/download/frp_0.61.1_linux_amd64.tar.gz && tar xzf /frp.tgz -C / && install -m755 /frp_0.61.1_linux_amd64/frpc . && install -m755 /frp_0.61.1_linux_amd64/frps .); \
 [ -x ligolo-proxy ] || (curl -sSL --retry 3 -o /lp.tgz https://github.com/nicocha30/ligolo-ng/releases/latest/download/ligolo-ng_proxy_0.8.2_linux_amd64.tar.gz && tar xzf /lp.tgz -C / && install -m755 /proxy ligolo-proxy); \
 [ -x ligolo-agent ] || (curl -sSL --retry 3 -o /la.tgz https://github.com/nicocha30/ligolo-ng/releases/latest/download/ligolo-ng_agent_0.8.2_linux_amd64.tar.gz && tar xzf /la.tgz -C / && install -m755 /agent ligolo-agent); \
 python3 -m pip install --quiet impacket pypykatz sqlmap dirsearch 2>&1 | tail -1; \
 for t in atexec getnpusers getuserspns psexec secretsdump smbclient wmiexec sqlmap dirsearch; do p=\$(command -v \$t) && ln -sf \$p ./\$t; done; \
 mkdir -p wordlists && cd wordlists && \
 [ -f dir-common.txt ] || curl -sSL -o dir-common.txt https://raw.githubusercontent.com/danielmiessler/SecLists/master/Discovery/Web-Content/common.txt; \
 [ -f subdomain-top.txt ] || curl -sSL -o subdomain-top.txt https://raw.githubusercontent.com/danielmiessler/SecLists/master/Discovery/DNS/subdomains-top1million-20000.txt; \
 ls /opt/artex/data/tools | tr '\n' ' '"

say "6/9 mihomo（代理池内核）"
run "mkdir -p /opt/artex/data/tools/mihomo && cd /opt/artex/data/tools/mihomo && \
 [ -x mihomo-linux-amd64 ] || (tag=\$(curl -sS -o /dev/null -w '%{redirect_url}' https://github.com/MetaCubeX/mihomo/releases/latest | sed -n 's#.*/tag/##p'); \
   ver=\${tag#v}; curl -sSL --retry 3 -o m.gz \"https://github.com/MetaCubeX/mihomo/releases/download/\$tag/mihomo-linux-amd64-\${ver}.gz\" && gunzip -f m.gz && mv m mihomo-linux-amd64 && chmod +x mihomo-linux-amd64); \
 ./mihomo-linux-amd64 -v | head -1"

say "7/9 nuclei 模板"
run "[ -d /opt/artex/nuclei-templates/http ] || (rm -rf /tmp/nt && git clone --depth 1 -q https://github.com/projectdiscovery/nuclei-templates.git /tmp/nt && mkdir -p /opt/artex/nuclei-templates && cp -r /tmp/nt/* /opt/artex/nuclei-templates/); du -sh /opt/artex/nuclei-templates"

say "8/9 Node + Playwright MCP（browser MCP）"
run "node -v 2>/dev/null | grep -q 'v2[0-9]' || (cd /tmp && curl -sSL -o node.tar.xz https://nodejs.org/dist/v22.14.0/node-v22.14.0-linux-x64.tar.xz && tar xJf node.tar.xz -C /usr/local --strip-components=1); \
 command -v playwright-mcp >/dev/null || npm install -g @playwright/mcp@latest 2>&1 | tail -2; \
 [ -d /root/.cache/ms-playwright/chromium-* ] || (cd /tmp && npx playwright install --with-deps chromium 2>&1 | tail -2); \
 node -v; command -v playwright-mcp"

say "9/9 启动"
run "systemctl enable --now artex >/dev/null 2>&1; systemctl restart artex; sleep 30; systemctl is-active artex;  echo -n '门控入口: '; cat /opt/artex/data/gate.path; echo;  journalctl -u artex -n 30 --no-pager | grep -aE 'deployseed|kb\]|autobind|mcp\]|skills\]' | tail -6;  TOKEN=\$(basename \$(cat /opt/artex/data/gate.path) | sed 's/^g-//');  curl -s -m 10 -c /tmp/gk -o /dev/null -X POST --data-urlencode \"password=\$TOKEN\" \"http://127.0.0.1:8787\$(cat /opt/artex/data/gate.path)\";  echo -n '技能索引: '; curl -s -m 180 -b /tmp/gk -X POST http://127.0.0.1:8787/api/skills/reindex -o /dev/null -w '%{http_code}\n';  echo -n '技能数:   '; curl -s -m 60 -b /tmp/gk http://127.0.0.1:8787/api/skills | grep -o '\"name\"' | wc -l"
cat <<EOF

部署完成。剩下三件人工步骤：
  1. 浏览器开门控入口 → 设置管理员密码
  2. 授权：/api/license/status 看设备 ID → 签发 → 激活
  3. 配 LLM key / 代理池 / 通知
EOF
