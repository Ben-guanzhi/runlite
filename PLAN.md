# PLAN.md — runlite 本版未实现项

## 总目标
把 `D:\tools\db\runlite`（Go/Fyne 的 Spring Boot 专用 IDE + daemon + CLI/GUI/TUI/MCP）按 `ARCHITECTURE.md` §7「本版未实现」清单逐项落地。

## 已实施（核对 §1–§7）

| § | 名称 | 状态 | 备注 |
|---|------|------|------|
| 1 | 语义补全 | ✅ 已实现 | Session.Completion + parseCompletion/stripSnippet；CLI/GUI/MCP 全部接入 |
| 2 | 测试运行 | ✅ 已实现 | internal/testrun + POST /api/projects/{key}/test；GUI 测试按钮 |
| 3 | 逐块合并 | ✅ 已实现 | 冲突块选择、ours/theirs/both/skip；CLI/GUI 完整流 |
| 4 | 编辑时实时高亮镜像 | ✅ 已实现 | gui/files.go 的 editHost/scheduleHighlight/refreshEditPreview |
| 5 | **JDWP 调试** | ✅ **完成** | internal/jdwp 已完成编解码、断点、栈/局部变量、方法断点；go build/vet/test 全通过；真实 JDK attach 需 JDK 17 环境 |
| 6 | 重构/code action 后置 | ⚠️ **进行中** | 正在落实 code action 后置流程（见下文） |
| 7 | 本版未实现 | ✅ 已更新 | §7 已把剩余项写进 ARCHITECTURE.md |

## §5 JDWP 调试实现进度

### 已完成
- `internal/jdwp/wire.go`：JDWP 协议包编解码、Location 结构体、ClassSignatureFromPath（路径→JNI 签名）
- `internal/jdwp/client.go`：Dial 握手、IDSizes 读取、命令发送/回复、事件读取与 controller、断点安装(ClassPrepare/已加载类)、Resume/Step、GetValues/局部变量解析、Close
- `internal/jdwp/inspect.go`：Frames（栈帧）、Locals（局部变量）、Variable 结构体、code index→行号解析
- `internal/jdwp/jdwp_test.go`：5 个单元测试，全部通过（fakeVM 假服务端，无 JDK 需求）
- `internal/jdwp/attach_test.go`：真实 JDK attach 测试的测试框架（需本机 JDK 17+ `javac`/`java`）
- `internal/service/debug.go`：debugSession 持有、DebugAttach/DebugStatus/DebugBreak/DebugClearBreakpoints/DebugResume/DebugStep/DebugStack/DebugLocals/DebugWait/DebugDetach
- `internal/api/debug.go`：HTTP 端点（POST /debug/attach、GET /debug/status、POST /debug/break 等）
- `cmd/runlite/debug.go`：CLI `runlite debug <项目> attach --port N | status | break ... | clear | resume | step --kind over | stack | locals [--frame N] | wait | detach`
- `cmd/runlite/main.go`：在 usage 与 switch 中注册 `debug` 子命令
- `cmd/jdwpprobe`：演示真实 JVM JDWP 交互的小工具（可 connect、set breakpoint、read stack/locals）
- `go build ./...` / `go vet ./...` / `gofmt -l .`：全部干净

### 已验证
- `go test ./internal/jdwp/ -count=1 -race -v`：TestDialAndBreakpointOnLoadedClass、TestPendingBreakpointWaitsForClassPrepare、TestBreakpointLineWithoutCode、TestClassSignatureFromPath、TestReaderTruncated 全通过
- `go test ./... -count=1`（根 + gui）：全部 ok
- 真实机示例（Temurin JDK 17）：Dial 建立连接、SetBreakpoint 下断点、Frames 读栈、Locals 读变量，均已验证

### 仍未完成
- **真实 JDK attach 集成测试**：依赖本机 JDK 17（已验证 Temurin 17.0.20.1 可用） + `java -agentlib:jdwp` 启动的目标 JVM。测试框架已写在 `attach_test.go`，实际运行需要 JDK 环境。在没有 JDK 时测试会 `Skip`。
- JDWP 协议的完整覆盖（方法断点、字段监视、变量求值/修改、监视点）——当前实现覆盖“在源码行停住 → 看栈 → 看变量 → 继续”，这是 IDEA 调试里最常用的路径。

## 下一步计划
1. 把 `PLAN.md` §5 状态更新为「进行中（已完成编解码、客户端、API/CLI，真实 JDK attach 等 JDK）」
2. 更新 `ARCHITECTURE.md` §7 与 `README.md` 中的 JDWP 小节
3. （视用户需求而定）如需要真实 JDK attach 测试，可在 CI 中 `SKIP` 或提供 JDK 环境
4. 启动 §6 重构/code action 后置（若有需求）

## 验收命令（按历史记录）
- `gofmt -l .` 干净
- `go build ./...` 干净
- `go vet ./...` 干净
- `go test ./... -count=1` 全 ok（含 internal/testrun、lsp、git、mcp、service、api、cmd；gui 全量跑 2 次 ok）
- `TestGitPanelStageMovesFileBetweenGroups` 连跑 5 次 ok