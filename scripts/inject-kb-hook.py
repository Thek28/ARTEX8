#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""inject-kb-hook.py —— 往 agent 提示词里注入「知识与证据纪律」

## 为什么需要

知识库搬进来了、`kb_search` 工具和 `tgsec_kb` 命令也注册好了，但模型不会自动想起
它们 —— 尤其在被意图驱动、每步都要出成果的时候，它更倾向于"凭记忆编一个 payload
试试"而不是"先查一下有没有现成的"。

这块提示词做四件事：
  1. 说清**什么时候**该查（陌生组件 / 判断某类洞值不值得试 / 准备手搓 payload 前）
  2. 说清**查哪个**（内置 kb_search 查本平台台账；tgsec_kb 命令查 2.7 万份外部文档）
  3. **证据纪律**（只有真实回显才算 fact；扫描器输出标待确认；finding 三件套）
  4. **负面情报同样值钱**（命中"已证否"就换方向，把失败原因写进 fact）

## 实现

和 inject-env-facts.py 同一套做法：全程在 SQL 里改，一次 CTE 完成「插新版本 +
指针前移」，`agent_prompts` 表本身就是版本历史。

## 用法

  python scripts/inject-kb-hook.py --status
  python scripts/inject-kb-hook.py            # 注入（幂等）
  python scripts/inject-kb-hook.py --revert   # 移除
"""
from __future__ import annotations

import argparse
import os
import subprocess
import sys
import tempfile

PSQL = os.environ.get("ARTEX_PSQL", r"D:\ARTEX\pgsql\bin\psql.exe")
PGHOST = os.environ.get("ARTEX_PG_HOST", "127.0.0.1")
PGPORT = os.environ.get("ARTEX_PG_PORT", "15433")
PGUSER = os.environ.get("ARTEX_PG_USER", "postgres")
PGDB = os.environ.get("ARTEX_PG_DB", "artex")
PGPASS = os.environ.get("PGPASSWORD", "Artex#2026")

MARKER = "知识与证据纪律（动手前先查库"
START = "━━ " + MARKER + "，别重复造轮子）━━"
END = "━━ 知识与证据纪律结束 ━━"

# 会做判断/执行的 agent。verifier / retester 是"验证已登记漏洞"，不需要查库；
# goals 只拆目标；kb_curator 本来就在管库。
TARGETS = [
    "worker",
    "worker.intranet",
    "pentest",
    "exploit",
    "cloud",
    "avevasion",
    "reverser",
    "payout_analyst",
    "code_auditor",
    "planner",
    "mainagent",
    "auto",
]

BLOCK = START + """

**什么时候查（别硬编 payload）**
- 遇到没打过的产品 / 组件 / 中间件 / CMS 版本 → 先查
- 要判断某类漏洞在这个目标上值不值得试 → 先查有没有同类案例
- 准备手搓 payload 或写利用脚本之前 → 先查有没有现成的
- 侦察阶段想知道"这个面通常还有什么" → 查对应攻击面域的 README

两条命令内没拿到可用结论就停手，改走实际探测。**不要为了"查资料"连续调三次检索。**

**查哪个（两个库，分工不同）**

1) `kb_search` 工具 —— 本平台沉淀的台账（`knowledge.db`）
   - `q` 用产品名 / CVE / 组件 / 关键词，中英混合都行（如「1panel 验证码绕过」）
   - 分档返回：**弹药**（已验证，可直接取用）/ **打法**（判据与参考）/ **负面情报**（已证否，别再走）
   - 命中后用 `kb_get` 取全文（会自动记一次复用）

2) `tgsec_kb` 命令行 —— 外部攻击面文档库（30 个域 / 2.7 万份文档 / 全量 0day PoC）
   - `--route "<任务原话>"` 拿到该读哪几份（返回阅读顺序）
   - `--read "domains/<面>/README.md"` 读整份文档
   - `--search "<关键词>"` 全库检索；`--stats` 看哪个域多少文件

**证据纪律**
- 只有真实执行并拿到回显的才算 fact / finding；「应该能」「理论上」「大概率」一律不算
- 扫描器（nuclei / fscan / naabu）的输出标为**待确认**，不要直接当 confirmed
- 报 finding 三件套齐全：可复现的请求或命令、原始回显、影响判定依据
- **报结论前先写一句证伪条件**：「如果出现 X 现象，就说明我这个判断是错的」。
  写不出证伪条件的结论先别报 —— 那通常意味着你还没真正验证它，只是看到了相似特征。
- 查到别人的 PoC 必须先验证（版本对得上、回显对得上）再用，**不要把别人的 payload 当结论**

**负面情报同样值钱**
命中「已证否」档就换方向，不要硬试同一个思路。验证失败时把**失败原因**写进 fact
（什么回复意味着被封、什么错码意味着不存在），让后续 worker 不再重复走这条路。

""" + END + "\n"


def run_sql(sql: str) -> str:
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
    print(f"{'agent':<16}{'提示词长度':>10}   知识库钩子")
    print("-" * 46)
    for line in out.splitlines():
        if not line.strip():
            continue
        key, ln, pos = (line.split("|") + ["", ""])[:3]
        print(f"{key:<16}{ln:>10}   {'已注入' if pos != '0' else '—'}")


def build_inject() -> str:
    return (
        "begin;\n"
        "with ins as (\n"
        "  insert into agent_prompts (agent_id, version, template_text, note, updated_by)\n"
        "  select a.id,\n"
        "         coalesce((select max(version) from agent_prompts where agent_id=a.id),0)+1,\n"
        "         rtrim(coalesce((select template_text from agent_prompts where id=a.current_prompt_id),''), E'\\n')"
        f" || E'\\n\\n' || {dollar(BLOCK)},\n"
        "         '注入知识与证据纪律（何时查库 + 证据三件套 + 负面情报复用）', 'inject-kb-hook'\n"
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
    pattern = "(?s)" + START + ".*?" + END + "\n?"
    return (
        "begin;\n"
        "with ins as (\n"
        "  insert into agent_prompts (agent_id, version, template_text, note, updated_by)\n"
        "  select a.id,\n"
        "         coalesce((select max(version) from agent_prompts where agent_id=a.id),0)+1,\n"
        "         rtrim(regexp_replace((select template_text from agent_prompts where id=a.current_prompt_id),\n"
        f"                              {dollar(pattern, 'artex_re')}, '', 's'), E'\\n') || E'\\n',\n"
        "         '回滚：移除知识与证据纪律块', 'inject-kb-hook'\n"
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
    ap.add_argument("--status", action="store_true", help="只看现状")
    ap.add_argument("--revert", action="store_true", help="移除已注入的块")
    ap.add_argument("--dry-run", action="store_true", help="打印 SQL，不执行")
    a = ap.parse_args()

    if not os.path.exists(PSQL):
        print(f"找不到 psql：{PSQL}")
        return 1

    show_status()
    if a.status:
        return 0

    sql = build_revert() if a.revert else build_inject()
    if a.dry_run:
        print("\n--- SQL ---")
        print(sql)
        return 0

    run_sql(sql)
    print(f"\n{'已回滚' if a.revert else '已注入'}。状态：\n")
    show_status()
    print("\n服务无需重启：提示词每次调用都从库里读。")
    return 0


if __name__ == "__main__":
    sys.exit(main())
