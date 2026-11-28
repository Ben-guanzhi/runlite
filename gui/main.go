package main

// Package main 是 runlite 的桌面端。
//
// 它和 CLI、MCP 一样，只是 daemon 的又一个客户端：界面里不保存任何项目事实，
// 每一行文本都是从 /api 读回来再拼的。所以这个文件所在的模块单独有 go.mod
// （module runlite/gui + replace runlite => ../），为的是把 Fyne 这一坨依赖
// 挡在零依赖的 CLI 之外——CLI 那条路仍然 CGO-free、clone 下来就能 build。
//
// 界面结构（按 jrunner 的三栏改的）：
//
//	┌ 工具条：刷新 添加 移除 · 分支 主题 · 设置 ─────────────┐
//	│ 项目列表        │ 详情头：配置/Profile/启动/停止/重启/打包 │
//	│                 │ 概览 | 文件（树 + 预览/编辑）            │
//	│ 模块列表        │ 日志控制台（级别过滤/搜索/失败原因置顶）  │
//	└ 状态条：连接状态 · 版本                          动作结果 ┘

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/api"
	"runlite/internal/config"
	"runlite/internal/daemon"
	"runlite/internal/git"
	"runlite/internal/logs"
	"runlite/internal/proc"
	"runlite/internal/project"
	"runlite/internal/service"
)

// 轮询价照着两件事定：daemon 是唯一事实源（界面只读、不记账），以及 jeecg 这种项目
// 启动要 128–133s。列表 1.5s 一轮足够看出"它在动"，日志 0.7s 只取游标之后的增量，
// 免得一个正在编译的项目把 /api 面打满。
const (
	projectsEvery = 1500 * time.Millisecond
	logsEvery     = 700 * time.Millisecond
	logTailLines  = 500
	// maxLogBytes 限制界面里留存的日志总量，按字节预算封顶。日志轮询每 0.7s 把整窗灌进
	// TextGrid 重绘一次：只按行数限，遇到一行几百 KB 的 dump 还是会胀到 GB 级；而且 Fyne
	// 每次整窗重绘都会把全部字形送进渲染缓存，翻得越勤越占。用字节预算从窗口头丢最老的行，
	// 文本总量和单次重绘的文本量都封顶——本机 runlite-gui 光 2000 行中文日志就跑到 2.8 GB
	// （用户提的"内存快赶上 IDEA"就是它）。512 KB 的滚动窗口足够回溯几十屏日志。
	maxLogBytes = 512 * 1024
)

const followProfileOption = "跟随项目配置"

type gui struct {
	app fyne.App
	win fyne.Window

	root fyne.CanvasObject // 正常布局；断连时整块换掉，重连后换回来
	body *container.Split

	list    *widget.List
	modules *widget.List
	detail  *widget.Label
	grid    *widget.TextGrid
	status  *widget.Label
	action  *widget.Label

	cfgSelect  *widget.Select
	profSelect *widget.Select
	branchSel  *widget.Select
	appearSel  *widget.Select

	startBtn   *widget.Button
	stopBtn    *widget.Button
	restartBtn *widget.Button
	buildBtn   *widget.Button
	testBtn    *widget.Button
	addBtn     *widget.Button
	removeBtn  *widget.Button
	refreshBtn *widget.Button

	log     *logView
	files   *filePanel
	gitPane *gitPanel
	spring  *springPanel
	tabs    *container.AppTabs

	mu         sync.Mutex
	proj       []api.ProjectView
	moduleRows []string
	selID      string
	// selEpoch 是"当前选中上下文"的代数：每次真正换项目 +1。异步结果
	// 只在代数没变时落地——否则上一个项目的日志/分支/失败原因会盖到新项目上。
	selEpoch  uint64
	selModule string
	cfgID     string
	client    *api.Client
	git       *git.Status
	branches  []string
	gitBusy   bool

	curRun     string
	cursor     int
	logMu      sync.Mutex
	lines      []logs.Line
	failureRun string

	busyAction   bool
	disconnected bool

	// suppress 挡住"程序自己 SetSelected/SetOptions"触发的 OnChanged，
	// 否则刷新列表会被当成用户点了切换分支/换配置。
	suppress bool

	// spawn 是"拉起 daemon"的动作，默认 daemon.Spawn；测试可注入 stub 以便确定性地
	// 走断连分支，而不是真去拉一个 daemon。
	spawn func(exe string, paths *config.Paths) error
}

func main() {
	g := &gui{spawn: daemon.Spawn}
	g.app = app.NewWithID("com.runlite.gui")
	applyAppearance(g.app, savedAppearance(g.app))
	g.win = g.app.NewWindow("Runlite")
	g.win.Resize(fyne.NewSize(1280, 820))
	g.build()
	go g.pollProjects()
	go g.pollLogs()
	go func() { g.refreshProjects() }()
	g.win.ShowAndRun()
}

// ---------------------------------------------------------------- 布局 --------

func (g *gui) build() {
	g.list = widget.NewList(
		func() int {
			g.mu.Lock()
			defer g.mu.Unlock()
			return len(g.proj)
		},
		func() fyne.CanvasObject { return widget.NewLabel("") },
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			g.mu.Lock()
			var text string
			if id >= 0 && id < len(g.proj) {
				text = rowText(g.proj[id])
			}
			g.mu.Unlock()
			obj.(*widget.Label).SetText(text)
		})
	// (UI) 选中只改状态并踢一次日志重取；真正取数在 goroutine 里。
	g.list.OnSelected = func(id widget.ListItemID) {
		g.mu.Lock()
		var p api.ProjectView
		ok := id >= 0 && id < len(g.proj)
		if ok {
			p = g.proj[id]
		}
		g.mu.Unlock()
		if !ok {
			return
		}
		g.setSelectedID(p.ID)
		g.showDetail(p)
		g.files.reset(p.ID)
		g.gitPane.reset(p.ID)
		go g.refreshGit()
		go g.refreshBranches()
		go g.gitPane.refresh()
		go g.refreshLogs(true)
	}

	g.modules = widget.NewList(
		func() int {
			g.mu.Lock()
			defer g.mu.Unlock()
			return len(g.moduleRows)
		},
		func() fyne.CanvasObject { return widget.NewLabel("") },
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			g.mu.Lock()
			var text string
			if id >= 0 && id < len(g.moduleRows) {
				text = "  " + g.moduleRows[id]
			}
			g.mu.Unlock()
			obj.(*widget.Label).SetText(text)
		})
	g.modules.OnSelected = func(id widget.ListItemID) {
		g.mu.Lock()
		var m string
		ok := id >= 0 && id < len(g.moduleRows)
		if ok {
			m = g.moduleRows[id]
		}
		g.mu.Unlock()
		if ok {
			g.selectModule(m)
		}
	}

	g.detail = widget.NewLabel("（还没有项目：点“添加项目…”）")
	g.detail.TextStyle = fyne.TextStyle{Monospace: true}
	// 自动换行：命令预览里一行可以很长，换行后 Scroll 的宽度不再被内容撑大，
	// 右栏的最小宽度也就不会被一条 mvn 命令顶出窗口。
	g.detail.Wrapping = fyne.TextWrapWord

	g.status = widget.NewLabel("连接中…")
	// 状态条在 Border 中间区：长文本必须省略号截断。放在 HBox 里时三段的
	// 最小宽度加起来会超过窗口，字会互相叠着画（截图里可见）。
	g.status.Truncation = fyne.TextTruncateEllipsis
	g.action = widget.NewLabel("")
	g.action.TextStyle = fyne.TextStyle{Monospace: true}
	g.action.Truncation = fyne.TextTruncateEllipsis

	g.cfgSelect = widget.NewSelect(nil, g.onConfigPicked)
	g.cfgSelect.PlaceHolder = "启动配置（bootRun / java -jar / 打包）"
	g.profSelect = widget.NewSelect(nil, g.onProfilePicked)
	g.profSelect.PlaceHolder = "Spring Profile（跟随项目配置）"
	g.branchSel = widget.NewSelect(nil, g.onBranchPicked)
	g.branchSel.PlaceHolder = "选择分支（git checkout）"
	g.appearSel = widget.NewSelect(appearanceOptions, func(s string) {
		applyAppearance(g.app, s)
		g.refreshTheme()
	})
	g.appearSel.SetSelected(savedAppearance(g.app))

	g.startBtn = widget.NewButtonWithIcon("启动", theme.MediaPlayIcon(), func() { g.act("启动", g.doStart) })
	g.stopBtn = widget.NewButtonWithIcon("停止", theme.MediaStopIcon(), func() { g.act("停止", g.doStop) })
	g.restartBtn = widget.NewButtonWithIcon("重启", theme.ViewRefreshIcon(), func() { g.act("重启", g.doRestart) })
	g.buildBtn = widget.NewButtonWithIcon("打包", theme.DownloadIcon(), func() { g.act("打包", g.doBuild) })
	g.testBtn = widget.NewButtonWithIcon("测试", theme.MediaPlayIcon(), g.askTests)
	refreshProjectBtn := widget.NewButtonWithIcon("重新检测", theme.ViewRefreshIcon(), func() { g.act("重新检测", g.doRefreshProject) })
	g.addBtn = widget.NewButtonWithIcon("添加项目…", theme.ContentAddIcon(), g.doAdd)
	g.removeBtn = widget.NewButtonWithIcon("移除", theme.ContentRemoveIcon(), g.askRemove)
	g.refreshBtn = widget.NewButtonWithIcon("刷新", theme.ViewRefreshIcon(), func() { go g.refreshProjects() })
	settingsBtn := widget.NewButtonWithIcon("设置", theme.SettingsIcon(), g.doSettings)

	g.log = newLogView(g.clearLogs)
	g.grid = g.log.grid
	g.files = newFilePanel(g)
	g.gitPane = newGitPanel(g)
	g.spring = newSpringPanel(g)

	g.tabs = container.NewAppTabs(
		container.NewTabItemWithIcon("概览", theme.InfoIcon(), container.NewScroll(g.detail)),
		container.NewTabItemWithIcon("文件", theme.FolderIcon(), g.files.root),
		container.NewTabItemWithIcon("Git", theme.MailComposeIcon(), g.gitPane.root),
		container.NewTabItemWithIcon("Spring", theme.ComputerIcon(), g.spring.root),
	)
	// 切到 Git 标签页就拉一次工作区状态：IDEA 打开 Git 工具窗口时同样立刻刷新。
	g.tabs.OnSelected = func(item *container.TabItem) {
		if item.Text == "Git" {
			go g.gitPane.refresh()
		}
		if item.Text == "Spring" {
			go g.spring.refresh()
		}
	}

	// 详情头的按钮不放 Spacer 后面：本机实测同一行里 Spacer 之后的对象会被
	// 推到窗口右缘并裁掉（工具栏的"设置"、详情头的"启动"都消失了）。
	// 用 Border 把左右两组分开，间距由中心那个 Spacer 吸收，位置可预期。
	header := container.NewBorder(nil, nil,
		container.NewHBox(g.cfgSelect, g.profSelect), nil, layout.NewSpacer())
	headerRow := container.NewVBox(
		header,
		container.NewHBox(g.startBtn, g.stopBtn, g.restartBtn, g.buildBtn, g.testBtn, refreshProjectBtn),
	)
	rightTop := container.NewBorder(headerRow, nil, nil, nil, g.tabs)

	logPane := container.NewBorder(nil, nil, nil, nil, g.log.body())
	right := container.NewVSplit(rightTop, logPane)
	right.SetOffset(0.56)

	projectsHeader := widget.NewLabelWithStyle("项目", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	modulesHeader := widget.NewLabelWithStyle("模块", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	left := container.NewVSplit(
		container.NewBorder(projectsHeader, nil, nil, nil, g.list),
		container.NewBorder(modulesHeader, nil, nil, nil, g.modules),
	)
	left.SetOffset(0.64)

	g.body = container.NewHSplit(left, right)
	// 0.24：一行要装下"名字 [类型] running pid N 端口 N"，再窄端口就被截掉。
	g.body.SetOffset(0.24)

	// 工具条与状态条一律左对齐：本机实测把控件放在 Spacer/Border 的"右组"里，
	// 在 1280 宽的窗口上会出现"布局算得出位置、像素却不画"的现象（设置按钮、
	// 日志头的级别/清空都被吃掉）。左对齐没有这个风险，少两列空白而已。
	toolbar := container.NewHBox(
		g.refreshBtn, g.addBtn, g.removeBtn,
		widget.NewSeparator(),
		widget.NewLabel("分支"), g.branchSel,
		widget.NewLabel("主题"), g.appearSel,
		settingsBtn,
	)

	statusBar := container.NewBorder(nil, nil,
		widget.NewLabel("Runlite v"+api.Version), g.action, g.status)

	g.root = container.NewBorder(toolbar, statusBar, nil, nil, g.body)
	g.win.SetContent(g.root)

	// Ctrl+S 保存文件：和大多数编辑器一致，不需要先点按钮。
	if c := g.win.Canvas(); c != nil {
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyS, Modifier: fyne.KeyModifierControl},
			func(fyne.Shortcut) { g.files.save() })
		// Ctrl+Space：IDEA 的基本补全键位。候选来自 daemon 的 Spring 语义快照。
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeySpace, Modifier: fyne.KeyModifierControl},
			func(fyne.Shortcut) { g.files.complete() })
		// ---- IDEA 键位 ----
		// Ctrl+K 提交、Ctrl+Shift+K 推送、Ctrl+T 更新、Alt+9 Git 工具窗口。
		// 这几组是 IDEA 默认 keymap 里最常用的 Git 动作，照搬能省掉重新学习。
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyK, Modifier: fyne.KeyModifierControl},
			func(fyne.Shortcut) { g.showGitTab(); g.gitPane.showCommit() })
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyK, Modifier: fyne.KeyModifierControl | fyne.KeyModifierShift},
			func(fyne.Shortcut) {
				g.showGitTab()
				g.gitPane.act("推送", func(c *api.Client, key string) (string, error) {
					if err := c.GitPush(key); err != nil {
						return "", err
					}
					return "已推送", nil
				})
			})
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyT, Modifier: fyne.KeyModifierControl},
			func(fyne.Shortcut) { g.showGitTab(); g.gitPane.showPull() })
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.Key9, Modifier: fyne.KeyModifierAlt},
			func(fyne.Shortcut) { g.showGitTab() })
		// F12 跳转定义（IDEA 的 Ctrl+B）：语义来自 jdtls，预览里点一下定位位置。
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyF12},
			func(fyne.Shortcut) { g.files.goToDefinition() })
		// Ctrl+Alt+J：jdtls 的安装/导入状态。没装时直接告诉用户怎么装。
		c.AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyJ, Modifier: fyne.KeyModifierControl | fyne.KeyModifierAlt},
			func(fyne.Shortcut) { g.files.showJavaStatus() })
	}
	// 关窗口前处理未保存的文件：静默丢改动比多一个确认框更糟。
	g.win.SetCloseIntercept(func() {
		if !g.files.dirty {
			g.win.Close()
			return
		}
		dialog.ShowConfirm("文件还没保存", g.files.curPath+" 有未保存的改动，仍然关闭？", func(ok bool) {
			if ok {
				g.win.Close()
			}
		}, g.win)
	})
}

// ------------------------------------------------------------ daemon 连接 ----

// ensureClient 复用已有连接，探活失败才重读 daemon.json（daemon 重启可能换了端口）。
// daemon 不在或连不上时，会自动把它拉起来再连——这样双击 GUI 就能用，不必先去终端
// 敲 runlite daemon start。慢的 spawn/等待放锁外，不阻塞 UI 的其它动作。
//
// 探活走带 token 的 Projects 而非免 token 的 /api/health：daemon 重启换 token 后
// 旧 client 的 health 照样通过，会被复用，之后所有带 token 的调用 401，GUI 卡死。
func (g *gui) ensureClient() (*api.Client, error) {
	g.mu.Lock()
	if g.client != nil {
		if _, perr := g.client.Projects(); perr == nil {
			c := g.client
			g.mu.Unlock()
			return c, nil
		}
		g.client = nil
	}
	g.mu.Unlock()

	spawn := g.spawn
	if spawn == nil {
		spawn = daemon.Spawn
	}
	c, err := daemon.Client(runliteCLI(), true, spawn)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	g.client = c
	g.mu.Unlock()
	return c, nil
}

// runliteCLI 找同目录（或 PATH 上）的 runlite.exe 去拉起 daemon。
// GUI 自己的 exe 不是 daemon（runlite-gui.exe 没有 daemon exec 子命令），
// 所以必须用 CLI 二进制；同目录没有就退回 PATH 上的 runlite。
func runliteCLI() string {
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "runlite.exe")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	if p, err := exec.LookPath("runlite"); err == nil {
		return p
	}
	return "runlite"
}

// ---------------------------------------------------------------- 轮询 -------

func (g *gui) pollProjects() {
	for range time.NewTicker(projectsEvery).C {
		if g.busy() {
			continue
		}
		g.refreshProjects()
	}
}

func (g *gui) pollLogs() {
	for range time.NewTicker(logsEvery).C {
		if g.busy() {
			continue
		}
		g.refreshLogs(false)
	}
}

func (g *gui) busy() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.busyAction
}

func (g *gui) refreshProjects() {
	c, err := g.ensureClient()
	var projs []api.ProjectView
	if err == nil {
		projs, err = c.Projects()
	}
	if err != nil {
		fyne.Do(func() { g.showDisconnected(err) })
		return
	}
	g.mu.Lock()
	g.proj = projs
	g.mu.Unlock()
	fyne.Do(func() { g.applyProjects(projs) })
}

// applyProjects (UI)
func (g *gui) applyProjects(projs []api.ProjectView) {
	if g.takeDisconnectRestore() {
		g.win.SetContent(g.root)
	}
	g.list.Refresh()
	g.status.SetText(fmt.Sprintf("daemon 在线：%d 个项目｜每 %v 刷新｜详情与日志都来自 /api，界面不另存事实", len(projs), projectsEvery))
	g.syncSelection(projs)
	go g.refreshGit()
}

// takeDisconnectRestore 报告"上一轮还挂在断连空态上，现在连回来了"，并把标记清掉。
// 只在 UI 线程调用（Fyne 主线程串行，flag 不需要额外加锁）。
func (g *gui) takeDisconnectRestore() bool {
	if !g.disconnected {
		return false
	}
	g.disconnected = false
	return true
}

// showGitTab (UI) 切到 Git 工具窗口并刷新：快捷键触发的动作应该把用户带到
// 那个窗口前，而不是在看不见的地方执行——IDEA 的 Ctrl+K 也会把 Commit 窗口抬起来。
func (g *gui) showGitTab() {
	if g.tabs == nil {
		return
	}
	for _, item := range g.tabs.Items {
		if item.Text == "Git" {
			g.tabs.Select(item)
			return
		}
	}
}

// syncSelection (UI) 按 id 找回选中项。按序号找回会在另一边 add/remove 之后
// 把详情从一个项目跳到另一个项目，而列表看上去"没动"。
// List.Select 对同一个 id 直接返回，所以每轮调用不会反复触发 OnSelected。
func (g *gui) syncSelection(projs []api.ProjectView) {
	g.mu.Lock()
	selID := g.selID
	g.mu.Unlock()
	idx := -1
	for i := range projs {
		if projs[i].ID == selID {
			idx = i
			break
		}
	}
	switch {
	case idx >= 0:
		g.list.Select(idx)
		g.showDetail(projs[idx])
	case len(projs) > 0:
		g.list.Select(0)
		g.showDetail(projs[0])
	default:
		g.list.UnselectAll()
		g.setSelectedID("")
		g.detail.SetText("（还没有项目：点“添加项目…”）")
		g.grid.SetText("")
		g.setModules(nil)
		g.gitPane.reset("")
	}
}

// ---------------------------------------------------------------- 详情 -------

// setSelectedID 只在实际换项目时推进代数。轮询会反复调用 showDetail，
// 若每次都 +1，正在飞的请求会被自己的刷新判成过期，日志永远落不了地。
func (g *gui) setSelectedID(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.selID == id {
		return
	}
	g.selID = id
	g.selEpoch++
}

// viewToken 取"这次异步请求属于哪个上下文"的凭据。
func (g *gui) viewToken() (uint64, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.selEpoch, g.selID
}

// stillCurrent 判断一份异步结果是否仍属于当前上下文：项目没换、代数没动。
// 这是论文里"一次迭代只对一个 resolution 生效"（Thm 71）在客户端的最小实现；
// 丢了它，前一项目的日志/分支/失败摘要会落在新项目的界面上。
func (g *gui) stillCurrent(epoch uint64, id string) bool {
	if id == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.selID == id && g.selEpoch == epoch
}

// applyIfCurrent 只在上下文仍然成立时执行 UI 更新。
func (g *gui) applyIfCurrent(epoch uint64, id string, fn func()) bool {
	if !g.stillCurrent(epoch, id) {
		return false
	}
	fn()
	return true
}

func (g *gui) showDetail(p api.ProjectView) {
	g.setSelectedID(p.ID)

	cfg, ok := g.selectedConfigFor(p)
	if !ok && len(p.Configs) > 0 {
		cfg = p.Configs[0]
	}
	g.mu.Lock()
	g.cfgID = cfg.ID
	g.mu.Unlock()

	g.suppress = true
	g.cfgSelect.SetOptions(configLabels(p.Configs))
	g.cfgSelect.SetSelected(configLabel(cfg))
	g.profSelect.SetOptions(profileLabels(p, cfg))
	g.profSelect.SetSelected(profileLabel(p, cfg))
	g.suppress = false

	if g.git != nil && g.git.IsRepo {
		g.branchSel.SetOptions(g.branchOptions())
		g.branchSel.SetSelected(branchLabel(g.git))
	}
	g.detail.SetText(g.detailFor(p))
	g.setModules(p.Modules)
}

func (g *gui) detailFor(p api.ProjectView) string {
	text := detailText(p)
	var b strings.Builder
	b.WriteString(text)
	cfg, ok := g.selectedConfigFor(p)
	if ok {
		fmt.Fprintf(&b, "\n启动配置: %s\n  任务: %s\n", cfg.Label, cfg.Task)
		if cfg.Module != "" {
			fmt.Fprintf(&b, "  模块: %s\n", cfg.Module)
		}
		if cfg.Profile != "" {
			fmt.Fprintf(&b, "  Profile: %s\n", cfg.Profile)
		}
		if cfg.Build {
			b.WriteString("  一次性任务：退出码 0 = 成功，非 0 = 失败\n")
		}
	}
	if p.RequiredJava > 0 {
		fmt.Fprintf(&b, "\n要求 JDK: %d+\n", p.RequiredJava)
	}
	if g.git != nil && g.git.IsRepo {
		dirty := ""
		if g.git.IsDirty {
			dirty = fmt.Sprintf("（%d 个改动未提交）", g.git.ChangedCount)
		}
		if g.git.IsDetached {
			dirty += "（游离 HEAD）"
		}
		fmt.Fprintf(&b, "Git 分支: %s %s\n", g.git.Branch, dirty)
	}
	if len(p.Modules) > 0 {
		fmt.Fprintf(&b, "子模块: %d 个（左侧可选）\n", len(p.Modules))
	}
	return b.String()
}

// selectedConfigFor 返回当前选中的启动配置；g.cfgID 失效时回落到 active。
func (g *gui) selectedConfigFor(p api.ProjectView) (project.LaunchConfig, bool) {
	g.mu.Lock()
	id := g.cfgID
	g.mu.Unlock()
	for _, c := range p.Configs {
		if c.ID == id {
			return c, true
		}
	}
	for _, c := range p.Configs {
		if c.ID == p.Active {
			return c, true
		}
	}
	if len(p.Configs) > 0 {
		return p.Configs[0], true
	}
	return project.LaunchConfig{}, false
}

func (g *gui) setModules(mods []string) {
	g.mu.Lock()
	g.moduleRows = append([]string(nil), mods...)
	g.mu.Unlock()
	g.modules.Refresh()
	if len(mods) == 0 {
		g.modules.UnselectAll()
	}
}

// selectModule 把一个子模块映射成它自己的启动配置（detect 为可启动模块各生成一条），
// 然后像用户在下拉里点了一样更新详情——jrunner 的"选中模块 → 启动"就是这个动作。
func (g *gui) selectModule(m string) {
	g.mu.Lock()
	g.selModule = m
	sel := g.selID
	g.mu.Unlock()
	p, ok := g.projectByID(sel)
	if !ok {
		return
	}
	for _, c := range p.Configs {
		if c.Module == m && !c.Build {
			g.pickConfig(c, p)
			return
		}
	}
	g.mu.Lock()
	g.cfgID = ""
	g.mu.Unlock()
	g.detail.SetText(g.detailFor(p) + "\n模块 " + m + " 没有检测到 Spring Boot 启动配置，只能看文件或手工 add --cmd")
}

func (g *gui) pickConfig(cfg project.LaunchConfig, p api.ProjectView) {
	g.mu.Lock()
	g.cfgID = cfg.ID
	g.mu.Unlock()
	g.suppress = true
	g.cfgSelect.SetSelected(configLabel(cfg))
	g.profSelect.SetOptions(profileLabels(p, cfg))
	g.profSelect.SetSelected(profileLabel(p, cfg))
	g.suppress = false
	g.detail.SetText(g.detailFor(p))
}

func (g *gui) projectByID(id string) (api.ProjectView, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.proj {
		if p.ID == id {
			return p, true
		}
	}
	return api.ProjectView{}, false
}

func (g *gui) selected() (api.ProjectView, bool) {
	g.mu.Lock()
	id := g.selID
	g.mu.Unlock()
	return g.projectByID(id)
}

// ---- 下拉框回调 ----

func (g *gui) onConfigPicked(label string) {
	if g.suppress || label == "" {
		return
	}
	p, ok := g.selected()
	if !ok {
		return
	}
	for _, c := range p.Configs {
		if configLabel(c) == label {
			g.pickConfig(c, p)
			return
		}
	}
}

func (g *gui) onProfilePicked(label string) {
	if g.suppress || label == "" {
		return
	}
	p, ok := g.selected()
	if !ok {
		return
	}
	profile := ""
	if !strings.HasPrefix(label, followProfileOption) {
		profile = label
	}
	go func() {
		c, err := g.ensureClient()
		if err != nil {
			return
		}
		// 带上自己读到的代数：若别人先改过配置，服务端回 409，界面说明原因并刷新。
		if err := c.SetProfile(p.ID, profile, p.Revision); err != nil {
			fyne.Do(func() {
				g.action.SetText("切换 Profile：" + err.Error())
			})
			g.refreshProjects()
			return
		}
		msg := "Profile 已切换为 " + profile
		if profile == "" {
			msg = "Profile 已改为跟随项目配置"
		}
		fyne.Do(func() { g.action.SetText(msg) })
		g.refreshProjects()
	}()
}

// onBranchPicked 切换分支。失败时把 git 的原始输出原样弹出来（jrunner 同一口径：
// 不把"有会冲突的未提交改动"翻译成"失败了"）。切换成功后重新检测项目：
// 不同分支的模块、JDK、profile 都可能不一样。
func (g *gui) onBranchPicked(label string) {
	if g.suppress || label == "" {
		return
	}
	p, ok := g.selected()
	if !ok {
		return
	}
	branch := label
	if strings.HasPrefix(branch, "detached ") {
		g.action.SetText("游离 HEAD 不能当作分支切换；先在终端里 checkout 一个分支")
		return
	}
	if g.git != nil && branch == g.git.Branch {
		return
	}
	doSwitch := func() {
		go func() {
			c, err := g.ensureClient()
			if err != nil {
				fyne.Do(func() { g.action.SetText("切分支：" + err.Error()) })
				return
			}
			if err := c.GitCheckout(p.ID, branch); err != nil {
				fyne.Do(func() { dialog.ShowError(fmt.Errorf("切换到 %s 失败：\n%w", branch, err), g.win) })
				g.refreshGit()
				return
			}
			fyne.Do(func() { g.action.SetText("已切换到 " + branch) })
			// 切换成功后重新识别项目，再回来读一遍分支状态。
			g.refreshGit()
			g.refreshBranches()
			g.refreshProjects()
		}()
	}
	if g.git != nil && g.git.IsDirty {
		dialog.ShowConfirm("工作区有未提交改动", fmt.Sprintf("切到 %s 可能被 git 拒绝或覆盖改动，继续？", branch), func(ok bool) {
			if ok {
				doSwitch()
			} else if g.git != nil {
				g.suppress = true
				g.branchSel.SetSelected(g.git.Branch)
				g.suppress = false
			}
		}, g.win)
		return
	}
	doSwitch()
}

// ---- git 状态与分支 ----

func (g *gui) refreshGit() {
	epoch, id := g.viewToken()
	g.mu.Lock()
	if g.gitBusy || g.client == nil || id == "" {
		g.mu.Unlock()
		return
	}
	c := g.client
	g.gitBusy = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.gitBusy = false
		g.mu.Unlock()
	}()

	st, err := c.GitStatus(id)
	if !g.stillCurrent(epoch, id) {
		return // 切了项目：这个状态属于上一个项目，丢弃
	}
	if err != nil {
		g.mu.Lock()
		g.git = nil
		g.mu.Unlock()
		return
	}
	g.mu.Lock()
	g.git = st
	g.mu.Unlock()
	fyne.Do(func() {
		g.applyIfCurrent(epoch, id, func() {
			g.suppress = true
			g.branchSel.SetOptions(g.branchOptions())
			g.branchSel.SetSelected(branchLabel(st))
			g.suppress = false
			if p, ok := g.selected(); ok {
				g.detail.SetText(g.detailFor(p))
			}
		})
	})
}

func (g *gui) refreshBranches() {
	epoch, id := g.viewToken()
	g.mu.Lock()
	c := g.client
	g.mu.Unlock()
	if c == nil || id == "" {
		return
	}
	branches, err := c.GitBranches(id)
	if err != nil || !g.stillCurrent(epoch, id) {
		return
	}
	g.mu.Lock()
	g.branches = branches
	g.mu.Unlock()
	fyne.Do(func() {
		g.applyIfCurrent(epoch, id, func() {
			g.suppress = true
			g.branchSel.SetOptions(g.branchOptions())
			if g.git != nil {
				g.branchSel.SetSelected(branchLabel(g.git))
			}
			g.suppress = false
		})
	})
}

func (g *gui) branchOptions() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.git != nil && !g.git.IsRepo {
		return []string{"（不是 git 仓库）"}
	}
	current := ""
	if g.git != nil {
		current = g.git.Branch
	}
	if current == "" && len(g.branches) == 0 {
		return []string{"（不是 git 仓库）"}
	}
	out := make([]string, 0, len(g.branches)+1)
	if current != "" {
		out = append(out, current)
	}
	for _, b := range g.branches {
		if b != current {
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		return []string{"（不是 git 仓库）"}
	}
	return out
}

// branchLabel 是下拉框里显示/选中的值，必须和 Options 里的字符串一模一样，
// 否则 Select.SetSelected 找不到对应项就显示空白。未提交改动用详情里的
// "Git 分支: x（N 个改动未提交）"表达，不拼进这个值。
func branchLabel(st *git.Status) string {
	if st == nil || !st.IsRepo {
		return "（不是 git 仓库）"
	}
	if st.IsDetached {
		return "detached " + st.Branch
	}
	return st.Branch
}

// ---------------------------------------------------------------- 日志 -------

// refreshLogs 取选中项目的日志增量（在 goroutine 里跑）。
// logMu 串行化：轮询、选中、动作收尾都可能触发取数，两次取数并行会把同一批行灌两遍。
func (g *gui) refreshLogs(full bool) {
	g.logMu.Lock()
	defer g.logMu.Unlock()
	g.fetchLogsLocked(full)
}

func (g *gui) fetchLogsLocked(full bool) {
	// 请求发出前先记下"它属于哪个上下文"。响应回来时若用户已经切了项目，
	// 这批行属于上一个项目：直接丢弃，不碰 cursor/lines，更不碰界面。
	epoch, key := g.viewToken()
	if key == "" {
		return
	}
	g.mu.Lock()
	c := g.client
	cur, run := g.cursor, g.curRun
	if full {
		cur, run = 0, ""
	}
	g.mu.Unlock()
	if c == nil {
		return
	}

	resp, err := c.Logs(key, logTailLines, cur, "")
	if !g.stillCurrent(epoch, key) {
		return
	}
	if err != nil {
		// 刚 add 完的项目没有运行记录是正常状态，不该每 0.7s 在状态条上吼一次。
		if !isNotRunning(err) {
			msg := "日志: " + err.Error()
			fyne.Do(func() {
				if g.stillCurrent(epoch, key) {
					g.action.SetText(msg)
				}
			})
		}
		return
	}

	rid := ""
	if resp.Run != nil {
		rid = resp.Run.ID
	}
	g.mu.Lock()
	if rid != run {
		g.curRun, g.cursor = rid, 0
		g.lines = nil
	}
	g.cursor = advanceCursor(resp.Lines, g.cursor)
	g.lines = append(g.lines, resp.Lines...)
	trimLogWindow(&g.lines)
	lines := append([]logs.Line(nil), g.lines...)
	g.mu.Unlock()

	fyne.Do(func() {
		g.applyIfCurrent(epoch, key, func() { g.log.setLines(lines, resp.Run) })
	})
	if resp.Run != nil && resp.Run.State == proc.StateFailed {
		g.fetchFailure(key, resp.Run.ID)
	}
}

// fetchFailure 每失败一次运行只问一次 daemon（提取在服务端做，GUI 不重写一遍规则）。
func (g *gui) fetchFailure(key, runID string) {
	epoch, sel := g.viewToken()
	if sel != key || key == "" {
		return
	}
	g.mu.Lock()
	if g.failureRun == runID {
		g.mu.Unlock()
		return
	}
	g.failureRun = runID
	c := g.client
	g.mu.Unlock()
	if c == nil {
		return
	}
	go func() {
		reason, err := c.FailureReason(key)
		if err != nil {
			return
		}
		fyne.Do(func() {
			g.applyIfCurrent(epoch, key, func() { g.log.setFailure(reason) })
		})
	}()
}

// clearLogs 只清界面窗口；日志文件留在 runs/ 下，runlite logs 仍能翻到。
func (g *gui) clearLogs() {
	g.logMu.Lock()
	g.mu.Lock()
	g.lines = nil
	g.mu.Unlock()
	g.logMu.Unlock()
	g.log.clear()
	g.action.SetText("已清空界面日志（日志文件仍在 daemon 的 runs/ 下）")
}

func (g *gui) refreshTheme() {
	if g.log != nil {
		g.log.rebuild()
	}
	if g.files != nil && g.files.curPath != "" {
		text := g.files.preview.Text()
		g.files.preview.SetText(text)
		applyHighlight(g.files.preview.TextGrid, text, languageFor(g.files.curPath))
	}
}

// ---------------------------------------------------------------- 动作 -------

// act 把一次 daemon 调用丢进 goroutine：wait=true 的启动会阻塞两分钟，
// 放在 UI 线程上等于整个窗口冻住。期间 busyAction 让轮询闭嘴，免得旧结果盖掉新结果。
func (g *gui) act(name string, fn func(*api.Client) (string, error)) {
	if !g.setBusy(true) {
		return
	}
	go func() {
		defer g.setBusy(false)
		fyne.Do(func() { g.action.SetText(name + "：进行中…") })
		c, err := g.ensureClient()
		msg := ""
		if err == nil {
			msg, err = fn(c)
		}
		out := name + "："
		switch {
		case err != nil:
			out += err.Error()
		case msg != "":
			out += msg
		default:
			out += "完成"
		}
		fyne.Do(func() { g.action.SetText(out) })
		g.refreshProjects()
		g.refreshLogs(true)
	}()
}

func (g *gui) setBusy(v bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if v && g.busyAction {
		return false
	}
	g.busyAction = v
	return true
}

func (g *gui) doStart(c *api.Client) (string, error) {
	p, ok := g.selected()
	if !ok {
		return "", errors.New("先在左侧选一个项目")
	}
	// wait=false：启动由 daemon 记账，界面靠轮询看它从 starting 走到 running。
	run, err := c.Start(p.ID, service.StartRequest{Key: p.ID, Config: g.configID()}, false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("已发起 %s（配置 %s，pid %d）", run.Name, orDash(run.ConfigID), run.PID), nil
}

func (g *gui) doStop(c *api.Client) (string, error) {
	p, ok := g.selected()
	if !ok {
		return "", errors.New("先在左侧选一个项目")
	}
	run, err := c.Stop(p.ID, true)
	if err != nil {
		return "", err
	}
	if run.NoOp {
		return "空操作：" + run.Reason, nil
	}
	return fmt.Sprintf("已结束 %s", run.Name), nil
}

func (g *gui) doRestart(c *api.Client) (string, error) {
	p, ok := g.selected()
	if !ok {
		return "", errors.New("先在左侧选一个项目")
	}
	if _, err := c.Stop(p.ID, false); err != nil && !isNotRunning(err) {
		return "", fmt.Errorf("停止阶段失败: %w", err)
	}
	run, err := c.Start(p.ID, service.StartRequest{Key: p.ID, Config: g.configID()}, false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("已重启 %s（pid %d）", run.Name, run.PID), nil
}

// doBuild 是 jrunner 的"打包"按钮：优先 jib 推镜像，没有 jib 就 package/build。
// 选中了子模块就按模块打包。
func (g *gui) doBuild(c *api.Client) (string, error) {
	p, ok := g.selected()
	if !ok {
		return "", errors.New("先在左侧选一个项目")
	}
	g.mu.Lock()
	mod := g.selModule
	g.mu.Unlock()
	target := ""
	if mod != "" {
		target = "module:" + mod
	}
	run, err := c.Build(p.ID, target, false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("已发起打包（%s），看日志等结论", orDash(run.ConfigID)), nil
}

// doRefreshProject 让 daemon 重新识别项目：老注册表没有 modules/profiles 字段，
// 点一下就能把模块列表、profile、jib 配置补回来（端口/profile 的用户改动会保留）。
func (g *gui) doRefreshProject(c *api.Client) (string, error) {
	p, ok := g.selected()
	if !ok {
		return "", errors.New("先在左侧选一个项目")
	}
	np, err := c.Refresh(p.ID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("已重新识别：%d 个模块 / %d 条配置 / %d 个 profile",
		len(np.Modules), len(np.Configs), len(np.Profiles)), nil
}

func (g *gui) askRemove() {
	p, ok := g.selected()
	if !ok {
		g.action.SetText("移除：先在左侧选一个项目")
		return
	}
	msg := fmt.Sprintf("移除 %s？只删注册表里这一条，磁盘上的项目不动，正在运行的进程也不会被结束。", p.Name)
	dialog.ShowConfirm("移除项目", msg, func(yes bool) {
		if !yes {
			return
		}
		g.act("移除", func(c *api.Client) (string, error) {
			return "", c.Remove(p.ID)
		})
	}, g.win)
}

func (g *gui) configID() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfgID
}

// doAdd (UI)
//
// 目录的主路径是"选文件夹"：输入框右侧的文件夹图标拉起目录选择器，选完回填绝对路径。
// 输入框仍可编辑（粘一条路径比在目录树里点六级快），但挂上校验器后空目录不能提交，
// 错误直接显示在表单里，而不是关掉弹窗再在状态条上骂一句。
func (g *gui) doAdd() {
	dir := widget.NewEntry()
	dir.SetPlaceHolder("点右侧文件夹图标选择")
	dir.Validator = func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("先选择项目文件夹")
		}
		return nil
	}
	name := widget.NewEntry()
	name.SetPlaceHolder("留空则用目录名")
	cmd := widget.NewEntry()
	cmd.SetPlaceHolder("留空则自动检测（Maven/Gradle/Node）；填了按自定义命令注册")

	// 选择器入口挂在 Entry 自己的 action item 上，不另占一行：弹窗本来就窄，
	// 再并一个"浏览…"按钮会把输入框挤成一条缝。
	autoName := "" // 上一次自动填进去的名字，用来判断"用户改过没有"
	dir.ActionItem = widget.NewButtonWithIcon("", theme.FolderOpenIcon(), func() {
		picker := dialog.NewFolderOpen(func(lu fyne.ListableURI, err error) {
			switch {
			case err != nil:
				dialog.ShowError(err, g.win)
			case lu == nil: // 取消：保留原来填的内容
			default:
				p := lu.Path()
				dir.SetText(p)
				// 名字留空、或者还是上一次自动填的那个，就跟着目录走；
				// 用户自己敲过的名字不覆盖（否则选第二个目录时名字会停在第一个上）。
				if name.Text == "" || name.Text == autoName {
					autoName = defaultProjectName(p)
					name.SetText(autoName)
				}
			}
		}, g.win)
		picker.Resize(fyne.NewSize(820, 560))
		picker.Show()
	})

	items := []*widget.FormItem{
		widget.NewFormItem("目录", dir),
		widget.NewFormItem("名字", name),
		widget.NewFormItem("自定义命令", cmd),
	}
	d := dialog.NewForm("添加项目", "注册", "取消", items, func(ok bool) {
		if !ok {
			return
		}
		// 正常情况下注册按钮在校验失败时是灰的；这里只是兜底，别把空路径发给 daemon。
		dpath := strings.TrimSpace(dir.Text)
		if dpath == "" {
			g.action.SetText("添加：目录不能为空")
			return
		}
		nm, cm := name.Text, cmd.Text
		g.act("添加", func(c *api.Client) (string, error) {
			pv, err := c.Add(service.AddRequest{Dir: dpath, Name: nm, Cmd: cm})
			if err != nil {
				return "", err
			}
			g.mu.Lock()
			g.selID = pv.ID
			g.mu.Unlock()
			return pv.Name + " 已注册", nil
		})
	}, g.win)
	// 默认宽度按最小尺寸算，三个输入框和占位提示会被截断（实测"留空则…"只剩几个字）；
	// 680 放得下一条完整的 Maven 命令，也还在 1150 宽的主窗口之内。
	d.Resize(fyne.NewSize(680, 300))
	d.Show()
}

// ---------------------------------------------------------------- 断连 -------

// showDisconnected (UI) 把整块内容换成一句明确的话：为什么是空的、怎么恢复。
// 只留一片空白的话，"没有项目"和"没连上 daemon"就分不出来了。
func (g *gui) showDisconnected(err error) {
	g.status.SetText("daemon 未连接")
	if g.disconnected {
		return // 已经挂在空态上了：只更新状态条，不反复重建整块内容
	}
	g.disconnected = true
	msg := "daemon 没有连接\n\n" + err.Error() + "\n\nGUI 已经尝试自动拉起 daemon（跟 runlite daemon start 同一套）。\n还是不行的话：确认 runlite.exe 在同目录或 PATH 上，然后点重试。"
	label := widget.NewLabel(msg)
	label.Wrapping = fyne.TextWrapWord
	retry := widget.NewButton("重试", func() {
		g.mu.Lock()
		g.client = nil
		g.mu.Unlock()
		go g.refreshProjects()
	})
	box := container.NewVBox(container.NewCenter(label), container.NewCenter(retry))
	g.win.SetContent(container.NewPadded(box))
}

// ---------------------------------------------------------------- 小工具 -----

func configLabels(cs []project.LaunchConfig) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, configLabel(c))
	}
	return out
}

// configLabel 让下拉里的每一项既看得懂又唯一：标签 + id。
func configLabel(c project.LaunchConfig) string {
	label := c.Label
	if label == "" {
		label = c.Task
	}
	if label == "" {
		label = c.ID
	}
	if c.Build {
		label += " · 打包"
	}
	return label + "  [" + c.ID + "]"
}

func profileLabels(p api.ProjectView, cfg project.LaunchConfig) []string {
	follow := followProfileOption
	if p.DefaultProfile != "" {
		follow += "（" + p.DefaultProfile + "）"
	}
	out := []string{follow}
	out = append(out, p.Profiles...)
	return out
}

func profileLabel(p api.ProjectView, cfg project.LaunchConfig) string {
	if cfg.Profile == "" {
		if p.DefaultProfile != "" {
			return followProfileOption + "（" + p.DefaultProfile + "）"
		}
		return followProfileOption
	}
	return cfg.Profile
}

// isNotRunning 判断"项目本来就没在跑"。优先 daemon 的机器可读 code；旧 daemon
// 没有 code 字段时按文案兜底。stop 的语义是"确保停下来"，这类错误不该吼用户。
func isNotRunning(err error) bool {
	if err == nil {
		return false
	}
	var he *api.HTTPError
	if errors.As(err, &he) && he.IsCode(api.CodeNotRunning) {
		return true
	}
	if errors.Is(err, proc.ErrNotRunning) {
		return true
	}
	return strings.Contains(err.Error(), "没有在运行") || strings.Contains(err.Error(), "还没有运行记录")
}
