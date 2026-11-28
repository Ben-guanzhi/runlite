# runlite 架构：一个只服务 Spring Boot 的 IDE 内核

这份文档描述重构后的分层。核心判断只有一句：**IDE 的价值在"对代码的理解"，
运行/日志/VCS 只是它的外围**。所以 `internal/ide` 是新的应用层，CLI / GUI / TUI / MCP
都只是它的客户端；git、进程、检测退到"适配器"的位置。

```
┌──────────────────────────────────────────────────────────────────────┐
│ 客户端：runlite-gui（Fyne）· runlite（CLI）· runlite-tui · MCP / Agent │
└───────────────────────────┬──────────────────────────────────────────┘
                            │ 本机 HTTP（token + 拒绝浏览器 Origin）
┌───────────────────────────▼──────────────────────────────────────────┐
│ internal/api            daemon 的 HTTP 面（唯一事实源）                │
│ internal/service        门面：解析项目 key、组合适配器、缓存失效         │
└──────┬──────────────────────┬───────────────────────┬────────────────┘
       │                      │                       │
┌──────▼─────────┐   ┌────────▼────────┐   ┌──────────▼──────────────┐
│ internal/ide   │   │ internal/proc   │   │ internal/git            │
│ 应用层          │   │ 启停 / 日志 / 就绪│   │ 工作区 / 历史 / 图       │
│ · Spring 模型   │   └────────┬────────┘   └──────────┬──────────────┘
│ · 补全          │            │                       │
│ · 诊断          │   ┌────────▼────────┐   ┌──────────▼──────────────┐
│ · 变更列表      │   │ internal/detect │   │ internal/effects        │
└──────┬─────────┘   │ Spring Boot 识别 │   │ 可撤回文件效果           │
       │             └────────┬────────┘   └──────────┬──────────────┘
       │                      │                       │
┌──────▼──────────────────────▼───────────────────────▼────────────────┐
│ 基础设施：project 注册表 · config（~/.runlite）· logs · netx · fsutil │
└──────────────────────────────────────────────────────────────────────┘
```

## 1. 为什么把 `internal/ide` 单独抽出来

重构前，GUI 的文件面板只做"读文本 + 高亮"，Git 面板直接调 `/git/*`，
没有任何地方知道"这个工程有哪些端点、哪些 Bean、`server.port` 配在哪"。
这正是它和 IDEA 的差距所在：**没有语义快照，所有智能都无从谈起**。

新的 `internal/ide` 提供三样东西，且都不依赖编辑器控件：

| 能力 | 数据来源 | 客户端 |
| --- | --- | --- |
| Spring 语义模型 | `src/main/java` 扫描 + `application*.yml/properties` + `pom.xml`/`build.gradle` | `GET /ide/model`，GUI Spring 面板、`runlite ide`、MCP `spring_model` |
| 补全 | 模型 + 内置 Boot 配置键目录 + starter 清单 | `POST /ide/complete`，编辑器 `Ctrl+Space`、MCP `spring_complete` |
| 诊断 | 模型的结构性检查 | `GET /ide/check`，GUI 诊断页、`runlite ide check`、MCP `spring_check` |
| Java 语义 | jdtls（本机 LSP 服务）+ `internal/lsp` 客户端 | `POST /ide/definition|references|hover|java/complete`、`GET /ide/java/status`，GUI `F12`/`Ctrl+Space`、`runlite ide ...`、MCP `java_definition` / `java_hover` |
| 测试运行 | `internal/testrun` 解析 surefire/Gradle JUnit XML | `POST /test`，GUI「测试」、`runlite test`、MCP `test_project` |

模型是**按文件签名缓存**的：扫描器先收集候选文件（java / application* /
pom / gradle），用 `路径+大小+mtime` 算签名；签名不变直接命中，变了才重建。
所以保存文件后下一次请求就会看到新结果，客户端不需要发"失效"通知。

## 2. 扫描器：为什么是正则 + 深度计数，而不是语法树

`internal/ide/java.go` 是一个**行级扫描器**：跟踪花括号深度、收集注解、
识别类型/方法/字段声明。它不做类型解析，也不建 PSI。

- 好处：零依赖、可单测、扫描几千个文件是毫秒级，CLI 也不被拖进 Java 生态。
- 代价（README 的"差异"里逐条写着）：
  - 跨行注解参数只取首行（`@RequestMapping(\n value="/x")` 解析不到）；
  - `@GetMapping(PATH_CONST)` 这类常量引用无法还原成字面路径；
  - 泛型方法、lambda 里的调用可能被当成方法声明（已被 `=`/控制关键字过滤掉大部分）。

这是一次**明确的工程取舍**：扫描器的定位是"面板数据足够准"，不是"编译器"。
需要类型系统的查询（定义/引用/悬停/诊断）交给 jdtls，走 §7 的 LSP 客户端，
两者互不替代——扫描器给面板，jdtls 给光标。

## 3. 分层边界

| 层 | 只允许做什么 | 不允许做什么 |
| --- | --- | --- |
| `internal/ide` | 只读源码/配置，产出纯数据结构 | 启动进程、执行 git、写用户仓库（changelist 写 `~/.runlite/changelists/`） |
| `internal/lsp` | 说 LSP：分帧、请求/通知、拉起与关闭 jdtls | 知道 Spring、项目注册表、HTTP |
| `internal/testrun` | 只解析 JUnit XML 报告 | 启动构建、决定测试框架 |
| `internal/git` 的 `merge3.go` | 切冲突块、按块重写文本 | 决定用户在 IDE 里点哪个按钮 |
| `internal/service` | 把 key 解析成目录，组合 ide/git/proc，做缓存 | 解析源码、拼 JSON |
| `internal/api` | HTTP 契约、参数校验、错误码 | 业务规则 |
| `cmd/runlite` / `gui` / `tui` | 展示与交互 | 自己保存任何事实（daemon 是唯一事实源） |

变更列表（changelist）放在 IDE 层而不是 git 层，是因为它是**工作模型**：
一组文件属于"这次要提交的东西"，和 git 的暂存区不是一回事。它持久化在
daemon 主目录 `changelists/<projectID>.json`，绝不往用户仓库写 `.runlite/`。

## 4. Git：IDEA 工具窗口的数据模型

`internal/git` 保持"一条动作 = 一条 git 命令"的口径，新增两块：

- `Graph()`：用 `git log --pretty=%H%x1f%P...` 拿到父提交，再按"新 → 旧"分配 lane。
  合并时如果父提交已经在别的 lane 上，当前 lane 直接并回去，不留下永远等不到提交的空线。
  GUI 的"提交图…"、CLI `git graph`、MCP `git_graph` 共用这一份。
- `Workspace.Operation`：merge / rebase / cherry-pick / revert 进行中的状态，
  GUI 标题区据此显示"变基进行中"并提供中止。

冲突解决有两条路：整文件 ours/theirs（`git resolve`），或**逐块**合并
（`git/merge3.go`：切冲突标记、按块 ours/theirs/both/skip 重写，全部解决后自动
`git add`）。逐块版对应 IDEA 的 Merge 窗口的选择语义，只是没有三栏可视化。

## 5. 客户端如何消费

- **GUI**：新增 `Spring` 标签页（端点 / Bean / 配置属性 / 配置键 / 诊断），
  选中一行打开对应文件；编辑器 `Ctrl+Space` 弹补全候选，只替换光标前那个词；
  预览里点位置按 `F12` 跳转定义（jdtls），`Ctrl+Alt+J` 看语言服务状态。
- **CLI**：`runlite ide <项目> [show|endpoints|beans|config|check|symbols|complete|definition|references|hover|diagnostics|lsp]`，
  `runlite changelist ...`，`runlite git <项目> graph`。
- **MCP**：`spring_model` / `spring_check` / `spring_complete` / `java_definition` / `java_hover` /
  `git_graph`，让 Agent 不必读整个仓库就能知道"有哪些端点、配置键写在哪、哪条映射重复了、
  这个符号定义在哪"。
- **TUI**：仍只做启停与日志；IDE 能力通过 CLI/MCP 使用（TUI 的定位没有扩大）。

## 6. Java 语义：jdtls 接在哪一层

`internal/lsp` 是一个**只做 LSP 的包**：Content-Length 分帧、请求/通知、诊断缓存、
拉起/关闭 jdtls。它不知道 Spring、不知道项目注册表；jdtls 的路径（`RUNLITE_JDTLS`、
`toolPaths.jdtls`、`PATH`）也只在这里解析。

会话由 `internal/service/javalang.go` 管：每个工程一个进程，懒启动，索引缓存在
`~/.runlite/lsp/<项目 id>/`，daemon `Close` 时一起关。三个非显然的选择：

- **一个工程一个进程**：jdtls 的导入状态属于工作区，共享进程会把两个工程的依赖
  混在一张索引里；按工程隔离也让“切项目”不需要等重新导入。
- **请求等 `ServiceReady`，但不等到底**：`language/status` 报告导入完成后才发定义请求；
  首次导入可能几十秒，超时后照发——jdtls 返回空结果时上层能诚实地说“没找到”，
  比一直转圈好。
- **位置换算在这一层做**：LSP 的列是 UTF-16 code unit，客户端给的是 rune 列；
  `utf16Column` 把两者对齐，返回位置再过滤到工程内（JDK 源码与 jar 不跳）。

进程与协议都在 daemon 里：GUI/CLI/MCP 只发 HTTP，因此不会各自拉起一份 jdtls，
也不会出现“GUI 能跳、CLI 不能跳”的分裂。

## 7. 未来的接缝

已落地（规划与状态见 [PLAN.md](PLAN.md)）：jdtls 语义补全、测试运行、3-way 逐块合并、
编辑时实时高亮镜像。剩下的是：

| 方向 | 落点 |
| --- | --- |
| 重构 / code action | 在 §6 的 LSP 客户端上加 `textDocument/codeAction` + `workspace/applyEdit`，编辑落地走 `internal/effects` 以便撤回 |
| 单一控件的高亮编辑 | 现在是 `Entry` + 只读高亮镜像；合并成一个控件要替换 Fyne `Entry`，或换 webview + Monaco |
| 调试（JDWP） | 新 `internal/jdwp`：握手、断点、单步、栈与局部变量；GUI 调试窗口与断点红点在其后（设计见 PLAN.md §5） |
