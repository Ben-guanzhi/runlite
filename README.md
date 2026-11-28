# runlite

只做 Spring Boot 的本地开发编辑器：**写代码、跑起来、看日志、做 Git**。
一个常驻 daemon 作为唯一事实源，CLI、GUI、MCP 都只是它的客户端。

界面与工作流参照 [IntelliJ IDEA](https://www.jetbrains.com/idea/)（Git 工具窗口、
Commit/Update 快捷键、IDEA 风格的键位），定位参照
[l0ng-ai/openidea](https://github.com/l0ng-ai/openidea)：用 Go + Fyne 把 IDEA 那套
"工具窗口 + 键位 + 搜索一切"的习惯搬到本机，而不是复刻一个通用 IDE。
功能上承接 [lq0910/jrunner](https://github.com/lq0910/jrunner) 的项目管理视角，
并保留 runlite 原有的 daemon/CLI 设计。

![GUI 概览](docs/gui.png)

## 只支持 Spring Boot

这是本工具最明确的边界：**只接受 Spring Boot 工程**。

| 目录形态 | 结果 |
| --- | --- |
| Maven，有 `spring-boot-starter-parent` / `spring-boot-maven-plugin` | 接受 |
| Maven reactor，父 pom 只在远端、启动模块里有 `@SpringBootApplication` | 接受（自动定位启动模块） |
| Gradle，应用了 `org.springframework.boot` 插件（根或某个子模块） | 接受 |
| 已打好的 Spring Boot 可执行 jar（MANIFEST 里有 Boot Launcher / `Start-Class`） | 接受 |
| 纯 Java（无 Boot 插件、无启动类） | **拒绝**，并说明缺什么 |
| Node / 前端（只有 `package.json`） | **拒绝**，并说明这是 Node 工程 |

宁可在添加时明确拒绝，也不收下一个"注册成功但永远起不来"的工程。

## 为什么是 daemon

CLI 敲完就退出、GUI 关掉，项目还要继续跑；第二天从另一个入口打开，看到的必须是同一份状态。
所以所有动作都落到 `~/.runlite` 下的 daemon：

```
~/.runlite/
├── projects.json    # 注册表：项目、启动配置、模块、profile、JDK 要求
├── settings.json    # toolPaths / startTimeout / stopGrace / ringSize
├── daemon.json      # 端口 + token（CLI/GUI/MCP 靠它找 daemon）
└── runs/            # 每次运行的 meta 与日志文件
```

GUI 里不保存任何项目事实，每一行都是从 `/api` 读回来再拼的；
Git 面板同理，每次动作成功后重新拉一次状态。

## 快速开始

```powershell
.\build.ps1                  # CLI -> dist\runlite-<ver>-windows-amd64.zip
.\build.ps1 -GUI             # 另加 Fyne 桌面包（需要 gcc/CGO）
.\build.ps1 -TUI             # 另加 Bubbletea 终端包（纯 Go，无需 CGO）
.\build.ps1 -GUI -TUI -Verify # 再加：干净 PATH 下的 CLI 端到端验证 + GUI/TUI 真启动验证
```

三种客户端共用同一个 daemon：`runlite`（命令行）、`runlite-gui`（桌面）、`runlite-tui`（终端）。
双击 `dist\runlite-gui-<ver>-windows-amd64\runlite-gui.exe` 即可。
daemon 没在跑时，GUI/TUI 会用同目录的 `runlite.exe` 自动把它拉起来——不需要先开终端。

## GUI 能做什么

界面按 IDEA 的工具窗口组织：左侧项目与模块，右侧 `概览 / 文件 / Git / Spring` 四个标签页，
底部日志控制台。分层见 [ARCHITECTURE.md](ARCHITECTURE.md)。

- **项目与模块**：左侧项目列表 + 当前项目的子模块列表（Gradle `include` / Maven `<modules>`）。
- **详情面板**：目录、类型、全部启动配置、检测提醒、Git 分支与未提交改动、最近一次运行。
- **启动配置与 Profile**：下拉切配置（bootRun / `-pl` spring-boot:run / direct-main / java -jar / 打包），
  下拉切 Spring Profile（`application-*.yml` 提取，`dev` 排前），切换即写回 `projects.json`。
- **日志控制台**：按级别过滤（全部 / 仅错误 / 错误+警告 / INFO 及以上）、文本搜索、跟随滚动、清空；
  ERROR/WARN 行着色；运行失败时顶部置顶 `Caused by:` / `APPLICATION FAILED TO START` 摘要。
- **文件树 + 预览/编辑**：懒加载目录；预览带行号与语法高亮（YAML/Properties/XML/JSON/Java/Kotlin/Gradle/SQL/MD/Shell），
  点「编辑」切成纯文本多行编辑，`Ctrl+S` 保存并写回项目目录（越界路径由 daemon 拒绝）。
- **撤回 / 重做**：文件面板的「撤回」按 LIFO 退掉最近一次保存/删除，「重做」把最近撤回的效果再放回来
  （见下文"可撤回效果"）；daemon 侧记账，跨 GUI/CLI 一致。「批量撤回」按编号列表一次撤多条，
  「导出」把效果栈与备份打包成 zip，「导入」把归档装进指定的目标项目（目标已有效果时先确认再覆盖）。
- **Spring 面板**：端点（含类级 `@RequestMapping` 前缀）、Bean、`@ConfigurationProperties`、
  配置键、静态诊断；选中一行打开对应文件并滚到该行（目标行上方留 3 行上下文）。
  数据来自 daemon 的 `/ide/model`，和 CLI、MCP 是同一份快照。
- **补全**（`Ctrl+Space`）：Java 文件先问 jdtls（方法/字段/局部变量），拿不到再回落到
  静态候选（注解、工程内类型、`application` 配置键、pom starter）；只替换光标前那个词。
- **测试运行**：概览工具条的「测试」按钮用项目自己的 `mvn test` / `gradlew test` 跑一遍，
  解析 JUnit XML 报告并把失败用例与原因列出来；界面不阻塞，测试期间该项目不能同时启动服务。
- **编辑时实时高亮**：编辑模式下方多一块只读高亮镜像（防抖 250ms），边改边看语法着色。
- **Java 语义**（jdtls）：预览里点一下位置按 `F12`（编辑模式用光标）跳到定义，`Ctrl+Alt+J`
  查看语言服务是否安装、是否导入完成。语义来自本机的 Eclipse JDT Language Server，见下文。
- **Git 工具窗口**（`Alt+9`，见下一节）：IDEA 的分组改动 + diff + 提交/推送/更新/分支/贮藏/历史/提交图/变更列表。
- **打包**：有 jib 插件执行 `jib` / `jib:build` 推镜像，否则 `package` / `build`；一次性任务，退出码 0 即成功。
- **重新检测**：把升级前注册的项目补回模块、Profile、JDK 要求与新配置，同时保留用户改过的端口/Profile/名称。
- **主题**：跟随系统 / 浅色 / 深色，选择记住。
- **设置**：java/mvn/gradle 等工具路径、启动超时、停止宽限、日志缓冲行数（写 `settings.json`）。

## Git：对齐 IDEA

Git 面板的形状、动作与键位都照 IDEA 的 Git 工具窗口来，不是一个"能切分支"的下拉框。

**布局**

```
┌ 刷新 · 暂存 · 取消暂存 · 回滚 · 提交 · 推送 · 更新 · 分支 · 贮藏 · 历史 ┐
│ main → origin/main  ↑1 ↓0                                               │
├──────────────────────────────────────────────────────────────────────────┤
│ 已暂存 (2)                                                               │
│   M  src/main/java/com/example/DemoApplication.java                      │
│ 未暂存 (3)                                                               │
│   M  src/main/resources/application.yml                                  │
│   ?  notes.txt                                                           │
├──────────────────────────────────────────────────────────────────────────┤
│ diff（选中行后显示）                                                      │
└──────────────────────────────────────────────────────────────────────────┘
```

**分组**：同一个文件同时改了索引和工作区时会出现两行（IDEA 也是这么分的）。
状态字母沿用 IDEA 的写法：`M` 修改、`A` 新增、`D` 删除、`R` 重命名、`C` 复制、`?` 未跟踪、`!` 冲突。
冲突排在最前；有冲突时提交按钮禁用，并在状态条说明原因。

**键位**（IDEA 默认 keymap）

| 快捷键 | 动作 | 对应 IDEA |
| --- | --- | --- |
| `Ctrl+K` | 打开提交窗口 | Commit Changes |
| `Ctrl+Shift+K` | 推送 | Push |
| `Ctrl+T` | 更新项目（可选变基） | Update Project |
| `Alt+9` | 切到 Git 工具窗口 | Git 工具窗口 |
| `Ctrl+S` | 保存当前文件 | Save All 的单文件版 |

**冲突**：可以整文件「采用我方 / 采用对方」，也可以「逐块选择…」——一次一块，
选 ours / theirs / 两者都保留 / 保留标记；全部块解决后自动 `git add`。CLI 对应
`git <项目> conflicts <文件>` 与 `resolve-blocks --blocks ours,theirs,...`。

**提交窗口**：列出全部改动并给复选框，已暂存的默认勾上；提交前会把勾选项 `add` 一遍，
所以不必先在别处手动暂存。信息为空会被拒绝（不会去打开一个看不见的编辑器）。
另有「修订上一次提交（Amend）」。

**其它动作**

- **回滚**（Rollback）：已跟踪文件走 `git restore`，未跟踪文件走 `git clean -f`；只动显式选中的路径，
  绝不批量清理，点之前先弹确认。
- **更新**：合并式 `git pull` 或变基式 `git pull --rebase`，由复选框决定。
- **贮藏**：`stash push -u` / `apply` / `pop` / `drop`，列出 `stash@{n}` 与说明。
- **分支**：新建并切换、切换、删除（未合并会失败并原样返回 git 的报错）、合并到当前。
- **历史**：最近 200 条提交，选中一条可看详情（改了哪些文件 + diff）、拣选、回退、重置、检出。

**"更多…"菜单**（IDEA 里不在主工具条上的动作）

- **变基**（Rebase Current onto Selected）与**中止**：merge / rebase / cherry-pick / revert 进行中时，
  标题区显示"合并/变基/拣选/回退进行中"，可一键 `--abort` 回到操作前。
- **拣选 / 回退 / 重置**：`cherry-pick`、`revert --no-edit`、`reset --soft|mixed|hard`（hard 先确认）。
- **重命名分支**、**检出提交**（游离 HEAD）、**检出远端分支**（`checkout -t` 建跟踪分支）。
- **标签**：列表 / 新建（附注或轻量）/ 删除 / 推送单个或全部。
- **远端**：列表 / 添加 / 删除（只动本地配置）/ 拉取全部引用。
- **追溯**（Annotate）：选中文件后逐行显示提交、作者、日期。
- **文件历史**（Show History）：`git log --follow`，选中后可看提交详情。
- **版本比较**（Compare with Revision）：任意两个版本之间，或某版本与工作区之间。
- **解决冲突**：整文件采用我方（ours）或对方（theirs），然后 `git add` 标记已解决。
- **强制推送**：`--force-with-lease`；**推送标签**：`git push --tags`。
- **提交图**：`git log` 的父提交关系分配 lane，按 IDEA Log 左列的样子画 `* |` 分支线。
- **变更列表**（changelist）：把未提交文件按组归类（默认列表始终存在），可新建/移动/按组提交；
  存储按项目放在 `~/.runlite/changelists/`，不往仓库写文件。

引用名（分支 / 提交 / 标签 / 远端名）一律先过一遍参数检查：空值与以 `-` 开头的名字直接拒绝，
不会被当成 git 选项传出去。

**口径**：git 的原始 stderr 原样展示（IDEA 也是把 git 的话摆出来），不翻译成"操作失败"。

## TUI 能做什么

终端版客户端（Bubbletea），与 CLI/GUI 共用同一个 daemon。适合没有图形环境或走 SSH 的场景，
一个 80x24 的终端即可。

- **项目列表**：上下导航，按名称过滤（`/`）。
- **启停**：空格启动 / `s` 停止 / `r` 重启 / `del` 移除，`A` / `S` 批量启停全部。
- **日志**：右侧面板跟随轮询，`t` 在日志 / 配置 / 高级 / 效果之间循环；日志按状态着色。
- **添加**：`a` 打开表单，`ctrl+d` 在 Windows 上弹出目录选择框。
- **撤回 / 重做**：`效果` 页列出写/删效果栈与重做栈，`z` 撤回最近一次（LIFO）、`y` 重做；
  `j`/`k` 在效果栈里选行，`enter` 在没勾选时乱序撤回选中的任意一条；`x`/`X` 勾选后 `enter`
  批量撤回多条（按 Seq 降序）；`f` 输入路径前缀过滤效果栈（如 `src/`，服务端过滤，
  enter 应用 / esc 清除）。与 GUI 的文件面板走同一条 daemon 效果日志。
- **按键与轮询**可配置（`~/.runlite/tui_keys.json`、`~/.runlite/tui_config.json`）。
- **主题**：状态颜色，支持 256 色号或 `#rrggbb`。

## CLI

```
runlite add <目录> [--name n] [--cmd "..."] [--profile p] [--port 8080]
runlite list
runlite start <项目> [-c 配置] [-wait] [-- 追加参数]
runlite build <项目> [-target jib|package|模块] [-wait]
runlite test <项目> [--filter Class#method]        # 跑测试并解析 JUnit 报告
runlite refresh <项目>
runlite stop <项目> [-force]
runlite restart <项目> [-c 配置]
runlite status [<项目>] [-json]
runlite logs <项目> [-n 200] [-f] [-grep 正则]
runlite remove <项目>
runlite doctor [-refresh] [-json]
runlite git <项目> status                              # 同 IDEA 的 Git 窗口：分支 + 分组改动
runlite git <项目> diff [--path f] [--staged]
runlite git <项目> add [文件...] | unstage [文件...]
runlite git <项目> discard <文件...>
runlite git <项目> commit -m "信息" [--amend]
runlite git <项目> push | pull [--rebase] | fetch
runlite git <项目> log [-n 30]
runlite git <项目> stash [--stash push|list|apply|pop|drop]
runlite git <项目> branch -b <新分支> | --merge <分支> | -d <分支>
runlite git <项目> branches | checkout <分支> [--track] | --rev <提交>
runlite git <项目> rebase <目标> | abort [merge|rebase|cherry-pick|revert]
runlite git <项目> cherry-pick <提交...> | revert <提交>
runlite git <项目> reset <提交> [--mode soft|mixed|hard]
runlite git <项目> rename-branch [旧分支] <新分支>
runlite git <项目> tag [名称 [-m 说明] [--rev 提交] | --delete 名称 | --push 名称]
runlite git <项目> remote [add <名> <URL> | remove <名>]
runlite git <项目> blame <文件> | file-log <文件> [-n 30]
runlite git <项目> show <提交> [--path 文件] | compare <起始> [--to <目标>] [--path 文件]
runlite git <项目> resolve --side ours|theirs <文件...>
runlite git <项目> conflicts <文件>                    # 列出冲突块（逐块合并用）
runlite git <项目> resolve-blocks <文件> --blocks ours,theirs,both,skip
runlite git <项目> push [--force-push] [--tags]
runlite profiles <项目>
runlite failure <项目>
runlite ide <项目> definition <文件> --line N [--col N]
runlite ide <项目> references <文件> --line N [--col N]
runlite ide <项目> hover <文件> --line N [--col N]
runlite ide <项目> diagnostics <文件>
runlite ide <项目> lsp
runlite files <项目> [路径] [-d 深度]
runlite view <项目> <文件路径>
runlite edit <项目> <文件路径> [-- 编辑器]
runlite effects <项目> [-n 10] [--path 前缀]
runlite effects --all [-n 20] [--path 前缀]
runlite effects export <项目> <归档.zip>
runlite effects import <归档.zip> --project <目标项目> [--replace]
runlite revert <项目> [--seq N | --seq N,M,...]
runlite redo <项目>
runlite daemon <start|stop|status|exec>
runlite version
runlite mcp
```

`git status` 的输出按 IDEA 的两组列：已暂存 / 未暂存，未跟踪文件带 `?`。

## HTTP API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/projects/{key}/git/status` | 分支 / 游离 HEAD / 改动数（轻量，供标题区） |
| GET | `/api/projects/{key}/git/workspace` | **Git 工具窗口主接口**：分支、upstream、ahead/behind、分组改动与计数 |
| GET | `/api/projects/{key}/git/branches` | 本地分支（纯文件读取，不 spawn git） |
| POST | `/api/projects/{key}/git/checkout` | 切分支，失败返回 git 原文 |
| POST | `/api/projects/{key}/git/stage` | 暂存（`{"paths":[...]}`，空 = 全部） |
| POST | `/api/projects/{key}/git/unstage` | 取消暂存 |
| POST | `/api/projects/{key}/git/discard` | 回滚工作区改动（未跟踪文件会被删除） |
| POST | `/api/projects/{key}/git/commit` | 提交（`{"message","amend"}`，空信息 400） |
| POST | `/api/projects/{key}/git/push` | 推送；无 upstream 时自动 `-u origin HEAD` |
| POST | `/api/projects/{key}/git/pull` | 更新（`{"strategy":"rebase"}` 走变基） |
| POST | `/api/projects/{key}/git/fetch` | 只取远端引用 |
| GET | `/api/projects/{key}/git/diff` | 差异文本（`?path=&staged=1`） |
| GET | `/api/projects/{key}/git/log` | 提交历史（`?n=30`） |
| GET/POST | `/api/projects/{key}/git/stash` | 列贮藏 / 执行 `push|apply|pop|drop` |
| POST/DELETE | `/api/projects/{key}/git/branch` | 新建 / 删除（`?name=&force=1`） |
| POST | `/api/projects/{key}/git/merge` | 合并分支 |
| POST | `/api/projects/{key}/git/rebase` | 变基到 `{"onto"}` |
| POST | `/api/projects/{key}/git/abort` | 中止进行中的 `merge/rebase/cherry-pick/revert`（空 = 自动判断） |
| POST | `/api/projects/{key}/git/cherry-pick` | 拣选 `{"commits":[...]}` |
| POST | `/api/projects/{key}/git/revert` | 生成反向提交 `{"commit"}` |
| POST | `/api/projects/{key}/git/reset` | 重置 `{"revision","mode"}`（soft/mixed/hard） |
| POST | `/api/projects/{key}/git/rename-branch` | 重命名 `{"old","new"}`（old 空 = 当前分支） |
| POST | `/api/projects/{key}/git/checkout-revision` `/git/checkout-remote` | 游离检出 / 跟踪远端分支 |
| GET | `/api/projects/{key}/git/remote-branches` | 远端分支 |
| GET/POST/DELETE | `/api/projects/{key}/git/tag` `/git/tag/push` | 列 / 新建 / 删除标签，推送单个或全部 |
| GET/POST/DELETE | `/api/projects/{key}/git/remotes` | 列 / 添加 / 删除远端 |
| GET | `/api/projects/{key}/git/graph?limit=` | 提交图：每个提交带 lane 与 ASCII 前缀 |
| GET | `/api/projects/{key}/git/blame?path=` | 逐行追溯（Annotate） |
| GET | `/api/projects/{key}/git/commit?hash=` `/git/commit/diff?hash=&path=` | 提交详情 / 提交 diff |
| GET | `/api/projects/{key}/git/file-log?path=&n=` | 文件历史（`--follow`） |
| GET | `/api/projects/{key}/git/compare?from=&to=&path=` | 版本比较（to 空 = 工作区） |
| POST | `/api/projects/{key}/git/resolve` | 解决冲突 `{"paths","side":"ours|theirs"}` |
| POST | `/api/projects/{key}/git/push` | 推送；可选 `{"force","tags"}` |
| GET | `/api/projects/{key}/ide/model` | Spring 语义快照：启动类、端点、Bean、配置属性、配置键、依赖 |
| GET | `/api/projects/{key}/ide/check` | 静态诊断（`{"checks":[...]}`，无问题为 `[]`） |
| GET | `/api/projects/{key}/ide/symbols?q=` | 按名字找类型 / Bean / 端点 / 配置前缀 |
| POST | `/api/projects/{key}/ide/complete` | 补全 `{"path","line","column","content"}`（content 可传未保存全文） |
| POST | `/api/projects/{key}/ide/java/complete` | **语义补全**（jdtls）`{"path","line","column","content"}` → `{items,source}` |
| GET | `/api/projects/{key}/ide/java/status` | jdtls 状态：是否安装、是否运行、工程是否导入完成 |
| POST | `/api/projects/{key}/ide/definition` | 语义跳转 `{"path","line","column","content"}` → `{"locations":[...]}` |
| POST | `/api/projects/{key}/ide/references` | 引用搜索（含声明），同样的请求体 |
| POST | `/api/projects/{key}/ide/hover` | 悬停文档 → `{"text"}` |
| GET | `/api/projects/{key}/ide/java/diagnostics?path=` | 语言服务为某文件推送的诊断（`{"checks":[...]}`） |
| POST | `/api/projects/{key}/test` | 运行测试 `{"filter":"Class#method"}` → `{state,command,report}`（失败用例仍 200） |
| GET | `/api/projects/{key}/git/conflicts?path=` | 冲突块（行号、ours/base/theirs、两侧标签） |
| POST | `/api/projects/{key}/git/resolve-blocks` | 逐块解决 `{"path","choices":["ours","theirs"],"stage":true}` |
| GET/POST | `/api/projects/{key}/changelists` | 变更列表；POST `{"action":"create|delete|rename|assign","name","newName","paths"}` |
| GET/POST | `/api/projects/{key}/profiles` `/profile` | 读/切 Spring Profile（空值 = 跟随项目配置） |
| GET | `/api/projects/{key}/failure` | 从日志提取失败根因 |
| GET/PUT/DELETE | `/api/projects/{key}/files` `/file` | 文件树、读、写、删（路径必须在项目内） |
| POST | `/api/projects/{key}/build` | 一次性打包（`target` 可选 jib/package/模块） |
| POST | `/api/projects/{key}/refresh` | 重新识别项目 |
| GET | `/api/projects/{key}/effects` | 最近的文件效果（可撤回栈）、重做栈与乱序撤回冲突表 `conflicts`，可选 `?path=` 前缀过滤 |
| GET | `/api/projects/{key}/effects/export` | 下载效果归档（zip：栈 + 重做栈 + 全部备份载荷，带 sha256 清单） |
| POST | `/api/projects/{key}/effects/import` | 上传归档导入（body 原始 zip；目标已有效果栈默认 409，`?replace=1` 覆盖导入） |
| GET | `/api/effects` | 跨项目效果总览：所有项目的最近效果合并（新的在前），每条带 `projectName`，可选 `?path=` 过滤 |
| POST | `/api/projects/{key}/revert` | 撤回一条效果（`{"seq":N,"force":bool}`，N=0 或省略 = LIFO；乱序撤有冲突时默认 409） |
| POST | `/api/projects/{key}/redo` | 重做最近一次撤回的效果 |
| GET/PUT | `/api/settings` | 读写 `settings.json` |

**错误响应**：非 2xx 统一是 `{"error":"<人类可读>","code":"<机器码>"}`。`code` 由服务端按哨兵错误自动附加
（`EMPTY_STACK` / `EMPTY_REDO` / `NOT_RUNNING` / `REVISION_CONFLICT` / `EFFECT_CONFLICT` /
`OUTSIDE_PROJECT` / `ARCHIVE_INVALID` / `TARGET_NOT_EMPTY`），客户端据此区分错误种类，不必猜中文文案；
未知错误没有 `code` 字段。旧版本 daemon 不返回 `code`，各客户端都保留了按文案兜底的路径，所以混版本可用。

`ProjectView` 新增 `modules` / `profiles` / `defaultProfile` / `requiredJava`。

## MCP

`runlite mcp` 暴露与 CLI 等价的工具；`build_project`（参数 `project` / `target` / `wait`，默认不阻塞）。

**Git**：`git_workspace`（分支 + 分组改动）、`git_diff`（`path` / `staged`）、`git_stage`、`git_unstage`、
`git_commit`（`message` / `amend`）、`git_push`（`force` / `tags`）、`git_pull`（`strategy`）、`git_log`、
`git_stash`（`action` push/list/apply/pop/drop）、`git_branch`（给 `name` 新建，否则列分支）、
`git_checkout`。Agent 能靠这一组完整走完"看改动 → 暂存 → 提交 → 推送"。

历史与分支操作同样可用：`git_rebase`、`git_abort`、`git_cherry_pick`、`git_revert`、`git_reset`、
`git_rename_branch`、`git_tag`（list/create/delete/push）、`git_remotes`（list/add/remove）、
`git_blame`、`git_commit_details`（改动文件 + diff）、`git_file_log`、`git_compare`、`git_resolve`、
`git_graph`（提交图的 lane 与 ASCII 前缀）。

Spring 语义：`spring_model`（端点 / Bean / 配置属性 / 配置键 / 依赖）、`spring_check`（结构性诊断）、
`spring_complete`（按文件与光标位置给候选，可带未保存全文）。Agent 不用读整个仓库就能定位控制器、
配置键与重复映射。

Java 语义（需要本机安装 jdtls）：`java_definition`（文件 + 行列 → 定义位置）、`java_hover`
（类型/方法签名/注释）。和 GUI 的 `F12`、CLI 的 `ide definition` 走同一条会话。

测试运行：`test_project`（`project` / `filter`）跑项目自己的 test 任务并返回 JUnit 报告；
和 GUI「测试」、CLI `runlite test` 走同一条一次性任务通道。

效果能力同样可用：`list_effects` 拿编号（可选 `path` 过滤），`list_all_effects` 跨项目总览，
`revert_effect` 支持 `seq`（单条乱序）与 `seqs`（批量数组，按从大到小逐条撤），冲突时返回
`needForce` 提示、`force=true` 才执行；`redo_effect` 重做最近一条。
归档搬运：`export_effects_archive` 把效果栈导成 zip 写到本地路径，`import_effects_archive` 把本地
归档装进指定项目（目标非空需 `replace=true`）——MCP 协议里不传二进制，只在本地路径间搬。
排查启动失败仍走 `read_logs` + `project_status`。

## Java 语义：接 jdtls

`internal/ide` 的行级扫描负责 Spring 面板，不负责类型系统；真正的 Java 语义来自
[Eclipse JDT Language Server](https://github.com/eclipse-jdtls/eclipse.jdt.ls)（jdtls）。

- **安装**：把 jdtls 放进 `PATH`（`jdtls` / `jdtls.bat`），或用环境变量 `RUNLITE_JDTLS` 指向启动脚本，
  或在 `settings.json` 的 `toolPaths.jdtls` 里写路径（GUI 设置面板也能改）。runlite 不下载 JDK，
  也不自动安装 jdtls。
- **进程模型**：每个工程最多一个 jdtls，懒启动（第一次定义/引用/悬停时），索引缓存在
  `~/.runlite/lsp/<项目 id>/`，不往仓库里写文件；daemon 退出时一起关闭。
- **首次导入**：jdtls 要解析 pom/gradle 并索引依赖，几十秒正常。请求会等 `ServiceReady`，
  等不到也照发——返回空结果，而不是编造一个位置。
- **能力**：`definition` / `references` / `hover` / `diagnostics`。列按 UTF-16 code unit 换算，
  返回的位置过滤到工程内（JDK 源码与 jar 里的类不跳）。补全仍用静态候选，重构/代码动作没有做。
- **降级**：没装时 `/ide/java/status` 返回 `available:false` 与安装提示；GUI 的 `Ctrl+Alt+J`
  与 CLI 的 `runlite ide <项目> lsp` 都能直接看到原因。

## 与 jrunner / IDEA 的差异（有意为之）

- **平台与工具箱**：jrunner 是 SwiftUI/macOS；这里 Go/Fyne/Windows，进程终止走任务树 + 端口回收。
  IDEA 是 JVM 上的完整 IDE；这里只做 Spring Boot 这一条垂直路径。
- **只支持 Spring Boot**：不做通用 Java、不做 Node/前端、不做多语言。这是刻意的收窄，
  换来的是"检测必然成功、启动配置必然可跑"。
- **模块粒度**：runlite 的"启动配置"是更明确的一层；子模块各生成一条可启动/打包配置，
  但不像 jrunner 那样允许同一项目多模块并行运行（daemon 里一个项目同时只有一次运行）。
- **jib**：只负责执行并展示日志；镜像仓库、凭据完全由项目自己的构建文件决定，不解析 `to.image`。
- **端口识别**：以"进程树是否在监听"为准（`netx`），不是从日志文本里猜。
- **代码编辑**：预览有高亮与行号，编辑是纯文本编辑框，编辑模式下另有一块只读高亮镜像
  （防抖 250ms）——Fyne 没有 NSTextView / IntelliJ Editor 那种"可编辑 + 临时高亮属性"。
  `Ctrl+Space` 在 Java 文件上走向 jdtls 语义补全，其余文件用静态候选；`F12` 的定义/
  引用/悬停来自 jdtls。重构、code action、调试器仍未做。
- **代码理解**：`internal/ide` 是行级扫描（不是编译器）：跨行注解参数、常量路径、
  lambda 里的调用都可能识别不到。Spring 面板/诊断点一行会打开文件并滚到那一行，
  但预览不画"当前行"底色（TextGrid 的行样式在滚动后会出现半截行，只有记下 file:line）；
  编辑框里没有独立的滚动偏移可设，定位靠把光标移到该行让 Entry 自己滚进视野（该行可见，
  不保证页顶对齐、留上下文）。
- **Git**：动作、分组、提交图与 changelist 对齐 IDEA。冲突支持整文件采用某一侧，也支持
  逐块选择（ours/theirs/both/skip，全部解决后自动 `git add`），但没有三栏可视化 diff；
  也没有 reflog、行级历史与 annotate gutter（blame 是单独列表）。
- **失败摘要**：统一由 daemon 的 `logs.ExtractFailure` 提取，GUI/CLI/MCP 共用一套规则。

## 两个"可组合性"落到代码里

这套设计借用了 *A Programming Paradigm for Spatiotemporal Composability*（Shi/Zhang/Cui）的两个维度：
**时间可组合性** = 一次操作能把自己的副作用完整撤回；**空间可组合性** = 依赖能被声明、发现，
并在运行时按需生效/失效。runlite 不是插件系统，但 daemon 的客户端动作同样是"效果"和"依赖"，
所以只把论文里真正有用的两条搬了过来。

### 文件编辑：效果自带逆操作（时间可组合性）

每次 `WriteFile` / `DeleteFile` 在应用前先留下**逆载荷**，写效果还额外留下**正向载荷**（刚写下去的新内容），
这样撤回之后还能重做：

```
~/.runlite/effects/
├── <projectId>.json          # 效果栈：{seq, kind, path, hadTarget, backup, forward, at}
├── <projectId>.redo.json     # 重做栈：被撤回、等待重插的效果（同样的字段）
└── <projectId>/<seq>/
    ├── <path>                # 逆载荷：旧内容（文件或整个目录树）
    └── .forward/<path>       # 正向载荷：写入时的新内容（仅写效果）
```

- 写入的逆：原来有文件 → 恢复旧内容；原来没有 → 删掉新建的文件。
- 删除的逆：把备份原样放回。
- `runlite revert <项目>` / GUI「撤回」弹出栈顶并应用逆操作，可以连续退回到这串编辑之前（LIFO，Theorem 16）。
- `runlite revert <项目> --seq N` 乱序撤回第 N 条；TUI 在"效果"页用 `j`/`k` 选行后 `enter` 同样能乱序撤回，
  GUI 文件面板的「批量撤回」按钮填编号列表效果相同；
- 批量撤回：CLI `--seq N,M,...`、GUI「批量撤回」对话框、TUI `x`/`X` 勾选后 `enter`，三个客户端共用
  `effects.ParseSeqList` 的同一条规则——编号正整数不重复、按 Seq 降序逐条撤（先撤较新的）、
  任一条失败即停并报告"已撤 N 条"；
- 路径过滤：CLI `runlite effects --path src/`、GUI 批量对话框的路径字段、TUI 效果页 `f` 键，
  都走服务端 `/effects?path=`，过滤是展示层能力，被过滤掉的效果编号不变、仍可撤回；
- 跨项目总览：`runlite effects --all`（`GET /api/effects`）把**所有项目**的最近效果合并成一个
  列表（新的在前），每条带项目名与项目内编号。Seq 是项目内的，跨项目只能按时间排序；
  单个项目的效果文件读不动时跳过它——总览是观察面，一个坏文件不该把它打死。
  MCP 的 `list_all_effects` 是同一份数据。
- **持久化格式版本化**：效果栈/重做栈文件带 `{"schemaVersion":1,"effects":[...]}` 信封。
  历史格式（裸数组，无版本号）仍能读——升级后第一次打开项目不会报错、不丢栈；任何一次
  写操作触及文件时自动升级为 v1 信封，不需要手动迁移。写入遇更高版本明确拒绝，
  避免老程序静默降级写坏数据。
- **跨设备搬运（导出/导入归档）**：`runlite effects export <项目> <归档.zip>` 打包效果栈、
  重做栈与全部备份载荷（清单含每个文件的 sha256）；`runlite effects import <归档.zip>
  --project <目标项目> [--replace]` 导入。GUI 文件面板有「导出」按钮（填保存路径即可，
  默认预填用户主目录下的 `<项目>-effects.zip`）与「导入」按钮（选归档路径 + 选目标项目；
  目标项目已有效果时弹确认框，问清才覆盖）。daemon 仍是唯一事实源——归档是显式的搬运工，
  不是实时同步：导入时效果一律映射到目标项目（源项目 ID 只在清单里留档），导入后撤回/
  重做用的就是搬来的备份。防护：校验和逐文件核对、zip-slip 拒绝（`..`/反斜杠/绝对路径）、
  目标非空默认拒绝（`--replace` 显式覆盖，API 回 409 + `TARGET_NOT_EMPTY`）、条目数与解压总量上限。
- `runlite redo <项目>` / GUI「重做」把最近撤回的效果
  按编号插回，并用正向载荷写回它的新内容。删除效果的正向就是"再删一次"。
- 乱序撤回只保证"该效果的逆被应用"，**不保证回到它发生前的状态**——它之后可能还有别的效果改了同一
  文件。精确性（Theorem 16）只对逆序撤回成立，所以界面会显示剩余条数与可重做列表让用户判断。
  `/effects` 响应带 `conflicts` 冲突表（服务端统一用 `effects.Conflicts` 计算）：撤掉某条会顶掉哪些
  后写的同路径。CLI `effects` 输出、TUI 效果页（⚠ 标记 + 选中行详情）、GUI 批量撤回对话框、
  MCP `list_effects` 都消费同一张表，撤回之前就能看到警告，而不是事后从文档里找。
- **冲突拦截**：乱序/批量撤回会覆盖后写的同路径效果时，服务端默认拒绝（409 + 冲突详情，磁盘与栈
  都不动），提示"先撤 #N"。LIFO（`z` / GUI「撤回」/ 不带 seq 的 `revert`）天然无冲突，不受影响。
  确认要覆盖才显式放行：CLI `--force`、TUI 再按一次 `enter`、GUI 弹确认框、MCP `force=true`。
  批量撤到一半才撞冲突时，各端都会只重试**剩下没撤的**（CLI 在错误里给出剩余编号与重试命令，
  TUI/GUI/MCP 自动只带剩余项），不会拿原始列表重跑撞"不存在的效果"。
- 新写入会让已有的重做项失去意义（状态已经分叉），落地时清空重做栈并删掉孤儿备份。
- 记账失败会回滚这次写入/删除：宁可编辑失败，也不留下"撤不回去"的改动。
- 栈深 50，备份有体积与项数上限；超限的删除直接拒绝，而不是假装可撤回。

边界（论文 §6.1 的 acquisition vs emission）：**能独占并恢复的才记**。`git checkout` 改工作区、
`jib` 推镜像属于"已经发出去的东西"，本地逆操作收不回来，因此不在这条栈里，README 也不假装它可撤回。

### 异步结果只落在它所属的上下文里（resolution coherence / confluence）

GUI 每换一次项目，选中代数 `selEpoch` +1。日志、分支、失败原因这些异步结果出发时带上
`(epoch, projectId)`，回来时若上下文已变就**丢弃**，不写状态也不刷界面：

- 不会出现"A 项目的日志落在 B 项目上"或"切走以后分支徽章被旧项目覆盖"；
- `full` 刷新不再提前清空游标/窗口，过期响应不碰任何共享状态（否则会给新项目灌重复行）；
- 同一项目的轮询刷新不推进代数，在飞请求不会因为"自己刷新自己"而永远过期。

### 运行中的项目不许被重新检测（lifecycle 顺序）

`ReDetect` 在项目有活动运行时直接拒绝（先 stop 再检测）：替换一个正在跑的服务的启动配置，
等于让进程失去自己的定义。这对应论文里 `L-Unload` 的守卫——提供方要等依赖方先退出。

### 配置写入带代数，过期视图会被拒（cross-process resolution coherence）

注册表里每个项目带一个 `Revision` 代数，任何改动（`add` / `refresh` / 切换 profile）都 +1。
写方带着自己读到的代数回来，`Registry.Update` 在锁内做"比对 → 改 → 落盘"，代数对不上就返回
`RevisionConflict`，API 翻译成 **409**，绝不静默覆盖：

- 先读到第 N 版、之后被别人改过，再切换 profile 会得到"配置已被改动，请刷新后重试"；
- GUI 切换 profile 时自动带上当前代数，冲突时界面提示并刷新；
- 传 `expectedRevision: 0`（或省略）等于不检查，兼容脚本与老客户端。

这和 GUI 的 `selEpoch` 是同一个思想在不同层的投影：`selEpoch` 防"界面串台"，
`Revision` 防"跨客户端覆盖"。

### 已知边界（honest gaps）

效果栈支持 LIFO、乱序撤回（`--seq N`）与重做：按逆序可以重做多条撤回项，但只要来了一次**新写入**，
状态就已经分叉，重做栈会被清空（更早的撤回项再重做没有一致语义）。跨进程的 daemon 之间也没有共享
效果日志：`revert` 只作用于发起请求的那个 daemon 的效果栈。

## 目录结构

```
cmd/runlite/         CLI 入口与全部子命令；ide.go 是 `ide` 与 `changelist` 子命令
internal/api/        HTTP 面 + client（GUI/CLI/MCP 共用）；ide.go 是 IDE 层端点
internal/service/    注册表、检测、启停、文件、git、profile、打包的门面；ide.go 是 IDE 门面，
                     javalang.go 管每工程一个的 jdtls 会话
internal/ide/        IDE 应用层：Spring 语义快照（java.go/scan.go）、补全（complete.go）、
                     诊断（check.go）、变更列表（changelist.go）、Java 位置请求类型
internal/lsp/        LSP 客户端：Content-Length 分帧、请求/通知、诊断缓存、拉启/关闭 jdtls
internal/testrun/    JUnit XML 解析（surefire / Gradle 共用 schema）
internal/proc/       进程管理：启动、就绪判定、日志管道、进程树终止
internal/detect/     项目识别（只认 Spring Boot：Maven/Gradle/Boot jar）、模块、profile、JDK 要求、jib
internal/logs/       日志环形缓冲、落盘、级别、失败摘要
internal/git/        HEAD/packed-refs 读取、分支列表、checkout；workspace.go 是 IDEA 风格工作区，
                     idea.go 是其余 Git 窗口动作（rebase/abort、拣选、回退、重置、标签、远端、
                     blame、提交详情、文件历史、版本比较、冲突解决、强制推送），
                     graph.go 是提交图的 lane 分配，merge3.go 是冲突块切分与逐块重写
internal/fsutil/     项目内文件树与读写（越界拒绝）
internal/env/        工具链探测与 doctor
internal/mcp/        MCP（JSON-RPC over stdio）
gui/                 Fyne 桌面端（独立 module，CGO）
  gitpanel.go        Git 工具窗口（分组改动 / diff / 提交 / 推送 / 分支 / 贮藏 / 历史）
  gitidea.go         提交图 / 变更列表对话框
  java.go            Java 语义：预览光标、F12 跳转定义、jdtls 状态
  tests.go           测试运行：过滤输入、后台执行、JUnit 结果对话框
  springpanel.go     Spring 面板（端点 / Bean / 配置 / 诊断）
  complete.go        Ctrl+Space 补全与插入
ARCHITECTURE.md      分层、扫描器取舍、未来接缝
tui/                 TUI 客户端（同样是 daemon 的客户端）
```

## 测试与验证

```powershell
go test ./...          # daemon/CLI/库
cd gui; go test ./...  # GUI 纯函数 + 真 daemon 交互测试（独立 module）
cd tui; go test ./...  # TUI 状态机、配置与效果撤回/重做（独立 module，含真 daemon 端到端）
.\build.ps1 -GUI -TUI -Verify
```

`build.ps1` 的门是：gofmt → go vet → go test（根模块）→ gui 模块的 gofmt/vet/test →
tui 模块的 gofmt/vet/test → CLI 编译 + 真实启径验证（干净 PATH 下 add/start/status/logs/stop/remove）→
GUI 编译 + PE 子系统检查（WINDOWS_GUI）→ GUI 真启动验证（进程存活 + 自动拉起 daemon）→
TUI 编译 + PE 子系统检查（WINDOWS_CUI）→ TUI 真启动验证（进程存活 + 自动拉起 daemon）。
GUI 需要 gcc/CGO（OpenGL），TUI 是纯 Go、无外部运行时，两者各自打包成独立 zip。

## 已知限制

- Fyne 2.8.2 的 `TextGrid` 在**尚未被布局**时调用 `SetText`/`Refresh` 会踩空指针；
  `gui/files.go` 的 `reset` 只在真正显示过文件后才清空预览，属于有意的规避。
- 系统语言是 zh-Hans 时，Fyne 缺 `(Select one)` 的翻译，会在 stderr 打一条
  `Translation failure`；展示用的是我们自己设置的中文占位符，不影响界面。
- `dist\` 里的 exe 正在运行时（比如从 dist 启动的 daemon/GUI），重新构建会删不掉旧文件；
  `build.ps1` 会明确提示先 `runlite daemon stop` 并关掉从 dist 启动的窗口。