# -*- coding: utf-8 -*-
"""从被删除的 session/http_shell_test.go 里抽出仍被引用的测试脚手架（phpMock + probeURL），
写到 session/phpmock_compat_test.go。只保留基建，不恢复任何 Test 函数。"""
import io
import re
import subprocess
import sys

REV = "8b03b8b^:session/http_shell_test.go"

# 块首行 -> 是否保留
KEEP_PREFIX = (
    "type phpMock struct",
    "func newPHPMock(",
    "func (m *phpMock) disable(",
    "func (m *phpMock) isDisabled(",
    "var (",
    "func markers(",
    "func (m *phpMock) ServeHTTP(",
    "func (m *phpMock) eval(",
    "func probeURL(",
)

raw = subprocess.check_output(["git", "show", REV], cwd=r"D:\ARTEX")
text = raw.decode("utf-8")

lines = text.splitlines()

# 顶层块切分：顶格的 func/type/var/const 起新块；顶格注释先缓存，归属下一个块。
blocks = []          # list[(decl_line, [lines])]
pending_comments = []
cur = None
for ln in lines:
    if re.match(r"^(func|type|var|const) ", ln):
        if cur is not None:
            blocks.append(cur)
        cur = [ln]
    elif ln.startswith("//") or ln.startswith("/*") or ln.startswith("*/"):
        if cur is None:
            pending_comments.append(ln)
            continue
        cur.append(ln)
    elif ln.strip() == "":
        if cur is not None:
            cur.append(ln)
        elif pending_comments:
            pending_comments.append(ln)
    else:
        if cur is None:
            # 顶层游离语句（不可能出现在这个文件里），忽略
            continue
        cur.append(ln)
if cur is not None:
    blocks.append(cur)

kept = []
kept_names = []
for blk in blocks:
    head = blk[0]
    if any(head.startswith(p) for p in KEEP_PREFIX):
        kept.append(blk)
        kept_names.append(head.split("{")[0].strip())

body = []
for blk in kept:
    # 去掉块尾多余空行
    b = blk[:]
    while b and b[-1].strip() == "":
        b.pop()
    body.extend(b)
    body.append("")

header = [
    "package session",
    "",
    "// phpmock_compat_test.go —— 测试脚手架（自动重建，勿手改）。",
    "//",
    "// 背景：提交 8b03b8b 删掉了重构前的 session/http_shell_test.go（918 行），",
    "// 但 phpMock / probeURL 这些「模拟 PHP 马」的基建仍被 bypass_test.go 与",
    "// http_shell_enc_test.go 引用，导致 session 包测试编译失败",
    "// （undefined: phpMock）。",
    "//",
    "// 本文件只从 git 历史恢复被引用的脚手架，不恢复任何 Test 函数；",
    "// fakeFS 及其 shell 解释器来自 fakeshell_test.go，此处不重复定义。",
    "// 来源：git show 8b03b8b^:session/http_shell_test.go",
    "",
    "import (",
    '\t"encoding/base64"',
    '\t"net/http"',
    '\t"net/http/httptest"',
    '\t"regexp"',
    '\t"sync"',
    '\t"testing"',
    ")",
    "",
]

out = header + body
dest = r"D:\ARTEX\session\phpmock_compat_test.go"
with io.open(dest, "w", encoding="utf-8", newline="\n") as f:
    f.write("\n".join(out).rstrip() + "\n")

print("wrote", dest, len(out), "lines")
print("kept blocks:")
for n in kept_names:
    print("  -", n)
