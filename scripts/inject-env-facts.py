#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""inject-env-facts.py —— 往 agent 提示词里注入「运行环境事实」块

## 为什么需要这块

平台的通用提示词没交代「命令到底跑在什么系统上」。ARTEX 部署在 Windows 时，
agent 会按 Linux 假设干活：反复 `ls -la /usr/bin/`、`find / -name ffuf`、
`apt install ffuf`，然后宣布「下一步安装 ffuf」—— Windows 上永远走不通，整轮空转。
同类平台的实测记录：某任务 488 次模型调用 / 1470 万输入 token，产出 0 条已验证发现。

这块提示词做五件事：
  1. 说清操作系统与 shell（Windows + PowerShell/cmd）
  2. 列出本机真实可用的工具与绝对路径
  3. 禁止 Linux 路径与包管理器写法，给 Windows 等价命令
  4. 禁止「反复尝试安装工具」，要求改用已有等价工具
  5. 反空转约束：同一动作重复两次没新信息就必须换方法

## 实现方式

**全程在 SQL 里改，不把提示词读进内存。** 原因：提示词是多行大文本，
从 psql 到 Python 再到 psql 之间任何一次换行/编码处理都可能静默损坏它
（实测踩过：psql 按行输出导致只读到第一行、base64 被折行截断）。

一次 CTE 完成「插新版本 + 把 current_prompt_id 指过去」：
    with ins as (insert ... select ... || BLOCK returning id, agent_id)
    update agents set current_prompt_id = ins.id from ins where agents.id = ins.agent_id;

`agent_prompts` 表本身就是版本历史，所以注入和回滚都可追溯，UI 里能看到。

## 用法

  python scripts/inject-env-facts.py --status   # 只看现状
  python scripts/inject-env-facts.py            # 注入（幂等）
  python scripts/inject-env-facts.py --revert   # 移除块，回到注入前

服务无需重启：提示词每次调用都从库里读。
"""
from __future__ import annotations

import argparse
import os
import subprocess
import sys
import tempfile

# ---------- 配置 ----------

PSQL = os.environ.get("ARTEX_PSQL", r"D:\ARTEX\pgsql\bin\psql.exe")
PGHOST = os.environ.get("ARTEX_PG_HOST", "127.0.0.1")
PGPORT = os.environ.get("ARTEX_PG_PORT", "15433")
PGUSER = os.environ.get("ARTEX_PG_USER", "postgres")
PGDB = os.environ.get("ARTEX_PG_DB", "artex")
PGPASS = os.environ.get("PGPASSWORD", "Artex#2026")

MARKER = "运行环境事实（每次动手前先读一遍"
START = "━━ " + MARKER + "，别猜）━━"
END = "━━ 运行环境事实结束 ━━"

# 只注入会真正执行命令的 agent。
# planner（读态势出意图）、goals（拆目标）、kb_curator（知识入库）是纯文本工作，不需要。
# TARGETS 里只放**会真正执行命令**的 agent。
#
# 排除的三个已在库里存在的：
#   mainagent    职责写明「不亲自执行渗透动作、不跑工具」，只调 add_intent 这类编排工具
#   planner      读态势、出意图，纯文本
#   goals        拆目标，纯文本
#   kb_curator   知识入库，纯文本
#
# 保留四个库里暂时没有的（cloud / reverser / payout_analyst / code_auditor）：
# 它们是同一套体系里可能启用的专项 agent，一旦创建就会命中。
TARGETS = [
    "worker",
    "worker.intranet",
    "pentest",
    "exploit",
    "cloud",          # 云安全专项（未启用）
    "avevasion",
    "reverser",       # 逆向专项（未启用）
    "payout_analyst", # 出款链路专项（未启用）
    "code_auditor",   # 源码审计专项（未启用）
    "verifier",
    "retester",
    "auto",
]

# ── 三个平台的环境事实块 ──
#
# 原来只有一块，写死 Windows —— Linux/macOS 部署时等于告诉 agent「你在 Windows
# 上，没有 /tmp」，比不说更糟（agent 会用 PowerShell 语法，全部失败）。
# 现在按 --platform 选；auto 用 platform.system() 判断。
#
# 平台无关的部分（反空转、WAF 六变体）抽到 COMMON，三块共用一个常量。

COMMON = """- **工具缺失时的正确动作**：先查系统有没有（见上），再查上面工具箱路径；找不到就用**等价替代**
  （ffuf 代 dirb、nuclei 代 nikto、httpx 代自写探针、目标语言的解释器代 perl）。
  **禁止连续两次以上尝试安装同一个工具**，也禁止把"下一步安装 xx"当成结论输出。
- **反空转约束**：同一个动作（同一条命令 / 同一组参数）连续两次没有获得新信息 →
  必须换方法（换工具、换路径、换参数位置、换目标入口），并在 fact 里写清"换了什么、为什么"。
"""

WAF = """- 遇到 WAF 拦截（400 / 403 / 拦截页 / 超时）：**降速到 ≥3 秒/请求**，并至少换满 5 种变体
  （编码绕过 / 参数换位置 query→body→header→cookie / 换入口 源站 IP+Host 或 staging 子域 /
  换信道 代理池 / 换时序 分块或 HTTP2）之后才允许标记 blocked。

"""

BLOCK_WINDOWS = START + """

- 你的命令执行在 **Windows** 上，shell 是 PowerShell 与 cmd.exe。
  **不是 Linux**：没有 /usr/bin、/etc、/tmp、apt、yum、systemd、procfs。
- 需要 Linux 风格命令时：用 `bash -c "<命令>"`（Git Bash），或直接写 Windows 原生命令。
- 本机已装工具（**直接用绝对路径，不要尝试安装**；若路径不存在说明部署位置不同，
  用 `where <名字>` / `Get-ChildItem -Recurse -Filter <名字>` 在部署根目录下找）：
  * 军火库 `<部署根>\\data\\tools\\`：nuclei.exe、naabu.exe、httpx、katana、ffuf.exe、
    fscan.exe、subfinder、dnsx.exe、gogo、suo5、chisel.exe、mimikatz.exe、
    laZagne.exe、ligolo-proxy、peass\\
  * 红队工具链 `<部署根>\\redteam\\toolkit\\`：gogo.exe、fscan\\fscan_windows_x64.exe、
    suo5-windows-amd64.exe、dirsearch\\、oneforall\\、wordlists\\
  * Python（含 impacket / nxc / pypykatz / requests）：`<部署根>\\data\\tools\\postx-venv\\Scripts\\python.exe`
  * 字典：`<部署根>\\data\\tools\\wordlists\\`（dir-common-10769.txt / subdomain-20024.txt / top_100.txt）
- 路径与命令写法：
  * 路径用 `D:\\path\\to\\file` 或相对路径；**不要用** `/usr/...`、`/etc/...`、`/tmp/...`
    （会报 "cannot find path"）。
  * 列目录：`dir` 或 `Get-ChildItem`；找文件：`where` 或 `Get-Command`。
    不要 `ls /`、`find / -name ...`。
  * 管道/重定向按 PowerShell 语法写；复杂脚本先落盘成 .ps1 / .py 再执行。
""" + COMMON + """- 打远程 Linux 服务的漏洞时：命令仍在**本机 Windows** 执行，通过网络协议（HTTP / SMB 客户端 /
  ssh.exe）去打，不要在本地找 Linux 二进制。
""" + WAF + END + "\n"

BLOCK_LINUX = START + """

- 你的命令执行在 **Linux** 上，shell 是 bash。有 /usr/bin、/tmp、procfs 这些标准结构。
- 本机已装工具（**直接用绝对路径，不要尝试装**；若路径不存在说明部署根不同，
  用 `command -v <名字>` / `find <部署根>/data/tools -maxdepth 2 -name '<名字>*'` 去找）：
  * 军火库 `<部署根>/data/tools/`：nuclei、naabu、httpx、katana、ffuf、fscan、gogo、
    subfinder、dnsx、gospider、ksubdomain、chisel、frpc、frps、ligolo-agent、
    ligolo-proxy、peass、dirsearch/、oneforall/（**没有 .exe 后缀**）
  * Python（含 impacket / nxc / pypykatz / requests）：
    `<部署根>/data/tools/postx-venv/bin/python3`；没有这个 venv 就用系统 `python3`
  * 字典：`<部署根>/data/tools/wordlists/`（dir-common-10769.txt / subdomain-20024.txt / top_100.txt）
- 路径与命令写法：
  * 路径用 `<部署根>/...` 或相对路径；**不要用** Windows 的 `C:\\`、`\\data\\tools\\`、
    `Get-ChildItem`、`where`（Linux 上没有这些）。
  * 列目录：`ls -la`；找文件：`which` / `command -v` / `find <部署根> -maxdepth 3 -name ...`。
    不要全盘 `find / -name ...`（慢且没意义，工具都在部署根下）。
  * 管道/重定向按 bash 语法；复杂脚本先落盘成 .sh / .py 再执行（`chmod +x` 后跑）。
- 缺依赖时的正确动作：**优先用打包好的**（工具都是静态二进制，可直接跑）；
  `pip install` / `apt install` 在离线部署里多半失败，试一次不通就不要再试，
  改用等价替代或已有的二进制。
""" + COMMON + """- 打远程 Windows 服务的漏洞时：命令仍在**本机 Linux** 执行，通过网络协议（HTTP / SMB 客户端 /
  impacket 脚本 / ssh）去打，不要在本地找 Windows 二进制。
""" + WAF + END + "\n"

BLOCK_MACOS = START + """

- 你的命令执行在 **macOS** 上，shell 是 zsh（bash 也兼容）。有 /usr/bin、/private/tmp 这些结构。
- 本机已装工具（**直接用绝对路径，不要尝试装**；若路径不存在说明部署根不同，
  用 `command -v <名字>` / `find <部署根>/data/tools -maxdepth 2 -name '<名字>*'` 去找）：
  * 军火库 `<部署根>/data/tools/`：nuclei、naabu、httpx、katana、ffuf、fscan、gogo、
    subfinder、dnsx、gospider、chisel、frpc、frps、ligolo-agent、ligolo-proxy、peass、
    dirsearch/、oneforall/（**没有 .exe 后缀**）
  * Python（含 impacket / nxc / pypykatz / requests）：
    `<部署根>/data/tools/postx-venv/bin/python3`；没有这个 venv 就用系统 `python3`
  * 字典：`<部署根>/data/tools/wordlists/`（dir-common-10769.txt / subdomain-20024.txt / top_100.txt）
- 路径与命令写法：
  * 路径用 `<部署根>/...` 或相对路径；**不要用** Windows 的 `C:\\`、`\\data\\tools\\`、
    `Get-ChildItem`、`where`。
  * 列目录：`ls -la`；找文件：`which` / `command -v` / `find <部署根> -maxdepth 3 -name ...`。
  * 管道/重定向按 zsh/bash 语法；复杂脚本先落盘成 .sh / .py 再执行。
- **Gatekeeper 提醒**：从外部拷进来的二进制第一次执行可能被拦（"cannot be opened
  because the developer cannot be verified"）。遇到时用 `xattr -d com.apple.quarantine <路径>`
  解一次即可，不要反复重试同一个命令。
- 缺依赖时的正确动作：优先用打包好的静态二进制；`brew install` 在离线部署里多半失败，
  试一次不通就不要再试，改用等价替代。
""" + COMMON + """- 打远程 Windows/Linux 服务的漏洞时：命令仍在**本机 macOS** 执行，通过网络协议去打。
""" + WAF + END + "\n"

def build_block(platform: str) -> str:
    """按平台选块。platform: windows / linux / macos"""
    if platform == "linux":
        return BLOCK_LINUX
    if platform == "macos":
        return BLOCK_MACOS
    return BLOCK_WINDOWS



# ---------- psql ----------

def run_sql(sql: str) -> str:
    """SQL 写临时文件再执行 —— 避免命令行转义破坏中文与引号。"""
    env = dict(os.environ)
    env["PGPASSWORD"] = PGPASS
    env["PGCLIENTENCODING"] = "UTF8"
    fd, path = tempfile.mkstemp(suffix=".sql")
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as f:
            f.write(sql)
        r = subprocess.run(
            [PSQL, "-h", PGHOST, "-p", PGPORT, "-U", PGUSER, "-d", PGDB,
             "-v", "ON_ERROR_STOP=1", "-q", "-f", path],
            capture_output=True, env=env,
        )
        if r.returncode != 0:
            raise RuntimeError(r.stderr.decode("utf-8", "replace").strip())
        return r.stdout.decode("utf-8", "replace")
    finally:
        try:
            os.remove(path)
        except OSError:
            pass


def dollar(s: str, tag: str = "artex_block") -> str:
    t = tag
    while ("$" + t + "$") in s:
        t += "x"
    return "$" + t + "$" + s + "$" + t + "$"


def keylist() -> str:
    return ",".join("'" + k + "'" for k in TARGETS)


def show_status() -> None:
    sql = (
        "\\pset tuples_only on\n\\pset format unaligned\n\\pset fieldsep '|'\n"
        "select a.key, coalesce(length(p.template_text),0), "
        f"coalesce(position({dollar(MARKER)} in p.template_text),0) "
        "from agents a left join agent_prompts p on p.id=a.current_prompt_id "
        f"where a.key in ({keylist()}) order by a.key;\n"
    )
    out = run_sql(sql)
    print(f"{'agent':<16}{'提示词长度':>10}   环境事实块")
    print("-" * 44)
    for line in out.splitlines():
        if not line.strip():
            continue
        key, ln, pos = (line.split("|") + ["", ""])[:3]
        print(f"{key:<16}{ln:>10}   {'已注入' if pos != '0' else '—'}")


def build_inject(platform: str = "windows") -> str:
    """插新版本（当前文本 || BLOCK）+ 指针前移。已注入的跳过。

    platform 决定注入哪一块（windows / linux / macos）——同一套 agent 提示词
    在不同平台上要交代不同的事实，否则 agent 会按错的平台假设干活。
    """
    block = build_block(platform)
    label = {"windows": "Windows", "linux": "Linux", "macos": "macOS"}.get(platform, platform)
    return (
        "begin;\n"
        "with ins as (\n"
        "  insert into agent_prompts (agent_id, version, template_text, note, updated_by)\n"
        "  select a.id,\n"
        "         coalesce((select max(version) from agent_prompts where agent_id=a.id),0)+1,\n"
        "         rtrim(coalesce((select template_text from agent_prompts where id=a.current_prompt_id),''), E'\\n')"
        f" || E'\\n\\n' || {dollar(block)},\n"
        f"         '注入运行环境事实（{label} 环境 + 反空转约束）', 'inject-env-facts'\n"
        "  from agents a\n"
        f"  where a.key in ({keylist()})\n"
        f"    and coalesce((select position({dollar(MARKER)} in template_text)\n"
        "                   from agent_prompts where id=a.current_prompt_id),0) = 0\n"
        "  returning id, agent_id\n"
        ")\n"
        "update agents set current_prompt_id = ins.id, updated_at = now()\n"
        "from ins where agents.id = ins.agent_id;\n"
        "commit;\n"
    )


def build_revert() -> str:
    """插新版本（从当前文本里删掉块）+ 指针前移。没注入过的跳过。"""
    # PostgreSQL 的 's' 标志让 . 也匹配换行；.*? 非贪婪
    pattern = "(?s)" + START.replace("（", "（").replace("）", "）") + ".*?" + END + "\n?"
    return (
        "begin;\n"
        "with ins as (\n"
        "  insert into agent_prompts (agent_id, version, template_text, note, updated_by)\n"
        "  select a.id,\n"
        "         coalesce((select max(version) from agent_prompts where agent_id=a.id),0)+1,\n"
        f"         rtrim(regexp_replace((select template_text from agent_prompts where id=a.current_prompt_id),\n"
        f"                              {dollar(pattern, 'artex_re')}, '', 's'), E'\\n') || E'\\n',\n"
        "         '回滚：移除运行环境事实块', 'inject-env-facts'\n"
        "  from agents a\n"
        f"  where a.key in ({keylist()})\n"
        f"    and coalesce((select position({dollar(MARKER)} in template_text)\n"
        "                   from agent_prompts where id=a.current_prompt_id),0) > 0\n"
        "  returning id, agent_id\n"
        ")\n"
        "update agents set current_prompt_id = ins.id, updated_at = now()\n"
        "from ins where agents.id = ins.agent_id;\n"
        "commit;\n"
    )


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--status", action="store_true", help="只看现状，不改库")
    ap.add_argument("--revert", action="store_true", help="移除已注入的块")
    ap.add_argument("--dry-run", action="store_true", help="打印 SQL，不执行")
    ap.add_argument("--platform", choices=["auto", "windows", "linux", "macos"], default="auto",
                    help="注入哪个平台的环境事实块（默认 auto 按当前系统判断）")
    a = ap.parse_args()

    platform = a.platform
    if platform == "auto":
        import platform as _pf
        sysname = _pf.system().lower()
        platform = "macos" if sysname == "darwin" else ("linux" if sysname == "linux" else "windows")
    print(f"平台：{platform}")

    if not os.path.exists(PSQL):
        print(f"找不到 psql：{PSQL}（用 ARTEX_PSQL 指定）")
        return 1

    show_status()
    if a.status:
        return 0

    sql = build_revert() if a.revert else build_inject(platform)
    if a.dry_run:
        print("\n--- 将要执行的 SQL ---")
        print(sql)
        return 0

    run_sql(sql)
    print(f"\n{'已回滚' if a.revert else '已注入'}。改动后的状态：\n")
    show_status()
    print("\n服务无需重启：提示词每次调用都从库里读。")
    print("回滚：python scripts/inject-env-facts.py --revert（或 UI 里选历史版本）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
