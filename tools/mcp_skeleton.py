#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
把 MCP 配置骨架渲染成「给人看 + 可照抄」的文本，凭据与本机路径换成占位符。

输入：<infile>  每行一条，格式 name|transport|command|args_json|env_json|enabled
输出：<outfile> 文本

为什么单独用 Python 做：
    在 PowerShell 里做这件事要同时对付 here-string、JSON 的双反斜杠、正则转义，
    三层转义叠在一起反复出错（实测漏过 DSH_HOME 一次）。Python 的字符串处理
    直观得多，把这些脏活从打包脚本里剥出来。
"""
import json
import re
import sys

# 凭据 → 占位符
CRED_RULES = [
    (re.compile(r"Bearer\s+[A-Za-z0-9_.\-]{8,}"), "Bearer REPLACE_WITH_YOUR_TOKEN"),
    (re.compile(r'("FOFA_KEY"\s*:\s*)"[^"]*"'), r'\1"REPLACE_WITH_YOUR_FOFA_KEY"'),
    (re.compile(r'("FOFA_EMAIL"\s*:\s*)"[^"]*"'), r'\1"you@example.com"'),
    (re.compile(r"censys_[A-Za-z0-9_]{8,}"), "REPLACE_WITH_YOUR_CENSYS_KEY"),
]

# 明文密钥形态（32 位 hex、长随机串）——兜底，避免逐条枚举
GENERIC_KEY = re.compile(r"\b[A-Za-z0-9_\-]{28,}\b")


def sanitize(text: str, userprofile: str) -> str:
    for pat, rep in CRED_RULES:
        text = pat.sub(rep, text)
    # 本机路径：先换用户目录（原文与 JSON 双反斜杠形式都要命中），再换其它盘符路径
    if userprofile:
        for variant in (userprofile, userprofile.replace("\\", "\\\\")):
            text = text.replace(variant, "%USERPROFILE%")
    # 盘符路径（D:\xxx 或 D:\\xxx，直到引号/逗号结束）
    text = re.sub(r'[A-Za-z]:\\{1,2}[^",\]}\s]*', "%YOUR_PATH%", text)
    # 兜底：剩余的长随机串（真 key 通常 28+ 位）
    text = GENERIC_KEY.sub("REPLACE_WITH_YOUR_KEY", text)
    return text


def main():
    if len(sys.argv) < 4:
        print(__doc__)
        return 2
    infile, outfile, userprofile = sys.argv[1], sys.argv[2], sys.argv[3]

    header = """# ARTEX MCP 配置骨架（凭据与本机路径均为占位符）
#
# 用法：照下面每个 MCP，在「系统 MCP」页新建同名条目，填自己的凭据与新机路径。
# 用不到的整段删掉。
#
# 依赖提示：
#   github-mcp / censys-platform  填自己的 token
#   fofa                           填 FOFA_KEY + 邮箱；command 指向本机 uv.exe
#   redteam                        需本机有 .artex-mcp\\redteam-mcp 这套服务端
#   reverify                       需 python 装了 reverify 包
#   chrome-bridge                  需本机跑 Chrome 桥接扩展
#
"""

    out = [header]
    with open(infile, encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.rstrip("\n")
            if not line.strip():
                continue
            parts = line.split("|")
            if len(parts) < 5:
                continue
            name, transport, command, args, env = parts[0], parts[1], parts[2], parts[3], parts[4]
            out.append(f"=== {name} ({transport}) ===")
            if command:
                out.append(f"  command: {sanitize(command, userprofile)}")
            try:
                a = json.loads(args) if args else []
            except json.JSONDecodeError:
                a = []
            if a:
                out.append(f"  args: {sanitize(json.dumps(a, ensure_ascii=False), userprofile)}")
            try:
                e = json.loads(env) if env else {}
            except json.JSONDecodeError:
                e = {}
            if e:
                out.append(f"  env: {sanitize(json.dumps(e, ensure_ascii=False), userprofile)}")
            out.append("")

    with open(outfile, "w", encoding="utf-8", newline="\r\n") as f:
        f.write("\n".join(out))
    return 0


if __name__ == "__main__":
    sys.exit(main())
