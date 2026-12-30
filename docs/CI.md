# CI 与发布

## 工作流

| 入口 | 触发及约束 |
|---|---|
| `ci.yml` | 合向 `main` 的 PR、手动运行、被主分支和 Release 调用。编译、模块整理差异、vet、短测 race、静态检查、门禁与发布脚本反例、actionlint、完整测试与覆盖率、文档构建、跨仓验收。非标签运行额外执行交叉编译矩阵。 |
| `deploy-docs.yml` | `main` 推送或手动触发。复用 CI；仅在 `main`、全部依赖通过且发布前核对仍为分支头时，把同次运行的 Pages 产物交给部署任务。 |
| `docs-gate.yml` | CI 调用或手动运行。先执行 `make docs`，再在 `docs/` 运行 `npm ci` 和 `npm run docs:build`，校验站点入口；仅调用方明确请求时上传。 |
| `integration.yml` | CI 调用或手动运行使用固定 Dashboard 提交；定时任务另检两仓主分支。 |
| `demo.yml` | 演示或对应工作流变动的 PR 和主分支推送、手动运行。检查独立 Go 模块、配置和 Compose 项目，在模拟设备上核对主路、备用和重启前落盘点回放。 |
| `release.yml` | `v*` 标签推送。核对来源 → 复用 CI → 发布包矩阵 → 校验产物与冷启动 → 上传受检包。 |
| `modernize.yml` | 定期或手动在 `main` 运行 `make fix`。测试通过后上传 Go 补丁，默认由维护者审核应用。 |
| `agent.yml` | 主分支推送、PR、手动运行。独立报告 AOCI 接入结果与漂移，不发布、不维护索引。 |

普通检查使用只读令牌。只有部署 job 申请 Pages 和 OIDC 写权限，只有发布 job 申请 Release 写权限。分支保护和 Pages 域名、证书由仓库设置控制，不由这些任务更改。

## 本地验证与跨仓兼容

Go 工具链跟随 `go.mod`；Node 环境跟随 Dashboard 的 `.nvmrc`。门禁细节见 `docs/gates.md`。

```bash
make gates
go build ./... && go mod tidy -diff
bash .github/scripts/test-release.sh && go test ./.github/scripts/release
(cd docs && npm ci && npm run docs:build)
(cd ../CoreC-Dashboard && npm ci)
make integration
```

`make integration` 也接受 `COREC_DASHBOARD_DIR` 指向指定检出。它打印两仓 HEAD，检查 MCP 清单、工具契约及摘要，运行真实断网和重启回放测试，把临时响应交给 Dashboard 的 Vitest，最后检查结果报告。除脚本明确列出的只支持交付验收的固定对照提交外，还要求单笔与批量写入混合审计、同名测点的 REST 快照、实时流和移除后的快照通过对应界面与数据契约测试。仅验证交付时会在摘要中明确标出。检出、响应或必需用例缺失、跳过和失败都会阻断。仅 `make parity` 在没有指定同级仓库时允许跳过。对照端升级时，审查并更新工作流中的固定提交，使用运行摘要里的两仓提交在干净检出上复现；定时检查不改变固定基线。

## 发布与安装验收

标签格式为 `vX.Y.Z`，解析后的提交必须与事件、检出一致且可从 `origin/main` 到达。去掉 `v` 后同时注入 `main.version` 与 `hub/route.Version`。未注入时均为 `dev`。外层包名标明平台；内部可执行文件为 `corec` 或 `corec.exe`。假设工作目录是仓库根，Linux amd64 主机可在不创建标签或发布的情况下验证：

```bash
set -eu
out=$(mktemp -d)
tag=v0.0.0
go run ./.github/scripts/release build "$tag" "$out"
(cd "$out" && sha256sum ./*.tar.gz ./*.zip > checksums.txt)
go run ./.github/scripts/release verify "$tag" "$out"
```

验证器检查 Linux、macOS、Windows 的 amd64 / arm64 以及 Linux ARMv7 包集合、平台、内容和校验清单。在回环端口启动最终 Linux amd64 包内程序，校验 `-version`、`/version`、健康探针、带认证访问及退出。其他平台不在此处运行。发布任务只下载经过校验的汇总产物并复核 SHA-256。校验清单不等同于签名。安装见 `docs/guide/installation.md`。

## Agent 和机器人更新

把 `scripts/agent.mjs` 要求的 AOCI 可执行文件加入 PATH，或将 `AOCI_BIN` 设为绝对路径。运行 `make agent-doctor` 核对 Git 根、CLI、仓库配置和独立的 MCP stdio 握手、工具发现。`node scripts/agent.mjs config` 输出当前检出的 MCP 片段，合并到本机 `.pi/mcp.json` 的 `mcpServers`，不要覆盖已有服务或提交本机路径。重新连接后在实际 Agent 会话确认工具可见；独立探测不代表宿主已连接。

按 `AGENTS.md` 建立上下文。源码、测试和文档稳定后由 Agent 使用当前 Guide 完成语义维护，`make agent-check` 可单独检查漂移。CI 校验下载归档摘要，区分接入失败和检查失败，摘要中 `skipped` 不代表一致。CI 不生成认知、不替机器人提交语义。Dependabot 变更同样需在最终源码上复核索引。

若组织和仓库均允许 Actions 创建 PR，可显式设置仓库变量 `MODERNIZE_CREATE_PR=true`。此时只有提案任务申请写权限，使用基于源提交的分支，不强推，并手动触发 CI 和 Agent 检查。已有分支与补丁不一致则停止，由维护者处理。关闭该选项时下载补丁，在对应干净检出中审核、`git apply`、验证并完成索引维护后提交。
