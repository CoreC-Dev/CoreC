# 门禁清单（Gates）

> 每项门禁：检查名 · 触发时机 · 失败含义 · 修复指引 · 本地复现命令。
> G1–G8、G11–G12 可通过 `make gates` 一条命令本地复现；G9（版本一致性）与 G10（交叉编译矩阵）在 CI 中触发（见 `docs/CI.md`）。
> 注：G11 在命令行上带 `--skip-if-missing`；CI 会 clone Dashboard 并设 `COREC_DASHBOARD_DIR` 强制比对，仅当同级 `CoreC-Dashboard` 检出不存在且未显式指定目录时**跳过并打印 ⏭️**，而不是静默通过；指定了却读不到文件，一律 exit 2 失败。

## 门禁总览

| # | 检查名 | 不变量 | 触发时机 | 本地命令 |
|---|--------|--------|---------|---------|
| G1 | `go vet` | 静态分析 | CI / pre-commit | `make vet` |
| G2 | `golangci-lint` | bodyclose/errcheck/gocritic/gocyclo/govet/ineffassign/misspell/nilerr/nilnil/revive/staticcheck/unused | CI / pre-commit | `make lint` |
| G3 | 架构结构测试 | 依赖方向与允许的边 | CI / pre-commit | `make arch` |
| G4 | 文件大小上限 | ≤600 行 | CI / pre-commit | `make taste` |
| G5 | 结构化日志 | 禁止 fmt.Println/Printf | CI / pre-commit | `make taste` |
| G6 | 文档校验 | 死链/必填节/孤儿/包注释 | CI / pre-commit | `make docs` |
| G7 | 单元测试 | 全量 -short -race | CI | `make test` |
| G8 | 覆盖率门禁 | 整体 ≥75% + 按包下限 | CI (push/PR) | `make cover-gate` |
| G9 | 版本一致性 | tag == ldflags 注入点 | CI (tag push) | 见下方 |
| G10 | 交叉编译 | linux/darwin/windows × amd64/arm64(+armv7) | CI (push/PR) | 见下方 |
| G11 | 工具面一致性 | Dashboard AI 助手的工具名与读写分类与本仓 `corec-mcp` 一致 | CI / pre-commit | `make parity` |
| G12 | 代码现代化 | 工作树是 `go fix` 不动点（无可再应用的现代化修复） | CI / release / pre-commit | `make fix-check` |

## 各门禁详情

### G1: go vet
- **失败含义**：代码有静态分析可疑问题（不可达代码、错误格式串、锁复制等）
- **修复指引**：`go vet ./...` 输出会指出文件:行号和问题类型，按提示修复
- **豁免**：无（vet 发现的问题必须修复）

### G2: golangci-lint
- **失败含义**：未检查错误返回值 / 高圈复杂度 / 命名问题 / 拼写错误 / nil 处理等（启用集见 `.golangci.yml`：bodyclose/errcheck/gocritic/gocyclo/govet/ineffassign/misspell/nilerr/nilnil/revive/staticcheck/unused）
- **修复指引**：lint 输出含 linter 名 + 文件:行号 + 问题描述。按 linter 类型修复：
  - `errcheck`：检查被忽略的错误返回值
  - `gocyclo`：函数圈复杂度 >20，拆分为更小函数（cmd/corec 因 wiring 特性被豁免）
  - `revive`：风格规则（exported 命名已关闭，见 `.golangci.yml` exclusions）
  - `staticcheck`：静态分析（SA/SU/ST 类问题）
- **钉版**：`GOLANGCI_VERSION ?= v2.15.0` 定义于 Makefile（唯一版本源），`make lint` 缺失时自装该版本，与 CI 完全一致
- **豁免**：`//nolint:linter名 // 原因` — 须附原因，见下方豁免机制

### G3: 架构结构测试
- **失败含义**：包的 import 违反 `archtest/arch_test.go` 中 `allowedDeps` 的允许边表（与 ARCHITECTURE.md 的分层规则对应），或命中跨域禁止边（driver 之间互不依赖、transport/mqtt ↔ transport/httppush 互不依赖）。未在表中登记的新包默认拒绝一切内部依赖（default-deny），新包必须显式归类
- **修复指引**：错误信息格式：`ARCH VIOLATION: X imports Y (not in allowed dependencies)` / `(cross-domain forbidden)` + `Fix: ...`
- **测试位置**：`archtest/arch_test.go`
- **豁免**：无（架构违规必须修复，或更新 archtest 允许边表并经人工评审）

### G4: 文件大小上限
- **失败含义**：.go 文件超过 600 行且未在 `exemptedFiles` 中登记（豁免条目还须在 `exemptedFileCaps` 钉上限：超过钉死的行数同样失败）
- **修复指引**：按职责拆分为更小文件。若暂不能拆，在 `tastetest/taste_test.go` 的 `exemptedFiles` 中添加条目并附具体理由
- **测试位置**：`tastetest/taste_test.go::TestFileSizeLimit`

### G5: 结构化日志
- **失败含义**：生产代码中使用 `fmt.Println` 或 `fmt.Printf`（跳过：测试文件、demo/、cmd/corec/、log/、archtest/、tastetest/、vendor）
- **修复指引**：改用结构化日志：`slog.Info("msg", "key", val)`（引擎/驱动等生产代码的实际写法），或 log 包的 printf 风格 `log.Infoln("msg %v", val)`；勿用 `fmt.Printf("msg %v\n", val)`
- **测试位置**：`tastetest/taste_test.go::TestStructuredLogging`
- **豁免**：无

### G6: 文档校验
- **失败含义**：死链 / 缺必填节 / 孤儿文档 / 缺包注释
- **修复指引**：`scripts/check-docs.sh` 输出具体问题和文件。按提示修复链接/补充章节/添加引用
- **豁免**：孤儿文档为警告（不阻断）；其余为错误（阻断）

### G7: 单元测试
- **失败含义**：测试失败或 race 检测发现数据竞争
- **修复指引**：`go test -race -short ./... -run <失败测试名>` 定位并修复
- **本地命令**：`make test`（= `go test -race -short -timeout 120s ./...`，race 经 Makefile `GOFLAGS` 注入；`make test-all` 为不带 `-short` 的全量长测）
- **豁免**：`t.Skip()` 须附原因

### G8: 覆盖率门禁
- **失败含义**：整体覆盖率低于 75%，或任一登记包低于其按包下限（`scripts/check-coverage.sh`：core 95 / hub 90 / hub/route 85 / config 80 / rule 80 / engine 75 / **cmd/corec 85 / cmd/corec-mcp 65** …——完整表以脚本的 `threshold_for` 为准，这里只是摘录）
- **修复指引**：`go test -cover -coverprofile=cover.out ./... && go tool cover -func=cover.out` 找出低覆盖包，补充测试
- **本地命令**：`make cover-gate`（判定，与 CI 同一脚本）；`make cover` 仅生成报告不做判定
- **豁免**：无

### G9: 版本一致性
- **失败含义**：git tag 不符合 semver，或以 tag ldflags 构建出的二进制 `-version` 输出与 tag 不符
- **触发**：tag push 时的 `release.yml` version-check job——真实行为断言：以 tag ldflags 注入两处版本声明点构建后，`./corec -version` 必须等于 tag（tag 前缀 v 由脚本剥去）
- **修复指引**：确保 tag 格式为 `vX.Y.Z`；检查 `cmd/corec/main.go` 的 `version` 变量与 `hub/route/server.go` 的 `Version` 注入点未被重命名
- **豁免**：无

### G10: 交叉编译
- **失败含义**：某平台编译失败（CI build-check 矩阵：linux/amd64、linux/arm64、linux/armv7、darwin/amd64、darwin/arm64、windows/amd64、windows/arm64，与 release 矩阵一致）
- **本地复现**：`GOOS=<平台> GOARCH=<架构> CGO_ENABLED=0 go build ./cmd/corec` 逐平台验证（`make build` 仅构建本机平台，不覆盖矩阵）
- **豁免**：无

## 豁免机制

### golangci-lint 豁免
```go
//nolint:gocyclo // <reason>
func (b *Batcher) runTask(...) {
```

**规则**：
- 每个 `//nolint` 必须附 `// 原因` 注释
- 原因须为具体理由
- 触发豁免的问题修复后，对应的 nolint 应被移除

### 文件大小豁免
在 `tastetest/taste_test.go` 的 `exemptedFiles` map 中登记（同时在 `exemptedFileCaps` 钉上限）：
```go
"path/to/file.go": "N lines over the cap, <reason>",
```
**规则**：`exemptedFileCaps` 中的行数上限一旦被超过即失败（豁免不允许无声增长）。

### 测试跳过豁免
```go
func TestSomething(t *testing.T) {
    t.Skip("requires OPC UA simulation server")
```
**规则**：每个 `t.Skip` 须附具体原因。

## G11: 工具面一致性（tools parity）
- **失败含义**：`cmd/corec-mcp` 与 Dashboard 的 vendored 工具契约存在名称、参数 schema、标题、描述、读写分类、危险等级或 REST 映射差异。
- **修复指引**：先改 `cmd/corec-mcp/tools.go` 中的工具定义与契约元数据，运行 `go test ./cmd/corec-mcp -run TestToolsManifest -update` 生成 `tools_manifest.json`，再同步到 Dashboard 的 `src/features/assistant/tools.contract.json`；两边在同一变更中校验。
- **检查方式**：`scripts/check-tools-parity.mjs` 结构比较工具字段，并校验两边的 canonical `contract_sha256` 与 `contract_version`。
- `class` 与兼容字段 `write` 必须一致；写工具仅在 `-allow-write` 启用时向 MCP 客户端公开。所有不匹配均失败，不提供运行时豁免。
- **何时可跳过**：仅当同级 `CoreC-Dashboard` 检出不存在。`make parity` 已带 `--skip-if-missing`，跳过时输出 `⏭️` 并说明原因，不会伪装成通过。手动跑脚本不加该 flag 时，缺输入退出码为 `2`（与"发现漂移"的 `1` 区分），这样"我看不到"不会被误读成"它没问题"。

## G12: 代码现代化（go fix 不动点）
- **失败含义**：`go fix -diff ./...` 仍有可应用的修复——代码落后于当前 Go 工具链的现代化写法（如 `maps.Copy`、`slices.Sort`、`strings.Cut`、`min/max`、`wg.Go`、`for range n`、`t.Context()` 等）
- **触发**：`ci.yml` test job、`release.yml` test job、`make gates`、pre-commit hook；另有 `modernize.yml` 每周定期应用新的可修复项并开 PR（见 `docs/CI.md`）
- **修复指引**：运行 `make fix`（把 `go fix ./...` 应用到不动点并 gofmt——单轮产物可能触发下一轮修复），审查 diff 后随代码一并提交；若 fix 产物触发更严格的 lint 规则（gocritic/staticcheck），按 lint 指引调整写法但保留现代化语义
- **豁免**：无（行为变更类修复由工具自行拒绝，如 omitzero 替代 omitempty）
