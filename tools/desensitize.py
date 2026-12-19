#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
ARTEX 知识库深度脱敏器

用法:
    python desensitize.py <知识库目录>          # 扫描并报告（dry-run，不改文件）
    python desensitize.py <知识库目录> --apply  # 实际写入

处理对象:
    <目录>/knowledge.db      所有文本字段
    <目录>/pocs/**           文件名、目录名、文件正文

策略（白名单制）:
    · 技术/基础设施域名（github.com、asp.net、qiniu.com…）→ 保留
      —— 它们是 POC 的组成部分（依赖源、API 端点、框架名），删了脚本就不通了
    · 保留地址段（127.0.0.1、10.x、192.168.x、192.0.2.x…）→ 保留
    · 其余一切「像真实靶标的」域名/IP → 替换成编号占位符
      target1.example.com / 192.0.2.1 （TEST-NET-1，RFC 5737 文档专用段）

为什么编号而不统一替换成一个:
    同一份 POC 里常有「攻击机 → 目标机 A → 目标机 B」的多跳关系，全换成同一个
    占位符会把拓扑抹平、脚本语义失真。编号替换在同一次运行内保持一致映射，
    跨文件不保证一致（避免通过编号反推真实对应关系）。
"""
import os
import re
import sqlite3
import sys
import zlib

# ── 保留：技术/基础设施域名（POC 的组成部分，不是靶标）──────────────────────
KEEP_DOMAINS = {
    # 代码托管 / 依赖源
    "github.com", "githubusercontent.com", "gitee.com", "gitea.com", "gitlab.com",
    "pypi.org", "npmjs.com", "crates.io", "maven.org", "sonatype.org",
    # 框架 / 产品 / 中间件（POC 必须点名）
    "asp.net", "phpwind.net", "thinkphp.cn", "1panel.cn", "eyoucms.com",
    "spring.io", "apache.org", "nginx.org", "mysql.com", "postgresql.org",
    "redis.io", "mongodb.com", "elastic.co", "docker.com", "kubernetes.io",
    "jenkins.io", "tomcat.apache.org", "jetty.org", "openssl.org",
    # 云 / CDN / DNS（技术引用）
    "amazonaws.com", "aliyun.com", "alicdn.com", "alidns.com", "myqcloud.com",
    "qiniu.com", "cloudflare.com", "cloudflare.net", "akamai.net", "fastly.net",
    "azure.com", "microsoftonline.com", "googleapis.com", "gstatic.com",
    # LLM / API（技术引用）
    "openai.com", "anthropic.com", "deepseek.com", "ollama.com", "openrouter.ai",
    "huggingface.co", "modelscope.cn",
    # 安全 / 情报 / 工具（POC 引用的数据源）
    "mitre.org", "nvd.nist.gov", "cve.org", "vuldb.com", "exploit-db.com",
    "alienvault.com", "certspotter.com", "crt.sh", "rapiddns.io", "hackertarget.com",
    "fofa.info", "shodan.io", "censys.io", "virustotal.com", "ipip.net",
    "check-host.net", "ip-api.com", "ipify.org", "myip.com", "whatismyip.com",
    "projectdiscovery.io", "nuclei.projectdiscovery.io",
    # 通用 / SEO / 邮箱服务（示例与噪声）
    "example.com", "example.org", "example.net", "target.com", "test.com",
    "localhost.com", "invalid", "test", "local",
    "gmail.com", "outlook.com", "qq.com", "163.com", "126.com", "sina.com",
    "mailinator.com", "yopmail.com", "dropmail.me", "guerrillamail.com",
    # 社交 / 文档 / 通用站（技术讨论引用）
    "microsoft.com", "apple.com", "amazon.com", "baidu.com", "csdn.net",
    "cnblogs.com", "juejin.cn", "zhihu.com", "stackoverflow.com", "stackexchange.com",
    "wikipedia.org", "wikimedia.org", "mozilla.org", "x.com", "twitter.com",
    "youtube.com", "reddit.com", "medium.com", "wordpress.org", "wordpress.com",
    "readme.io", "notion.so", "atlassian.net", "slack.com", "discord.com",
    # 其它技术域（观测到的）
    "lencr.org", "changedetection.io", "obfuscator.io", "poste.io", "sslip.io",
    "nip.io", "polyfill.io", "short.io", "utip.io", "workers.dev",
    "mastodon.online", "mastodon.social", "fosstodon.org", "infosec.exchange",
    "battle.net", "chess.com", "booking.com", "hotels.com", "voices.com",
    "monday.com", "softr.io", "squidex.io", "useanvil.com", "mybuilder.com",
    "draw.io", "grep.app", "itch.io", "codepen.io", "particle.io",
    "block.io", "cash.app", "carrd.co", "ello.co", "about.me", "raddle.me",
    "tiempo.com", "watchmemore.com", "linux.org", "bob0b00", "substack.com",
    "mailgun.com", "sendgrid.net", "twilio.com", "aliyun.com", "weicloud360.com",
    "jumpcdn.net", "cdngslb.com", "kunlunxx.com", "dujiao-next.com",
}

# ── 保留：地址段（本地/私网/文档保留/公共 DNS）──────────────────────────────
KEEP_IP_PATTERNS = [
    re.compile(r"^0\."),
    re.compile(r"^10\."),
    re.compile(r"^127\."),
    re.compile(r"^169\.254\."),
    re.compile(r"^172\.(1[6-9]|2\d|3[01])\."),
    re.compile(r"^192\.168\."),
    re.compile(r"^192\.0\.2\."),          # TEST-NET-1（我们写进去的占位符）
    re.compile(r"^198\.51\.100\."),       # TEST-NET-2
    re.compile(r"^203\.0\.113\."),        # TEST-NET-3
    re.compile(r"^255\."),
    re.compile(r"^(8\.8\.8\.8|1\.1\.1\.1|1\.0\.0\.1|9\.9\.9\.9|208\.67\.222\.222|208\.67\.220\.220)$"),
    re.compile(r"^2\.4\.4\.5$"),          # 常见示例
    re.compile(r"^1\.2\.3\.4$"),          # 已是占位符
]

# ── 保留：域名后缀（不是靶标域，是协议/系统标识）────────────────────────────
KEEP_SUFFIXES = (".local", ".internal", ".lan", ".test", ".invalid", ".arpa", ".localhost")


def is_kept_domain(d: str) -> bool:
    d = d.lower()
    if d in KEEP_DOMAINS:
        return True
    if d.endswith(KEEP_SUFFIXES):
        return True
    # 子域：父域在白名单里也算保留（api.github.com）
    parts = d.split(".")
    for i in range(1, len(parts) - 1):
        if ".".join(parts[i:]) in KEEP_DOMAINS:
            return True
    return False


def is_kept_ip(ip: str) -> bool:
    return any(p.match(ip) for p in KEEP_IP_PATTERNS)


# ── 正则 ─────────────────────────────────────────────────────────────────────
TLD = (r"(?:com|cn|net|org|xyz|top|vip|io|cc|info|biz|me|co|site|club|shop|online|"
       r"tech|app|dev|pro|ltd|store|fun|live|icu|win|bid|loan|date|wang|xin|ren|"
       r"group|work|art|design|space|website|host|press|cloud|ai|tv|fm|gg|us|uk|"
       r"jp|kr|hk|tw|sg|de|fr|ru|in|br|au|ca|nl|eu|edu|gov|mil|int|aero|asia|"
       r"cat|jobs|mobi|museum|name|post|tel|travel|xxx|one|page|link|click|"
       r"download|racing|review|science|services|solutions|support|systems|"
       r"tools|today|uno|villas|vin|vision|vote|voyage|watch|wiki|zone)")
RE_IP = re.compile(r"\b(?:\d{1,3}\.){3}\d{1,3}\b")
RE_DOMAIN = re.compile(r"\b([a-z0-9][a-z0-9\-]{0,62}(?:\.[a-z0-9][a-z0-9\-]{0,62})*\.(?:" + TLD + r"))\b", re.I)
# 邮箱（单独处理，避免把 @ 前面的部分当域名替换）
RE_EMAIL = re.compile(r"\b[a-z0-9._%+\-]+@([a-z0-9.\-]+\.[a-z]{2,})\b", re.I)
# URL 里的 host:port
RE_HOSTPORT = re.compile(r"\b((?:[a-z0-9\-]+\.)+[a-z]{2,}):(\d{2,5})\b", re.I)


class Scrubber:
    def __init__(self):
        self.ip_map = {}
        self.dom_map = {}
        self.next_ip = 1
        self.next_dom = 1

    def _ip_repl(self, m):
        ip = m.group()
        if is_kept_ip(ip):
            return ip
        if ip not in self.ip_map:
            # 192.0.2.0/24 = RFC 5737 文档保留段，永不指向真实主机
            self.ip_map[ip] = f"192.0.2.{self.next_ip}"
            self.next_ip = (self.next_ip % 254) + 1
        return self.ip_map[ip]

    def _dom_repl(self, m):
        d = m.group(1)
        if is_kept_domain(d):
            return d
        key = d.lower()
        if key not in self.dom_map:
            self.dom_map[key] = f"target{self.next_dom}.example.com"
            self.next_dom = (self.next_dom % 900) + 1
        return self.dom_map[key]

    def scrub(self, text: str) -> str:
        if not text:
            return text
        # 裸标识（无点号的靶标短码/账号/库名）先替换，避免被后续规则拆散。
        # 用 crc32 而非 hash()：hash() 对 str 每进程随机（PYTHONHASHSEED），
        # 会让同一份输入两次运行得到不同结果、无法复现比对。
        text = RE_BARE_TOKEN.sub(lambda m: f"tgt{zlib.crc32(m.group(0).lower().encode()) % 9000 + 1000}", text)
        # 邮箱：保留本地部分与域名判定
        text = RE_EMAIL.sub(lambda m: m.group(0) if is_kept_domain(m.group(1)) else "user@example.com", text)
        # host:port
        text = RE_HOSTPORT.sub(lambda m: m.group(0) if is_kept_domain(m.group(1)) else
                               f"{self._dom_repl_direct(m.group(1))}:{m.group(2)}", text)
        text = RE_DOMAIN.sub(self._dom_repl, text)
        text = RE_IP.sub(self._ip_repl, text)
        return text

    def _dom_repl_direct(self, d):
        if is_kept_domain(d):
            return d
        key = d.lower()
        if key not in self.dom_map:
            self.dom_map[key] = f"target{self.next_dom}.example.com"
            self.next_dom = (self.next_dom % 900) + 1
        return self.dom_map[key]


# ── 裸标识（不带点号，正则抓不到的靶标痕迹）────────────────────────────────
# 实测漏网三类：
#   · 站群短码/账号：`1113060`、`8886060`（宝塔站点根目录名，常被当 FTP 账号）
#   · 库名/文件名：`am012345.sql`
#   · 随机子域前缀：`moh6hrwx4t`（同一站群的多套入口）
# 它们没有点号，域名/IP 正则抓不到；且常嵌在更长的串里（`1113060ab3`），
# 所以**不能加 \b 词边界**——按子串替换。
#
# 词表按「长度≥5 或明显唯一」筛过：`ops`/`ty`/`904` 这类短词会误伤正文，一律不列。
# 换知识库时按同样标准增补。
BARE_TARGET_TOKENS = [
    # 站群编号 / 站点段
    "770568", "798755", "789865", "770588", "hk000999", "jd8989",
    "1113060", "1113070", "1115585aqgl1", "8886060", "9995885",
    "2225252", "2225353", "2228656", "3211122",
    # 品牌 / 单位名（中文靶标）
    "白小姐站群", "白小姐", "大港澳",
    # 随机子域前缀（同站群多入口）
    "moh6hrwx4t", "hwxscqa", "rdtfozj", "mill4ay0s3", "k8k7qb2",
    "u8pfxaa", "hka4atya", "wwwddxx", "dh9dtcvla3", "898824dx",
    # 库名 / 包名 / 其它标识
    "am012345", "six168", "2ffaav4", "pockgo", "hetune", "449918",
    "aigemini", "12ko50", "huomatiaozhuangmm", "thbac2dsua6v",
    "4agmygqlqb", "miaomiaocode", "cottoken", "ugt0dc", "kj5799f",
    "kk67k67", "kltotee", "luckywin666", "im5pankou", "jsbn016",
    "mk3lsv", "nananobanana", "opspg2026", "ptcxypzj", "pziikq7",
    "pzmnzup", "pzq6b85", "ribi123", "tta88", "xqtd520qidong",
    "zmarsa", "hackqing", "aicohere", "jhhes", "cck8a", "cqjdk",
    "ellaixshop", "ff6876f", "firstworkgoing", "gemiaude", "imfht",
    "ky588", "lmim1", "mqiedu", "pulmi", "apc1800", "appbet988",
    "dujiao-next", "q448", "166cc", "2026kfx",
]
# 子串匹配（不加 \b）：`1113060` 必须能在 `1113060ab3` 里命中
RE_BARE_TOKEN = re.compile(
    "(" + "|".join(re.escape(t) for t in sorted(set(BARE_TARGET_TOKENS), key=len, reverse=True)) + ")",
    re.I,
)


# knowledge.db 里需要清洗的文本列
TEXT_COLUMNS = ("code", "title", "cve", "component", "versions", "severity",
                "language", "source", "source_url", "description", "usage",
                "content", "path", "verified_note", "used_on",
                "engagement_id", "engagement_name", "asset_target",
                "found_by_agent", "tags", "created_by")


def scrub_db(db_path, sc, apply):
    con = sqlite3.connect(db_path)
    con.row_factory = sqlite3.Row
    cur = con.cursor()
    cols = [r[1] for r in cur.execute("PRAGMA table_info(poc)")]
    target_cols = [c for c in cols if c in TEXT_COLUMNS]
    rows = cur.execute(f"SELECT id, {','.join(target_cols)} FROM poc").fetchall()
    changed = 0
    for row in rows:
        updates = {}
        for col in target_cols:
            old = row[col]
            if not old:
                continue
            new = sc.scrub(str(old))
            if new != old:
                updates[col] = new
        if updates:
            sets = ",".join(f"{c}=?" for c in updates)
            cur.execute(f"UPDATE poc SET {sets} WHERE id=?", (*updates.values(), row["id"]))
            changed += 1
    if apply:
        con.commit()
        # SQLite 的 UPDATE 是「写新行 + 旧行留在空闲页」——不 VACUUM 的话，
        # 用 strings/grep 扫库文件仍能读到原文（已实测）。VACUUM 重建整库、
        # 把空闲页释放掉。fts 表若有也要一并清。
        try:
            cur.execute("SELECT name FROM sqlite_master WHERE type='table' AND name LIKE '%fts%'")
            for (t,) in cur.fetchall():
                try:
                    cur.execute(f"INSERT INTO {t}({t}) VALUES('rebuild')")
                except sqlite3.Error:
                    pass
            con.commit()
        except sqlite3.Error:
            pass
        con.execute("VACUUM")
        con.commit()
    con.close()
    return changed, len(rows)


def scrub_pocs(pocs_dir, sc, apply):
    """清洗 pocs/ 的文件正文 + 目录名/文件名"""
    changed_files = 0
    total_files = 0
    renames = []
    for dirpath, dirnames, filenames in os.walk(pocs_dir, topdown=False):
        for fn in filenames:
            p = os.path.join(dirpath, fn)
            total_files += 1
            try:
                with open(p, encoding="utf-8", errors="ignore") as f:
                    old = f.read()
            except OSError:
                continue
            new = sc.scrub(old)
            if new != old:
                changed_files += 1
                if apply:
                    with open(p, "w", encoding="utf-8", newline="") as f:
                        f.write(new)
            # 文件名里的靶标
            new_fn = sc.scrub(fn)
            if new_fn != fn:
                renames.append((dirpath, fn, new_fn))
        for dn in dirnames:
            new_dn = sc.scrub(dn)
            if new_dn != dn:
                renames.append((dirpath, dn, new_dn))

    # 重命名（从最深层往上，避免路径失效）
    renamed = 0
    for parent, old, new in renames:
        src, dst = os.path.join(parent, old), os.path.join(parent, new)
        if os.path.exists(src) and not os.path.exists(dst):
            if apply:
                os.rename(src, dst)
            renamed += 1
    return changed_files, total_files, renamed


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        return 2
    root = sys.argv[1]
    apply = "--apply" in sys.argv
    db = os.path.join(root, "knowledge.db")
    pocs = os.path.join(root, "pocs")

    sc = Scrubber()
    print(f"{'[写入]' if apply else '[试运行]'} 脱敏: {root}")
    print()

    if os.path.exists(db):
        ch, tot = scrub_db(db, sc, apply)
        print(f"  knowledge.db : {ch}/{tot} 条被改写")
    else:
        print("  knowledge.db : 未找到")

    if os.path.isdir(pocs):
        cf, tf, rn = scrub_pocs(pocs, sc, apply)
        print(f"  pocs/        : {cf}/{tf} 个文件内容被改写, {rn} 个目录/文件被重命名")
    else:
        print("  pocs/        : 未找到")

    print()
    print(f"  替换映射: {len(sc.ip_map)} 个 IP, {len(sc.dom_map)} 个域名")
    if not apply:
        print()
        print("  （这是试运行，未改动任何文件。加 --apply 实际写入）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
