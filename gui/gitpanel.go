package main

// Git 工具窗口：对齐 IntelliJ IDEA 的 Git 工具窗口（Alt+9）与提交窗口（Ctrl+K）。
//
// 结构照着 IDEA 来，不自己发明一套：
//
//	┌ 工具条：刷新 / 暂存 / 取消暂存 / 回滚 · 提交 / 推送 / 更新 / 分支 / 贮藏 / 历史 / 更多… ┐
//	│ 分支 main → origin/main  ↑1 ↓0                                                │
//	│                                                                              │
//	│ Staged Changes (2)     ← 已暂存：取消暂存 / 回滚                              │
//	│  M src/main/java/...                                                          │
//	│                                                                              │
//	│ Unstaged Changes (3)   ← 未暂存：暂存 / 回滚                                  │
//	│  M src/main/resources/application.yml                                         │
//	│  ? notes.txt                                                                  │
//	└──────────────────────────────────────────────────────────────────────────────┘
//
// 选中一行会在下方显示它的 diff（相当于 IDEA 的右侧 diff 面板）。
//
// 所有数据来自 daemon 的 /git/workspace 与 /git/diff；这个窗口不保存任何 git 事实，
// 每次动作成功后重新拉一次——GUI 与 CLI 看到的是同一份状态。

import (
	"fmt"
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/api"
	"runlite/internal/git"
)

// changeRow 是列表里的一行：分组标题（header）或一条改动。
type changeRow struct {
	change git.Change
	header bool   // true 表示这是一条分组标题，如 "已暂存 (2)"
	title  string // 分组标题文本
}

type gitPanel struct {
	g *gui

	branch  *widget.Label
	syncTxt *widget.Label
	status  *widget.Label
	list    *widget.List
	diff    *widget.TextGrid

	rows   []changeRow
	ws     *git.Workspace
	curKey string

	// sel 是当前选中行的下标。Fyne 的 widget.List 没有公开的 Selected()，
	// 只能在 OnSelected 里自己记；-1 表示没有选中。
	sel int

	// 工具条按钮：没有选中项时置灰，避免点了没反应。
	stageBtn   *widget.Button
	unstageBtn *widget.Button
	discardBtn *widget.Button
	commitBtn  *widget.Button
	pushBtn    *widget.Button
	pullBtn    *widget.Button
	stashBtn   *widget.Button
	logBtn     *widget.Button
	refreshBtn *widget.Button
	branchBtn  *widget.Button
	moreBtn    *widget.Button

	root fyne.CanvasObject
}

func newGitPanel(g *gui) *gitPanel {
	p := &gitPanel{g: g, sel: -1}

	p.branch = widget.NewLabel("（未选择项目）")
	p.branch.TextStyle = fyne.TextStyle{Bold: true, Monospace: true}
	p.syncTxt = widget.NewLabel("")
	p.syncTxt.TextStyle = fyne.TextStyle{Monospace: true}
	p.status = widget.NewLabel("")
	p.status.TextStyle = fyne.TextStyle{Monospace: true}

	p.list = widget.NewList(
		func() int { return len(p.rows) },
		func() fyne.CanvasObject {
			l := widget.NewLabel("")
			l.TextStyle = fyne.TextStyle{Monospace: true}
			return l
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id < 0 || id >= len(p.rows) {
				return
			}
			r := p.rows[id]
			l := o.(*widget.Label)
			if r.header {
				l.TextStyle = fyne.TextStyle{Bold: true, Monospace: true}
				l.SetText(r.title)
				return
			}
			l.TextStyle = fyne.TextStyle{Monospace: true}
			l.SetText(changeLabel(r.change))
		})
	p.list.OnSelected = func(id widget.ListItemID) {
		p.sel = int(id)
		if id < 0 || id >= len(p.rows) || p.rows[id].header {
			p.sel = -1
			p.updateButtons()
			return
		}
		p.updateButtons()
		go p.showDiff(p.rows[id].change)
	}
	p.list.OnUnselected = func(widget.ListItemID) {
		p.sel = -1
		p.updateButtons()
	}

	p.diff = widget.NewTextGrid()
	p.diff.ShowLineNumbers = false
	p.diff.ShowWhitespace = false

	p.refreshBtn = widget.NewButtonWithIcon("刷新", theme.ViewRefreshIcon(), func() { go p.refresh() })
	p.stageBtn = widget.NewButtonWithIcon("暂存", theme.ContentAddIcon(), func() {
		p.actSelected("暂存", p.doStage)
	})
	p.unstageBtn = widget.NewButtonWithIcon("取消暂存", theme.ContentRemoveIcon(), func() {
		p.actSelected("取消暂存", p.doUnstage)
	})
	p.discardBtn = widget.NewButtonWithIcon("回滚", theme.ContentUndoIcon(), p.askDiscard)
	p.commitBtn = widget.NewButtonWithIcon("提交…", theme.ConfirmIcon(), p.showCommit)
	p.pushBtn = widget.NewButtonWithIcon("推送", theme.UploadIcon(), func() {
		p.act("推送", func(c *api.Client, key string) (string, error) {
			if err := c.GitPush(key); err != nil {
				return "", err
			}
			return "已推送", nil
		})
	})
	p.pullBtn = widget.NewButtonWithIcon("更新", theme.DownloadIcon(), p.showPull)
	p.stashBtn = widget.NewButtonWithIcon("贮藏…", theme.StorageIcon(), p.showStash)
	p.logBtn = widget.NewButtonWithIcon("历史", theme.HistoryIcon(), p.showLog)
	p.branchBtn = widget.NewButtonWithIcon("分支…", theme.MediaSkipPreviousIcon(), p.showBranch)
	p.moreBtn = widget.NewButtonWithIcon("更多…", theme.MoreHorizontalIcon(), p.showMore)

	toolbar := container.NewVBox(
		container.NewHBox(p.refreshBtn, widget.NewSeparator(),
			p.stageBtn, p.unstageBtn, p.discardBtn, widget.NewSeparator(),
			p.commitBtn, p.pushBtn, p.pullBtn, p.branchBtn, p.stashBtn, p.logBtn, p.moreBtn),
		container.NewHBox(p.branch, p.syncTxt),
	)

	// IDEA 的 Local Changes 是"上列表下 diff"。VSplit 让用户自己拉比例。
	body := container.NewVSplit(
		container.NewBorder(nil, nil, nil, nil, p.list),
		container.NewBorder(nil, nil, nil, nil, container.NewScroll(p.diff)),
	)
	body.SetOffset(0.55)

	p.root = container.NewBorder(toolbar, p.status, nil, nil, body)
	p.updateButtons()
	return p
}

// changeLabel 画一行改动，形状对齐 IDEA：状态字母 + 路径。
//
//	M modified / A added / D deleted / R renamed / C copied / ? untracked / ! conflict
func changeLabel(c git.Change) string {
	mark := "M"
	switch c.Status {
	case "added":
		mark = "A"
	case "deleted":
		mark = "D"
	case "renamed":
		mark = "R"
	case "copied":
		mark = "C"
	case "untracked":
		mark = "?"
	case "conflict":
		mark = "!"
	}
	path := c.Path
	if c.OldPath != "" {
		path = c.OldPath + " → " + c.Path
	}
	return fmt.Sprintf("  %s  %s", mark, path)
}

// reset 切项目：清空列表与 diff，等下一次 refresh 填新项目的数据。
func (p *gitPanel) reset(key string) {
	p.curKey = key
	p.ws = nil
	p.rows = nil
	p.sel = -1
	p.list.UnselectAll()
	p.list.Refresh()
	p.branch.SetText("（未选择项目）")
	p.syncTxt.SetText("")
	p.status.SetText("")
	p.diff.SetText("")
	p.updateButtons()
}

// refresh 重新拉工作区状态并按 IDEA 的分组规则摊平成列表行。
func (p *gitPanel) refresh() {
	key := p.curKey
	if key == "" {
		return
	}
	c, err := p.g.ensureClient()
	if err != nil {
		fyne.Do(func() {
			if p.curKey == key {
				p.status.SetText("daemon 未连接：" + err.Error())
			}
		})
		return
	}
	ws, err := c.GitWorkspace(key)
	if err != nil {
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			p.status.SetText("读 Git 状态失败：" + err.Error())
			p.branch.SetText("（不是 git 仓库）")
			p.ws, p.rows, p.sel = nil, nil, -1
			p.list.Refresh()
			p.updateButtons()
		})
		return
	}
	fyne.Do(func() {
		if p.curKey != key {
			return // 用户已经切走：这份状态属于上一个项目
		}
		p.apply(ws)
	})
}

// apply (UI) 把工作区状态画到界面上。
func (p *gitPanel) apply(ws *git.Workspace) {
	p.ws = ws
	p.branch.SetText(ws.Branch)

	// 与 IDEA 的标题区一致：分支 → upstream，带 ahead/behind 计数。
	sync := ""
	if ws.Upstream != "" {
		sync = " → " + ws.Upstream
		if ws.Ahead > 0 {
			sync += fmt.Sprintf("  ↑%d", ws.Ahead)
		}
		if ws.Behind > 0 {
			sync += fmt.Sprintf("  ↓%d", ws.Behind)
		}
	} else if ws.Branch != "" {
		sync = "（没有 upstream，推送时会自动建立）"
	}
	if ws.Operation != "" {
		// IDEA 在标题区显示 "Merging" / "Rebasing"，并给出 Abort 入口（更多… 里）。
		sync += "  · " + operationLabel(ws.Operation) + "进行中（可在“更多…”中中止）"
	}
	p.syncTxt.SetText(sync)

	var staged, unstaged []git.Change
	for _, ch := range ws.Changes {
		if ch.Staged {
			staged = append(staged, ch)
		} else {
			unstaged = append(unstaged, ch)
		}
	}
	rows := make([]changeRow, 0, len(ws.Changes)+2)
	if len(staged) > 0 {
		rows = append(rows, changeRow{header: true, title: fmt.Sprintf("已暂存 (%d)", len(staged))})
		for _, ch := range staged {
			rows = append(rows, changeRow{change: ch})
		}
	}
	if len(unstaged) > 0 {
		rows = append(rows, changeRow{header: true, title: fmt.Sprintf("未暂存 (%d)", len(unstaged))})
		for _, ch := range unstaged {
			rows = append(rows, changeRow{change: ch})
		}
	}
	if len(rows) == 0 {
		rows = append(rows, changeRow{header: true, title: "工作区干净"})
	}
	// 刷新是周期性的（项目轮询会顺带拉一次工作区），不能把用户的选择清掉：
	// 否则每隔一两秒选中行就消失，暂存/提交按钮跟着变灰——测试里表现为"偶发失败"，
	// 真实使用里是没法操作。按路径 + 暂存状态恢复选中；找不到再退回同名文件。
	prevPath, prevStaged := "", false
	if ch, ok := p.selectedChange(); ok {
		prevPath, prevStaged = ch.Path, ch.Staged
	}
	p.rows = rows
	p.list.Refresh()
	restored := -1
	if prevPath != "" {
		for i, r := range rows {
			if !r.header && r.change.Path == prevPath && r.change.Staged == prevStaged {
				restored = i
				break
			}
		}
		if restored < 0 {
			for i, r := range rows {
				if !r.header && r.change.Path == prevPath {
					restored = i
					break
				}
			}
		}
	}
	if restored >= 0 {
		p.sel = restored
		p.list.Select(restored)
	} else {
		p.sel = -1
		p.list.UnselectAll()
	}

	summary := fmt.Sprintf("%d 个已暂存 · %d 个未暂存", ws.Staged, ws.Unstaged)
	if ws.Untracked > 0 {
		summary += fmt.Sprintf(" · %d 个未跟踪", ws.Untracked)
	}
	if ws.Conflicts > 0 {
		summary += fmt.Sprintf(" · %d 个冲突（先解决再提交）", ws.Conflicts)
	}
	p.status.SetText(summary)
	p.updateButtons()
}

// selectedChange 返回当前选中的改动；选中的是分组标题或没选中时返回 false。
func (p *gitPanel) selectedChange() (git.Change, bool) {
	id := p.sel
	if id < 0 || id >= len(p.rows) {
		return git.Change{}, false
	}
	r := p.rows[id]
	if r.header {
		return git.Change{}, false
	}
	return r.change, true
}

// updateButtons 按"有没有东西可操作"置灰按钮：IDEA 同样会禁用无效动作。
func (p *gitPanel) updateButtons() {
	if p.stageBtn == nil {
		return // 构造期间第一次调用，按钮还没建好
	}
	for _, b := range []*widget.Button{
		p.stageBtn, p.unstageBtn, p.discardBtn, p.commitBtn,
		p.pushBtn, p.pullBtn, p.stashBtn, p.logBtn, p.refreshBtn, p.branchBtn, p.moreBtn,
	} {
		b.Disable()
	}
	if p.curKey == "" {
		return
	}
	p.refreshBtn.Enable()
	p.branchBtn.Enable()
	p.moreBtn.Enable()
	if p.ws != nil {
		p.stashBtn.Enable()
		p.logBtn.Enable()
		p.pushBtn.Enable()
		p.pullBtn.Enable()
		if len(p.ws.Changes) > 0 {
			p.commitBtn.Enable()
		}
	}
	ch, has := p.selectedChange()
	if !has {
		return
	}
	p.discardBtn.Enable()
	if ch.Staged {
		p.unstageBtn.Enable()
	} else {
		p.stageBtn.Enable()
	}
}

// showDiff 拉一个文件的 diff 填进下方网格。staged 决定看暂存区还是工作区。
func (p *gitPanel) showDiff(ch git.Change) {
	key := p.curKey
	c, err := p.g.ensureClient()
	if err != nil {
		return
	}
	diff, err := c.GitDiff(key, ch.Path, ch.Staged)
	fyne.Do(func() {
		if p.curKey != key {
			return
		}
		if err != nil {
			p.diff.SetText("读 diff 失败：" + err.Error())
			return
		}
		if strings.TrimSpace(diff) == "" {
			if ch.Status == "untracked" {
				p.diff.SetText(ch.Path + " 是未跟踪文件：暂存后才能看到 diff")
			} else {
				p.diff.SetText(ch.Path + " 没有可显示的差异")
			}
			return
		}
		p.diff.SetText(diff)
	})
}

// doStage / doUnstage 是"对选中的一行做动作"的两个实现。
func (p *gitPanel) doStage(c *api.Client, key string) (string, error) {
	ch, ok := p.selectedChange()
	if !ok {
		return "", fmt.Errorf("先选一个文件")
	}
	if err := c.GitStage(key, []string{ch.Path}); err != nil {
		return "", err
	}
	return "已暂存 " + ch.Path, nil
}

func (p *gitPanel) doUnstage(c *api.Client, key string) (string, error) {
	ch, ok := p.selectedChange()
	if !ok {
		return "", fmt.Errorf("先选一个文件")
	}
	if err := c.GitUnstage(key, []string{ch.Path}); err != nil {
		return "", err
	}
	return "已取消暂存 " + ch.Path, nil
}

// actSelected 把选中行的动作丢到后台跑，成功后刷新工作区。
func (p *gitPanel) actSelected(name string, fn func(*api.Client, string) (string, error)) {
	ch, ok := p.selectedChange()
	if !ok {
		p.status.SetText(name + "：先选一个文件")
		return
	}
	key, path := p.curKey, ch.Path
	go func() {
		c, err := p.g.ensureClient()
		var msg string
		if err == nil {
			msg, err = fn(c, key)
		}
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if err != nil {
				p.status.SetText(name + " " + path + " 失败：" + err.Error())
				p.g.action.SetText(name + "：" + err.Error())
				return
			}
			p.status.SetText(msg)
			p.g.action.SetText(name + "：" + msg)
		})
		if err != nil {
			return
		}
		p.refresh()
		p.g.refreshGit()
	}()
}

// act 是"不针对单个文件"的动作（推送 / 更新 / 合并）。
func (p *gitPanel) act(name string, fn func(*api.Client, string) (string, error)) {
	key := p.curKey
	if key == "" {
		p.status.SetText(name + "：先选一个项目")
		return
	}
	go func() {
		c, err := p.g.ensureClient()
		var msg string
		if err == nil {
			msg, err = fn(c, key)
		}
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if err != nil {
				// git 的原始报错原样展示：IDEA 也是把 stderr 摆出来，而不是"失败了"。
				p.status.SetText(name + " 失败：" + err.Error())
				dialog.ShowError(fmt.Errorf("%s 失败：\n%w", name, err), p.g.win)
				return
			}
			p.status.SetText(msg)
			p.g.action.SetText(name + "：" + msg)
		})
		p.refresh()
		p.g.refreshGit()
	}()
}

// askDiscard 回滚选中文件的改动。这是不可撤回的操作，先问清楚。
func (p *gitPanel) askDiscard() {
	ch, ok := p.selectedChange()
	if !ok {
		p.status.SetText("回滚：先选一个文件")
		return
	}
	what := "未提交改动"
	if ch.Status == "untracked" {
		what = "未跟踪文件（会被删除）"
	}
	dialog.ShowConfirm("回滚改动",
		fmt.Sprintf("回滚 %s 的%s？\n\n这个操作无法撤回。", ch.Path, what),
		func(yes bool) {
			if !yes {
				return
			}
			key, path := p.curKey, ch.Path
			go func() {
				c, err := p.g.ensureClient()
				if err == nil {
					err = c.GitDiscard(key, []string{path})
				}
				fyne.Do(func() {
					if p.curKey != key {
						return
					}
					if err != nil {
						p.status.SetText("回滚失败：" + err.Error())
						p.g.action.SetText("回滚：" + err.Error())
						return
					}
					p.status.SetText("已回滚 " + path)
					p.g.action.SetText("回滚：" + path)
				})
				p.refresh()
				p.g.refreshGit()
			}()
		}, p.g.win)
}

// showCommit 是 IDEA 的 Commit Changes（Ctrl+K）：勾选要提交的文件 + 填信息。
//
// IDEA 的提交窗口默认把已暂存的内容带进来。这里用复选框列出全部改动，默认勾上
// "已暂存的"（工作区里没暂存的要用户自己勾），提交前把勾选的都 add 一遍——
// 这样不需要用户先在自己的 Git 窗口里手动暂存。
func (p *gitPanel) showCommit() {
	key := p.curKey
	if key == "" || p.ws == nil {
		p.status.SetText("提交：先选一个项目")
		return
	}

	message := widget.NewMultiLineEntry()
	message.SetPlaceHolder("提交信息")
	message.Wrapping = fyne.TextWrapWord
	message.Resize(fyne.NewSize(560, 90))

	type pick struct {
		path string
		box  *widget.Check
	}
	var picks []pick
	box := container.NewVBox()
	staged := 0
	for _, ch := range p.ws.Changes {
		if ch.Status == "conflict" {
			continue // 冲突文件不能直接提交
		}
		c := widget.NewCheck(changeLabel(ch), nil)
		// 已暂存的默认勾上：和 IDEA 打开提交窗口时预填暂存区的行为一致。
		if ch.Staged {
			c.SetChecked(true)
			staged++
		}
		picks = append(picks, pick{path: ch.Path, box: c})
		box.Add(c)
	}
	if len(picks) == 0 {
		p.status.SetText("没有可提交的改动" + conflictHint(p.ws))
		return
	}

	amend := widget.NewCheck("修订上一次提交（Amend）", nil)
	hint := widget.NewLabel(fmt.Sprintf("共 %d 个改动（%d 个已暂存）。提交前会把勾选项加入暂存区。", len(picks), staged))
	hint.Wrapping = fyne.TextWrapWord

	form := dialog.NewForm("提交改动", "提交", "取消", []*widget.FormItem{
		{Widget: hint},
		{Widget: container.NewVScroll(box)}, // 改动多时能滚
		{Widget: amend},
		widget.NewFormItem("提交信息", message),
	}, func(ok bool) {
		if !ok {
			return
		}
		msg := strings.TrimSpace(message.Text)
		if msg == "" {
			p.status.SetText("提交已取消：提交信息不能为空")
			return
		}
		var paths []string
		for _, pk := range picks {
			if pk.box.Checked {
				paths = append(paths, pk.path)
			}
		}
		if len(paths) == 0 {
			p.status.SetText("提交已取消：没有勾选任何文件")
			return
		}
		p.execCommit(key, msg, paths, amend.Checked)
	}, p.g.win)
	form.Resize(fyne.NewSize(660, 520))
	form.Show()
}

// conflictHint 在有冲突时补一句：提交按钮被禁用是因为冲突没解决，不是坏了。
func conflictHint(ws *git.Workspace) string {
	if ws != nil && ws.Conflicts > 0 {
		return fmt.Sprintf("（%d 个文件冲突，先解决冲突再提交）", ws.Conflicts)
	}
	return ""
}

// execCommit 先暂存勾选的文件再提交：一次动作里两步，失败时说清是哪一步。
func (p *gitPanel) execCommit(key, msg string, paths []string, amend bool) {
	go func() {
		c, err := p.g.ensureClient()
		var status string
		if err == nil {
			if err = c.GitStage(key, paths); err != nil {
				err = fmt.Errorf("暂存失败：%w", err)
			} else if err = c.GitCommit(key, msg, amend); err != nil {
				err = fmt.Errorf("提交失败：%w", err)
			} else {
				status = fmt.Sprintf("已提交 %d 个文件：%s", len(paths), firstLine(msg))
			}
		}
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if err != nil {
				p.status.SetText(err.Error())
				dialog.ShowError(err, p.g.win)
				return
			}
			p.status.SetText(status)
			p.g.action.SetText("提交：" + status)
		})
		p.refresh()
		p.g.refreshGit()
		if err == nil {
			go p.g.refreshProjects()
		}
	}()
}

// firstLine 取提交信息第一行，用于状态条（多行信息全塞进去会溢出）。
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

// showPull 是 IDEA 的 Update Project（Ctrl+T）：合并式还是变基式。
func (p *gitPanel) showPull() {
	key := p.curKey
	if key == "" {
		p.status.SetText("更新：先选一个项目")
		return
	}
	rebase := widget.NewCheck("用变基（--rebase）而不是合并", nil)
	hint := widget.NewLabel("更新当前分支：从 upstream 拉取并合并。" +
		"\n工作区有未提交改动时 git 可能拒绝，会原样返回它的报错。")
	hint.Wrapping = fyne.TextWrapWord
	form := dialog.NewForm("更新项目", "更新", "取消", []*widget.FormItem{
		{Widget: hint},
		{Widget: rebase},
	}, func(ok bool) {
		if !ok {
			return
		}
		strategy := ""
		if rebase.Checked {
			strategy = "rebase"
		}
		p.act("更新", func(c *api.Client, k string) (string, error) {
			if err := c.GitPull(k, strategy); err != nil {
				return "", err
			}
			return "已更新", nil
		})
	}, p.g.win)
	form.Resize(fyne.NewSize(520, 240))
	form.Show()
}

// showStash 是 IDEA 的 Shelf/Stash 面板。
func (p *gitPanel) showStash() {
	key := p.curKey
	if key == "" {
		p.status.SetText("贮藏：先选一个项目")
		return
	}
	msg := widget.NewEntry()
	msg.SetPlaceHolder("可选：贮藏说明")

	list := widget.NewLabel("读取中…")
	list.TextStyle = fyne.TextStyle{Monospace: true}
	list.Wrapping = fyne.TextWrapWord

	action := widget.NewSelect([]string{"贮藏当前改动", "应用最新（apply）", "弹出最新（pop）", "删除最新（drop）"}, nil)
	action.SetSelected("贮藏当前改动")

	reload := func() {
		go func() {
			c, err := p.g.ensureClient()
			if err != nil {
				fyne.Do(func() { list.SetText("daemon 未连接：" + err.Error()) })
				return
			}
			stashes, err := c.GitStashes(key)
			fyne.Do(func() {
				if p.curKey != key {
					return
				}
				if err != nil {
					list.SetText("读贮藏失败：" + err.Error())
					return
				}
				if len(stashes) == 0 {
					list.SetText("没有贮藏")
					return
				}
				var b strings.Builder
				for _, s := range stashes {
					fmt.Fprintf(&b, "%s  %s\n", s.Ref, s.Message)
				}
				list.SetText(strings.TrimRight(b.String(), "\n"))
			})
		}()
	}
	reload()

	form := dialog.NewForm("贮藏", "执行", "关闭", []*widget.FormItem{
		{Widget: list},
		widget.NewFormItem("动作", action),
		widget.NewFormItem("说明", msg),
	}, func(ok bool) {
		if !ok {
			return
		}
		var act, ref string
		switch action.Selected {
		case "贮藏当前改动":
			act, ref = "push", ""
		case "应用最新（apply）":
			act, ref = "apply", "stash@{0}"
		case "弹出最新（pop）":
			act, ref = "pop", "stash@{0}"
		case "删除最新（drop）":
			act, ref = "drop", "stash@{0}"
		}
		go func() {
			c, err := p.g.ensureClient()
			if err == nil {
				err = c.GitStash(key, act, ref, msg.Text)
			}
			fyne.Do(func() {
				if p.curKey != key {
					return
				}
				if err != nil {
					p.status.SetText("贮藏失败：" + err.Error())
					dialog.ShowError(err, p.g.win)
					return
				}
				p.status.SetText("贮藏：" + action.Selected)
			})
			p.refresh()
			p.g.refreshGit()
		}()
	}, p.g.win)
	form.Resize(fyne.NewSize(620, 380))
	form.Show()
}

// showLog 是 IDEA 的 Git Log：提交列表 + 选中提交的动作。IDEA 的 Log 右键菜单
// 里最常用的几项（详情 / 查看 diff / 拣选 / 回退 / 重置 / 检出）都在这里。
func (p *gitPanel) showLog() {
	key := p.curKey
	if key == "" {
		p.status.SetText("历史：先选一个项目")
		return
	}
	rows := []string{"读取中…"}
	commits := []git.CommitEntry{}
	sel := -1
	view := widget.NewTextGrid()
	view.SetText("选中一条提交后点「查看 diff」")

	list := widget.NewList(
		func() int { return len(rows) },
		func() fyne.CanvasObject {
			l := widget.NewLabel("")
			l.TextStyle = fyne.TextStyle{Monospace: true}
			return l
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id >= 0 && id < len(rows) {
				o.(*widget.Label).SetText(rows[id])
			}
		})
	list.OnSelected = func(id widget.ListItemID) { sel = int(id) }
	list.OnUnselected = func(widget.ListItemID) { sel = -1 }

	pick := func() (string, bool) {
		if sel < 0 || sel >= len(commits) {
			p.status.SetText("先在历史里选一条提交")
			return "", false
		}
		return commits[sel].Hash, true
	}

	toolbar := container.NewHBox(
		widget.NewButton("提交详情", func() {
			hash, ok := pick()
			if !ok {
				return
			}
			p.showCommitDetail(key, hash)
		}),
		widget.NewButton("查看 diff", func() {
			hash, ok := pick()
			if !ok {
				return
			}
			go func() {
				c, err := p.g.ensureClient()
				var text string
				if err != nil {
					text = "daemon 未连接：" + err.Error()
				} else if d, derr := c.GitCommitDiff(key, hash, ""); derr != nil {
					text = "读 diff 失败：" + derr.Error()
				} else if strings.TrimSpace(d) == "" {
					text = "这条提交没有差异"
				} else {
					text = d
				}
				fyne.Do(func() {
					if p.curKey == key {
						view.SetText(text)
					}
				})
			}()
		}),
		widget.NewButton("拣选到当前分支", func() {
			hash, ok := pick()
			if !ok {
				return
			}
			p.showCherryPickFor(hash)
		}),
		widget.NewButton("回退提交", func() {
			hash, ok := pick()
			if !ok {
				return
			}
			p.showRevertFor(hash)
		}),
		widget.NewButton("重置到这里", func() {
			hash, ok := pick()
			if !ok {
				return
			}
			p.showResetFor(hash)
		}),
		widget.NewButton("检出（游离 HEAD）", func() {
			hash, ok := pick()
			if !ok {
				return
			}
			dialog.ShowConfirm("检出提交", "以游离 HEAD 检出 "+hash+"？", func(yes bool) {
				if !yes {
					return
				}
				p.act("检出提交", func(c *api.Client, k string) (string, error) {
					if err := c.GitCheckoutRevision(k, hash); err != nil {
						return "", err
					}
					return "已检出 " + hash, nil
				})
			}, p.g.win)
		}),
	)

	go func() {
		c, err := p.g.ensureClient()
		if err != nil {
			fyne.Do(func() {
				if p.curKey == key {
					rows = []string{"daemon 未连接：" + err.Error()}
					list.Refresh()
				}
			})
			return
		}
		loaded, cerr := c.GitLog(key, 200)
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if cerr != nil {
				rows = []string{"读历史失败：" + cerr.Error()}
				list.Refresh()
				return
			}
			commits = loaded
			rows = make([]string, 0, len(commits))
			for _, cm := range commits {
				h := cm.Hash
				if len(h) > 8 {
					h = h[:8]
				}
				rows = append(rows, fmt.Sprintf("%s  %s  %-12s %s", h, cm.Date, truncateName(cm.Author, 12), cm.Subject))
			}
			if len(rows) == 0 {
				rows = []string{"还没有提交"}
			}
			list.Refresh()
		})
	}()

	body := container.NewVSplit(list, container.NewScroll(view))
	body.SetOffset(0.55)
	d := dialog.NewCustom("提交历史", "关闭",
		container.NewBorder(toolbar, nil, nil, nil, body), p.g.win)
	d.Resize(fyne.NewSize(980, 620))
	d.Show()
}

// truncateName 把过长的作者名截到固定宽度，保证列对齐。
func truncateName(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// showBranch 是 IDEA 的分支菜单：新建 / 切换 / 删除 / 合并。
func (p *gitPanel) showBranch() {
	key := p.curKey
	if key == "" {
		p.status.SetText("分支：先选一个项目")
		return
	}
	go func() {
		c, err := p.g.ensureClient()
		if err != nil {
			fyne.Do(func() { p.status.SetText("daemon 未连接：" + err.Error()) })
			return
		}
		branches, berr := c.GitBranches(key)
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if berr != nil {
				p.status.SetText("读分支失败：" + berr.Error())
				dialog.ShowError(berr, p.g.win)
				return
			}
			p.branchDialog(key, c, branches)
		})
	}()
}

// branchDialog (UI) 列出分支并给出新建/切换/删除/合并入口。
func (p *gitPanel) branchDialog(key string, c *api.Client, branches []string) {
	sorted := append([]string(nil), branches...)
	sort.Strings(sorted)

	current := ""
	if p.ws != nil {
		current = p.ws.Branch
	}
	rows := make([]string, 0, len(sorted))
	for _, b := range sorted {
		mark := "  "
		if b == current {
			mark = "* "
		}
		rows = append(rows, mark+b)
	}
	if len(rows) == 0 {
		rows = []string{"（没有本地分支）"}
	}

	sel := -1 // widget.List 没有 Selected()，自己记当前选中的下标
	list := widget.NewList(
		func() int { return len(sorted) },
		func() fyne.CanvasObject { return widget.NewLabel("") },
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id >= 0 && id < len(rows) {
				o.(*widget.Label).SetText(rows[id])
			}
		})
	list.OnSelected = func(id widget.ListItemID) { sel = int(id) }
	list.OnUnselected = func(widget.ListItemID) { sel = -1 }

	newName := widget.NewEntry()
	newName.SetPlaceHolder("新分支名（基于当前 HEAD）")

	pickBranch := func() (string, bool) {
		if sel < 0 || sel >= len(sorted) {
			p.status.SetText("先选一个分支")
			return "", false
		}
		return sorted[sel], true
	}

	actions := container.NewHBox(
		widget.NewButton("切换到选中", func() {
			branch, ok := pickBranch()
			if !ok {
				return
			}
			p.act("切换分支", func(cl *api.Client, k string) (string, error) {
				if branch == current {
					return "已经在该分支上", nil
				}
				if err := cl.GitCheckout(k, branch); err != nil {
					return "", err
				}
				return "已切换到 " + branch, nil
			})
		}),
		widget.NewButton("删除选中", func() {
			branch, ok := pickBranch()
			if !ok {
				return
			}
			if branch == current {
				p.status.SetText("不能删除当前分支")
				return
			}
			dialog.ShowConfirm("删除分支", "删除本地分支 "+branch+"？（未合并时会失败）", func(yes bool) {
				if !yes {
					return
				}
				go func() {
					err := c.GitDeleteBranch(key, branch, false)
					fyne.Do(func() {
						if p.curKey != key {
							return
						}
						if err != nil {
							dialog.ShowError(fmt.Errorf("删除 %s 失败：\n%w", branch, err), p.g.win)
							return
						}
						p.status.SetText("已删除分支 " + branch)
					})
					p.refresh()
					p.g.refreshGit()
				}()
			}, p.g.win)
		}),
		widget.NewButton("合并到当前", func() {
			branch, ok := pickBranch()
			if !ok {
				return
			}
			p.act("合并分支", func(cl *api.Client, k string) (string, error) {
				if err := cl.GitMerge(k, branch); err != nil {
					return "", err
				}
				return "已合并 " + branch, nil
			})
		}),
	)

	create := container.NewHBox(newName, widget.NewButton("新建并切换", func() {
		name := strings.TrimSpace(newName.Text)
		if name == "" {
			p.status.SetText("新分支名不能为空")
			return
		}
		p.act("新建分支", func(cl *api.Client, k string) (string, error) {
			if err := cl.GitCreateBranch(k, name, ""); err != nil {
				return "", err
			}
			return "已新建并切换到 " + name, nil
		})
	}))

	content := container.NewBorder(
		container.NewVBox(
			widget.NewLabelWithStyle("本地分支", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			list, create, actions),
		nil, nil, nil,
		nil)

	d := dialog.NewCustom("分支", "关闭", content, p.g.win)
	d.Resize(fyne.NewSize(560, 480))
	d.Show()
}

// operationLabel 把 daemon 报的进行中操作翻成界面文案。
func operationLabel(op string) string {
	switch op {
	case "merge":
		return "合并"
	case "rebase":
		return "变基"
	case "cherry-pick":
		return "拣选"
	case "revert":
		return "回退"
	default:
		return op
	}
}

// sideLabel 把 ours/theirs 翻成界面文案。
func sideLabel(side string) string {
	if side == "theirs" {
		return "对方（theirs）"
	}
	return "我方（ours）"
}

// showMore 是 Git 工具窗口的"更多…"菜单：把 IDEA 里不在主工具条上的动作收进来。
func (p *gitPanel) showMore() {
	key := p.curKey
	if key == "" {
		p.status.SetText("先选一个项目")
		return
	}
	buttons := []fyne.CanvasObject{
		widget.NewButton("拉取（fetch）", func() {
			p.act("拉取", func(c *api.Client, k string) (string, error) {
				if err := c.GitFetch(k); err != nil {
					return "", err
				}
				return "已拉取远端引用", nil
			})
		}),
		widget.NewButton("强制推送", p.askForcePush),
		widget.NewButton("变基到…", p.showRebase),
		widget.NewButton("中止进行中的操作", p.askAbort),
		widget.NewButton("拣选提交…", func() { p.showCherryPickFor("") }),
		widget.NewButton("回退提交…", func() { p.showRevertFor("") }),
		widget.NewButton("重置到提交…", func() { p.showResetFor("") }),
		widget.NewButton("重命名当前分支…", p.showRenameBranch),
		widget.NewButton("标签…", p.showTags),
		widget.NewButton("远端…", p.showRemotes),
		widget.NewButton("追溯（blame）", p.showBlameSelected),
		widget.NewButton("文件历史", p.showFileLogSelected),
		widget.NewButton("解决冲突：采用我方", func() { p.resolveSelected("ours") }),
		widget.NewButton("解决冲突：采用对方", func() { p.resolveSelected("theirs") }),
		widget.NewButton("解决冲突：逐块选择…", p.resolveBlocksSelected),
		widget.NewButton("与某版本比较…", p.showCompare),
		widget.NewButton("提交图…", p.showGraph),
		widget.NewButton("变更列表…", p.showChangelists),
	}

	hint := "IDEA 的 Git 菜单里不在主工具条上的动作。针对文件的按钮先在列表里选中一行；“变更列表”按 IDEA 的 changelist 分组并提交。"
	content := container.NewVBox(
		widget.NewLabelWithStyle(hint, fyne.TextAlignLeading, fyne.TextStyle{}),
		container.NewGridWithColumns(3, buttons...),
	)
	d := dialog.NewCustom("Git 更多操作", "关闭", content, p.g.win)
	d.Resize(fyne.NewSize(680, 400))
	d.Show()
}

// askForcePush 是强制推送：先确认，再用 --force-with-lease。
func (p *gitPanel) askForcePush() {
	key := p.curKey
	if key == "" {
		p.status.SetText("强制推送：先选一个项目")
		return
	}
	dialog.ShowConfirm("强制推送",
		"用 --force-with-lease 覆盖远端分支？\n\n远端在你上次拉取后前进过时会失败（这是保护，不是 bug）。",
		func(yes bool) {
			if !yes {
				return
			}
			p.act("强制推送", func(c *api.Client, k string) (string, error) {
				if err := c.GitPushWith(k, true, false); err != nil {
					return "", err
				}
				return "已强制推送", nil
			})
		}, p.g.win)
}

// showRebase 是 IDEA Branches 的 Rebase Current onto Selected。
func (p *gitPanel) showRebase() {
	key := p.curKey
	if key == "" {
		p.status.SetText("变基：先选一个项目")
		return
	}
	onto := widget.NewEntry()
	onto.SetPlaceHolder("目标分支，如 main 或 origin/main")
	hint := widget.NewLabel("把当前分支的提交重新应用到目标分支之上（git rebase）。冲突时用“更多… → 中止”。")
	hint.Wrapping = fyne.TextWrapWord

	go func() {
		c, err := p.g.ensureClient()
		var branches []string
		if err == nil {
			branches, _ = c.GitBranches(key)
		}
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			items := []*widget.FormItem{{Widget: hint}, widget.NewFormItem("目标分支", onto)}
			if len(branches) > 0 {
				picker := widget.NewSelect(branches, func(v string) { onto.SetText(v) })
				items = append(items, widget.NewFormItem("从分支列表选择", picker))
			}
			form := dialog.NewForm("变基", "变基", "取消", items, func(ok bool) {
				if !ok {
					return
				}
				target := strings.TrimSpace(onto.Text)
				if target == "" {
					p.status.SetText("变基：目标分支不能为空")
					return
				}
				p.act("变基", func(cl *api.Client, k string) (string, error) {
					if err := cl.GitRebase(k, target); err != nil {
						return "", err
					}
					return "已变基到 " + target, nil
				})
			}, p.g.win)
			form.Resize(fyne.NewSize(580, 300))
			form.Show()
		})
	}()
}

// askAbort 中止进行中的 merge / rebase / cherry-pick / revert。
func (p *gitPanel) askAbort() {
	key := p.curKey
	if key == "" {
		p.status.SetText("中止：先选一个项目")
		return
	}
	op := ""
	if p.ws != nil {
		op = p.ws.Operation
	}
	what := "当前进行中的操作"
	if op != "" {
		what = operationLabel(op)
	}
	dialog.ShowConfirm("中止操作",
		fmt.Sprintf("中止%s并回到操作前的状态？", what),
		func(yes bool) {
			if !yes {
				return
			}
			p.act("中止", func(c *api.Client, k string) (string, error) {
				if err := c.GitAbort(k, op); err != nil {
					return "", err
				}
				return "已中止", nil
			})
		}, p.g.win)
}

// showCherryPickFor 拣选一个（或空格分隔的多个）提交。
func (p *gitPanel) showCherryPickFor(hash string) {
	key := p.curKey
	if key == "" {
		p.status.SetText("拣选：先选一个项目")
		return
	}
	entry := widget.NewEntry()
	entry.SetText(hash)
	entry.SetPlaceHolder("提交 hash（多个用空格分隔）")
	hint := widget.NewLabel("把提交复制到当前分支（git cherry-pick），按给定顺序应用。")
	hint.Wrapping = fyne.TextWrapWord
	form := dialog.NewForm("拣选提交", "拣选", "取消", []*widget.FormItem{
		{Widget: hint},
		widget.NewFormItem("提交", entry),
	}, func(ok bool) {
		if !ok {
			return
		}
		fields := strings.Fields(entry.Text)
		if len(fields) == 0 {
			p.status.SetText("拣选：提交不能为空")
			return
		}
		p.act("拣选", func(c *api.Client, k string) (string, error) {
			if err := c.GitCherryPick(k, fields); err != nil {
				return "", err
			}
			return "已拣选 " + strings.Join(fields, ", "), nil
		})
	}, p.g.win)
	form.Resize(fyne.NewSize(600, 260))
	form.Show()
}

// showRevertFor 生成一条反向提交。
func (p *gitPanel) showRevertFor(hash string) {
	key := p.curKey
	if key == "" {
		p.status.SetText("回退：先选一个项目")
		return
	}
	entry := widget.NewEntry()
	entry.SetText(hash)
	entry.SetPlaceHolder("提交 hash")
	hint := widget.NewLabel("生成一条新提交来撤销指定提交（git revert --no-edit），不改写历史。")
	hint.Wrapping = fyne.TextWrapWord
	form := dialog.NewForm("回退提交", "回退", "取消", []*widget.FormItem{
		{Widget: hint},
		widget.NewFormItem("提交", entry),
	}, func(ok bool) {
		if !ok {
			return
		}
		target := strings.TrimSpace(entry.Text)
		if target == "" {
			p.status.SetText("回退：提交不能为空")
			return
		}
		p.act("回退提交", func(c *api.Client, k string) (string, error) {
			if err := c.GitRevert(k, target); err != nil {
				return "", err
			}
			return "已回退 " + target, nil
		})
	}, p.g.win)
	form.Resize(fyne.NewSize(580, 260))
	form.Show()
}

// showResetFor 是 IDEA Log 的 Reset Current Branch to Here。
func (p *gitPanel) showResetFor(revision string) {
	key := p.curKey
	if key == "" {
		p.status.SetText("重置：先选一个项目")
		return
	}
	rev := widget.NewEntry()
	rev.SetText(revision)
	rev.SetPlaceHolder("提交或分支")
	mode := widget.NewSelect([]string{
		"mixed（默认：引用 + 暂存区回退，工作区保留）",
		"soft（只移动引用，改动都留在暂存区）",
		"hard（连工作区一起丢弃，不可恢复）",
	}, nil)
	mode.SetSelectedIndex(0)
	hint := widget.NewLabel("把当前分支重置到指定提交（git reset）。hard 会丢掉未提交的改动。")
	hint.Wrapping = fyne.TextWrapWord

	reset := func(target, m string) {
		p.act("重置", func(c *api.Client, k string) (string, error) {
			if err := c.GitReset(k, target, m); err != nil {
				return "", err
			}
			return "已重置到 " + target + "（" + m + "）", nil
		})
	}
	form := dialog.NewForm("重置分支", "重置", "取消", []*widget.FormItem{
		{Widget: hint},
		widget.NewFormItem("重置到", rev),
		widget.NewFormItem("模式", mode),
	}, func(ok bool) {
		if !ok {
			return
		}
		target := strings.TrimSpace(rev.Text)
		if target == "" {
			p.status.SetText("重置：目标不能为空")
			return
		}
		m := "mixed"
		switch mode.SelectedIndex() {
		case 1:
			m = "soft"
		case 2:
			m = "hard"
		}
		if m != "hard" {
			reset(target, m)
			return
		}
		dialog.ShowConfirm("hard 重置",
			"hard 重置会丢弃工作区里未提交的改动，且无法恢复。继续？",
			func(yes bool) {
				if yes {
					reset(target, "hard")
				}
			}, p.g.win)
	}, p.g.win)
	form.Resize(fyne.NewSize(620, 320))
	form.Show()
}

// showRenameBranch 重命名当前分支（IDEA 的 Rename Branch）。
func (p *gitPanel) showRenameBranch() {
	key := p.curKey
	if key == "" {
		p.status.SetText("重命名：先选一个项目")
		return
	}
	entry := widget.NewEntry()
	entry.SetPlaceHolder("新的分支名")
	form := dialog.NewForm("重命名分支", "重命名", "取消", []*widget.FormItem{
		widget.NewFormItem("新名称", entry),
	}, func(ok bool) {
		if !ok {
			return
		}
		name := strings.TrimSpace(entry.Text)
		if name == "" {
			p.status.SetText("重命名：新名称不能为空")
			return
		}
		p.act("重命名分支", func(c *api.Client, k string) (string, error) {
			if err := c.GitRenameBranch(k, "", name); err != nil {
				return "", err
			}
			return "已重命名为 " + name, nil
		})
	}, p.g.win)
	form.Resize(fyne.NewSize(520, 200))
	form.Show()
}

// showTags 是标签面板：列表 + 新建 / 删除 / 推送。
func (p *gitPanel) showTags() {
	key := p.curKey
	if key == "" {
		p.status.SetText("标签：先选一个项目")
		return
	}
	list := widget.NewLabel("读取中…")
	list.TextStyle = fyne.TextStyle{Monospace: true}
	list.Wrapping = fyne.TextWrapWord

	name := widget.NewEntry()
	name.SetPlaceHolder("标签名，如 v1.0.0")
	msg := widget.NewEntry()
	msg.SetPlaceHolder("附注（留空 = 轻量标签）")
	rev := widget.NewEntry()
	rev.SetPlaceHolder("提交（留空 = HEAD）")

	var reload func()
	reload = func() {
		go func() {
			c, err := p.g.ensureClient()
			var text string
			if err != nil {
				text = "daemon 未连接：" + err.Error()
			} else if tags, terr := c.GitTags(key); terr != nil {
				text = "读标签失败：" + terr.Error()
			} else if len(tags) == 0 {
				text = "还没有标签"
			} else {
				var b strings.Builder
				for _, t := range tags {
					fmt.Fprintf(&b, "%-24s %-8s %s  %s\n", t.Name, t.Hash, t.Date, t.Subject)
				}
				text = b.String()
			}
			fyne.Do(func() {
				if p.curKey == key {
					list.SetText(strings.TrimRight(text, "\n"))
				}
			})
		}()
	}
	reload()

	do := func(action string, fn func(*api.Client, string) (string, error)) {
		go func() {
			c, err := p.g.ensureClient()
			var out string
			if err == nil {
				out, err = fn(c, key)
			}
			fyne.Do(func() {
				if p.curKey != key {
					return
				}
				if err != nil {
					p.status.SetText(action + "失败：" + err.Error())
					dialog.ShowError(fmt.Errorf("%s失败：\n%w", action, err), p.g.win)
					return
				}
				p.status.SetText(out)
			})
			if err == nil {
				reload()
				p.refresh()
				p.g.refreshGit()
			}
		}()
	}

	buttons := container.NewHBox(
		widget.NewButton("新建", func() {
			n := strings.TrimSpace(name.Text)
			if n == "" {
				p.status.SetText("标签名不能为空")
				return
			}
			do("新建标签", func(c *api.Client, k string) (string, error) {
				if err := c.GitCreateTag(k, n, msg.Text, rev.Text); err != nil {
					return "", err
				}
				return "已创建标签 " + n, nil
			})
		}),
		widget.NewButton("删除", func() {
			n := strings.TrimSpace(name.Text)
			if n == "" {
				p.status.SetText("先填标签名再删除")
				return
			}
			dialog.ShowConfirm("删除标签", "删除本地标签 "+n+"？（不影响远端）", func(yes bool) {
				if !yes {
					return
				}
				do("删除标签", func(c *api.Client, k string) (string, error) {
					if err := c.GitDeleteTag(k, n); err != nil {
						return "", err
					}
					return "已删除标签 " + n, nil
				})
			}, p.g.win)
		}),
		widget.NewButton("推送", func() {
			n := strings.TrimSpace(name.Text)
			if n == "" {
				p.status.SetText("先填标签名再推送")
				return
			}
			do("推送标签", func(c *api.Client, k string) (string, error) {
				if err := c.GitPushTag(k, n, ""); err != nil {
					return "", err
				}
				return "已推送标签 " + n, nil
			})
		}),
		widget.NewButton("推送全部", func() {
			do("推送全部标签", func(c *api.Client, k string) (string, error) {
				if err := c.GitPushTag(k, "", ""); err != nil {
					return "", err
				}
				return "已推送全部标签", nil
			})
		}),
	)

	content := container.NewVScroll(container.NewVBox(
		widget.NewLabelWithStyle("标签", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		list,
		widget.NewSeparator(),
		name, msg, rev, buttons,
	))
	d := dialog.NewCustom("标签", "关闭", content, p.g.win)
	d.Resize(fyne.NewSize(720, 520))
	d.Show()
}

// showRemotes 是远端配置面板（IDEA 的 Git Remotes）。
func (p *gitPanel) showRemotes() {
	key := p.curKey
	if key == "" {
		p.status.SetText("远端：先选一个项目")
		return
	}
	list := widget.NewLabel("读取中…")
	list.TextStyle = fyne.TextStyle{Monospace: true}
	list.Wrapping = fyne.TextWrapWord

	name := widget.NewEntry()
	name.SetPlaceHolder("远端名，如 origin")
	url := widget.NewEntry()
	url.SetPlaceHolder("URL，如 git@github.com:me/repo.git")

	var reload func()
	reload = func() {
		go func() {
			c, err := p.g.ensureClient()
			var text string
			if err != nil {
				text = "daemon 未连接：" + err.Error()
			} else if remotes, rerr := c.GitRemotes(key); rerr != nil {
				text = "读远端失败：" + rerr.Error()
			} else if len(remotes) == 0 {
				text = "还没有配置远端"
			} else {
				var b strings.Builder
				for _, rm := range remotes {
					fmt.Fprintf(&b, "%-12s %s\n", rm.Name, rm.URL)
				}
				text = b.String()
			}
			fyne.Do(func() {
				if p.curKey == key {
					list.SetText(strings.TrimRight(text, "\n"))
				}
			})
		}()
	}
	reload()

	do := func(action string, fn func(*api.Client, string) (string, error)) {
		go func() {
			c, err := p.g.ensureClient()
			var out string
			if err == nil {
				out, err = fn(c, key)
			}
			fyne.Do(func() {
				if p.curKey != key {
					return
				}
				if err != nil {
					p.status.SetText(action + "失败：" + err.Error())
					dialog.ShowError(fmt.Errorf("%s失败：\n%w", action, err), p.g.win)
					return
				}
				p.status.SetText(out)
			})
			if err == nil {
				reload()
				p.g.refreshGit()
			}
		}()
	}

	buttons := container.NewHBox(
		widget.NewButton("添加", func() {
			n, u := strings.TrimSpace(name.Text), strings.TrimSpace(url.Text)
			if n == "" || u == "" {
				p.status.SetText("远端名和 URL 都要填")
				return
			}
			do("添加远端", func(c *api.Client, k string) (string, error) {
				if err := c.GitAddRemote(k, n, u); err != nil {
					return "", err
				}
				return "已添加远端 " + n, nil
			})
		}),
		widget.NewButton("删除", func() {
			n := strings.TrimSpace(name.Text)
			if n == "" {
				p.status.SetText("先填远端名再删除")
				return
			}
			dialog.ShowConfirm("删除远端", "删除本地配置里的远端 "+n+"？（不会删除远端仓库）", func(yes bool) {
				if !yes {
					return
				}
				do("删除远端", func(c *api.Client, k string) (string, error) {
					if err := c.GitRemoveRemote(k, n); err != nil {
						return "", err
					}
					return "已删除远端 " + n, nil
				})
			}, p.g.win)
		}),
		widget.NewButton("拉取全部引用", func() {
			do("拉取", func(c *api.Client, k string) (string, error) {
				if err := c.GitFetch(k); err != nil {
					return "", err
				}
				return "已拉取远端引用", nil
			})
		}),
	)

	content := container.NewVScroll(container.NewVBox(
		widget.NewLabelWithStyle("远端", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		list,
		widget.NewSeparator(),
		name, url, buttons,
	))
	d := dialog.NewCustom("远端", "关闭", content, p.g.win)
	d.Resize(fyne.NewSize(720, 480))
	d.Show()
}

// showBlameSelected 对选中的文件做逐行追溯（IDEA 的 Annotate）。
func (p *gitPanel) showBlameSelected() {
	ch, ok := p.selectedChange()
	if !ok {
		p.status.SetText("追溯：先在列表里选一个文件")
		return
	}
	key, path := p.curKey, ch.Path
	view := widget.NewTextGrid()
	view.SetText("读取中…")
	go func() {
		c, err := p.g.ensureClient()
		var text string
		if err != nil {
			text = "daemon 未连接：" + err.Error()
		} else if res, berr := c.GitBlame(key, path); berr != nil {
			text = "追溯失败：" + berr.Error()
		} else {
			var b strings.Builder
			for _, ln := range res.Lines {
				h := ln.Hash
				if len(h) > 8 {
					h = h[:8]
				}
				fmt.Fprintf(&b, "%-8s %-12s %s │ %s\n", h, truncateName(ln.Author, 12), ln.Date, ln.Text)
			}
			text = b.String()
		}
		fyne.Do(func() {
			if p.curKey == key {
				view.SetText(text)
			}
		})
	}()
	d := dialog.NewCustom("追溯 "+path, "关闭", container.NewScroll(view), p.g.win)
	d.Resize(fyne.NewSize(980, 600))
	d.Show()
}

// showFileLogSelected 是 IDEA 的 Show History：选中文件的历史提交。
func (p *gitPanel) showFileLogSelected() {
	ch, ok := p.selectedChange()
	if !ok {
		p.status.SetText("文件历史：先在列表里选一个文件")
		return
	}
	key, path := p.curKey, ch.Path
	rows := []string{"读取中…"}
	commits := []git.CommitEntry{}
	sel := -1
	list := widget.NewList(
		func() int { return len(rows) },
		func() fyne.CanvasObject {
			l := widget.NewLabel("")
			l.TextStyle = fyne.TextStyle{Monospace: true}
			return l
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id >= 0 && id < len(rows) {
				o.(*widget.Label).SetText(rows[id])
			}
		})
	list.OnSelected = func(id widget.ListItemID) { sel = int(id) }
	list.OnUnselected = func(widget.ListItemID) { sel = -1 }

	go func() {
		c, err := p.g.ensureClient()
		var loaded []git.CommitEntry
		if err == nil {
			loaded, _ = c.GitFileLog(key, path, 100)
		}
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			commits = loaded
			rows = make([]string, 0, len(commits))
			for _, cm := range commits {
				h := cm.Hash
				if len(h) > 8 {
					h = h[:8]
				}
				rows = append(rows, fmt.Sprintf("%s  %s  %-12s %s", h, cm.Date, truncateName(cm.Author, 12), cm.Subject))
			}
			if len(rows) == 0 {
				rows = []string{"没有该文件的提交历史"}
			}
			list.Refresh()
		})
	}()

	toolbar := container.NewHBox(
		widget.NewButton("提交详情", func() {
			if sel < 0 || sel >= len(commits) {
				p.status.SetText("先选一条提交")
				return
			}
			p.showCommitDetail(key, commits[sel].Hash)
		}),
	)
	d := dialog.NewCustom("文件历史 "+path, "关闭", container.NewBorder(toolbar, nil, nil, nil, list), p.g.win)
	d.Resize(fyne.NewSize(900, 520))
	d.Show()
}

// showCommitDetail 显示一条提交的元信息、改动文件与 diff。
func (p *gitPanel) showCommitDetail(key, hash string) {
	info := widget.NewLabel("读取中…")
	info.TextStyle = fyne.TextStyle{Monospace: true}
	info.Wrapping = fyne.TextWrapWord
	view := widget.NewTextGrid()
	view.SetText("")
	go func() {
		c, err := p.g.ensureClient()
		var head, diff string
		if err != nil {
			head = "daemon 未连接：" + err.Error()
		} else if d, derr := c.GitCommitDetail(key, hash); derr != nil {
			head = "读提交失败：" + derr.Error()
		} else {
			var b strings.Builder
			fmt.Fprintf(&b, "%s  %s  %s\n%s\n\n", d.Hash, d.Date, d.Author, d.Subject)
			for _, f := range d.Files {
				row := f.Status + "  " + f.Path
				if f.OldPath != "" {
					row = f.Status + "  " + f.OldPath + " → " + f.Path
				}
				b.WriteString(row + "\n")
			}
			head = strings.TrimRight(b.String(), "\n")
			if raw, rerr := c.GitCommitDiff(key, hash, ""); rerr == nil {
				diff = raw
			}
		}
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			info.SetText(head)
			view.SetText(diff)
		})
	}()
	body := container.NewVSplit(container.NewScroll(info), container.NewScroll(view))
	body.SetOffset(0.35)
	d := dialog.NewCustom("提交 "+hash, "关闭", body, p.g.win)
	d.Resize(fyne.NewSize(980, 620))
	d.Show()
}

// resolveSelected 把选中的冲突文件按 ours / theirs 解决。
func (p *gitPanel) resolveSelected(side string) {
	ch, ok := p.selectedChange()
	if !ok {
		p.status.SetText("解决冲突：先在列表里选一个冲突文件")
		return
	}
	if ch.Status != "conflict" {
		p.status.SetText("解决冲突：选中的文件不是冲突状态")
		return
	}
	path := ch.Path
	dialog.ShowConfirm("解决冲突",
		fmt.Sprintf("对 %s 采用%s版本，并标记为已解决？", path, sideLabel(side)),
		func(yes bool) {
			if !yes {
				return
			}
			p.act("解决冲突", func(c *api.Client, k string) (string, error) {
				if err := c.GitResolve(k, []string{path}, side); err != nil {
					return "", err
				}
				return "已按" + sideLabel(side) + "解决 " + path, nil
			})
		}, p.g.win)
}

// resolveBlocksSelected 是 3-way 的逐块版：一次展示一块，四个按钮决定归宿。
// 全部块选完后一次性写盘；若还有块被 skip，则不自动 git add。
func (p *gitPanel) resolveBlocksSelected() {
	ch, ok := p.selectedChange()
	if !ok {
		p.status.SetText("逐块解决：先在列表里选一个冲突文件")
		return
	}
	if ch.Status != "conflict" {
		p.status.SetText("逐块解决：选中的文件不是冲突状态")
		return
	}
	c, err := p.g.ensureClient()
	if err != nil || c == nil {
		p.status.SetText("逐块解决：daemon 未连接")
		return
	}
	key, path := p.curKey, ch.Path
	go func() {
		cf, err := c.GitConflicts(key, path)
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if err != nil {
				p.status.SetText("逐块解决：" + err.Error())
				return
			}
			if len(cf.Blocks) == 0 {
				p.status.SetText("逐块解决：" + path + " 没有冲突标记")
				return
			}
			p.askBlock(c, key, path, cf, 0, nil)
		})
	}()
}

// askBlock 逐块弹窗；idx 到末尾时提交选择。
func (p *gitPanel) askBlock(c *api.Client, key, path string, cf *git.ConflictFile, idx int, choices []string) {
	if idx >= len(cf.Blocks) {
		p.applyBlockChoices(c, key, path, choices)
		return
	}
	b := cf.Blocks[idx]
	text := fmt.Sprintf("块 %d / %d（第 %d 行）\n\n「%s」\n%s\n\n「%s」\n%s",
		idx+1, len(cf.Blocks), b.Line,
		firstNonEmptyStr(b.OursLabel, "我方"), blockPreview(b.Ours),
		firstNonEmptyStr(b.TheirsLabel, "对方"), blockPreview(b.Theirs))
	label := widget.NewLabel(text)
	label.TextStyle = fyne.TextStyle{Monospace: true}
	label.Wrapping = fyne.TextWrapWord

	var d *dialog.CustomDialog
	d = dialog.NewCustom("逐块解决 · "+path, "取消", container.NewPadded(container.NewVBox(
		label,
		widget.NewSeparator(),
		container.NewHBox(
			widget.NewButton("采用我方", func() {
				d.Hide()
				p.askBlock(c, key, path, cf, idx+1, append(choices, git.ChoiceOurs))
			}),
			widget.NewButton("采用对方", func() {
				d.Hide()
				p.askBlock(c, key, path, cf, idx+1, append(choices, git.ChoiceTheirs))
			}),
			widget.NewButton("两者都保留", func() {
				d.Hide()
				p.askBlock(c, key, path, cf, idx+1, append(choices, git.ChoiceBoth))
			}),
			widget.NewButton("保留标记（跳过）", func() {
				d.Hide()
				p.askBlock(c, key, path, cf, idx+1, append(choices, git.ChoiceSkip))
			}),
		),
	)), p.g.win)
	d.Resize(fyne.NewSize(860, 520))
	d.Show()
}

func (p *gitPanel) applyBlockChoices(c *api.Client, key, path string, choices []string) {
	go func() {
		cf, err := c.GitResolveBlocks(key, path, choices, true)
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if err != nil {
				p.status.SetText("逐块解决：" + err.Error())
				return
			}
			if n := len(cf.Blocks); n > 0 {
				p.status.SetText(fmt.Sprintf("已写入 %s；还剩 %d 个冲突块", path, n))
			} else {
				p.status.SetText("已解决全部冲突并暂存 " + path)
			}
			go p.refresh()
		})
	}()
}

// blockPreview 只显示前 12 行：对话框不是 diff 编辑器，够判断取舍即可。
func blockPreview(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（空）"
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 12 {
		return strings.Join(lines[:12], "\n") + fmt.Sprintf("\n…（共 %d 行）", len(lines))
	}
	return s
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// showCompare 是 IDEA 的 Compare with Revision：与某个提交 / 分支比较。
func (p *gitPanel) showCompare() {
	key := p.curKey
	if key == "" {
		p.status.SetText("比较：先选一个项目")
		return
	}
	from := widget.NewEntry()
	from.SetPlaceHolder("起始版本，如 HEAD~3 / main / v1.0.0")
	to := widget.NewEntry()
	to.SetPlaceHolder("目标版本（留空 = 工作区）")
	path := widget.NewEntry()
	path.SetPlaceHolder("只看单个文件（可空）")
	view := widget.NewTextGrid()
	view.SetText("选择版本后点「比较」")

	form := dialog.NewForm("比较版本", "比较", "关闭", []*widget.FormItem{
		widget.NewFormItem("起始", from),
		widget.NewFormItem("目标", to),
		widget.NewFormItem("文件", path),
	}, func(ok bool) {
		if !ok {
			return
		}
		start := strings.TrimSpace(from.Text)
		if start == "" {
			p.status.SetText("比较：起始版本不能为空")
			return
		}
		go func() {
			c, err := p.g.ensureClient()
			var text string
			if err != nil {
				text = "daemon 未连接：" + err.Error()
			} else if d, derr := c.GitCompare(key, start, strings.TrimSpace(to.Text), strings.TrimSpace(path.Text)); derr != nil {
				text = "比较失败：" + derr.Error()
			} else if strings.TrimSpace(d) == "" {
				text = "没有差异"
			} else {
				text = d
			}
			fyne.Do(func() {
				if p.curKey == key {
					view.SetText(text)
				}
			})
		}()
	}, p.g.win)
	form.Resize(fyne.NewSize(760, 620))
	form.Show()
}
