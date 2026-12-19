# ARTEX 0.4.12 源码快照

本仓库为 ARTEX 0.4.12 的 Go + Next.js 源码快照，许可证为 AGPL-3.0。

## 未纳入 Git 的运行期资源

以下目录体积较大或包含二进制工具与知识库数据，已通过 `.gitignore` 排除，但仍保留在本地原始解压目录中：

| 目录 | 约体积 | 内容 |
|---|---:|---|
| `data/` | 1.4 GB | `data/tools/` 随包工具链、Windows/Linux 可执行文件、内置 Python、代理内核等 |
| `redteam/` | 795 MB | `knowledge.db`（约 430 MB）、POC 语料、`kb-tgsec` |
| `skills/` | 154 MB | 技能文档与相关附件 |
| `nuclei-templates/` | 82 MB | Nuclei 模板 |

`server/webui/dist/` 是本地生成的前端静态资源目录，已从 Git 排除。首次拉取源码后，内嵌前端前需要先生成该目录。

## 构建

需要 Go 1.26.10+（项目 `go.mod` 要求）；重新构建前端需要 Node 20+。

```bash
# 仅重编后端（本地已生成前端静态资源时适用）
CGO_ENABLED=0 go build -tags embedui -trimpath \
  -ldflags "-s -w -X main.version=0.4.12" \
  -o artex ./cmd/artex

# 首次构建或修改前端后重新构建
cd web && npm ci && npm run build:static
cd .. && rm -rf server/webui/dist && cp -r web/out server/webui/dist
CGO_ENABLED=0 go build -tags embedui -trimpath \
  -ldflags "-s -w -X main.version=0.4.12" \
  -o artex ./cmd/artex
```

## 授权说明

本快照为原版源码，包含授权校验逻辑。免授权改动文件在相邻的 `ARTEX-0.4.12-免授权/源码改动/` 目录中，未包含在本仓库内。
