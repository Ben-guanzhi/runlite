package main

// Spring 面板：IDEA 的 Endpoints / Beans / 配置面板的最小等价物。
//
// 数据全部来自 daemon 的 /ide/model 与 /ide/check——和 CLI 的 `runlite ide`、
// MCP 的 spring_model 是同一份快照，GUI 不自己解析源码。选中一行会在文件
// 标签页打开对应文件并滚到那一行（诊断行同理），定位结果写在状态行。

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/ide"
)

type springRow struct {
	section bool
	text    string
	loc     *ide.Location
}

type springPanel struct {
	g      *gui
	list   *widget.List
	status *widget.Label
	filter *widget.Entry

	rows   []springRow
	model  *ide.Model
	checks []ide.Check
	curKey string

	root fyne.CanvasObject
}

func newSpringPanel(g *gui) *springPanel {
	p := &springPanel{g: g}

	p.status = widget.NewLabel("（未选择项目）")
	p.status.TextStyle = fyne.TextStyle{Monospace: true}

	p.filter = widget.NewEntry()
	p.filter.SetPlaceHolder("过滤端点 / Bean / 配置键…")
	p.filter.OnChanged = func(string) { p.setData(p.model, p.checks) }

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
			if r.section {
				l.TextStyle = fyne.TextStyle{Bold: true, Monospace: true}
			} else {
				l.TextStyle = fyne.TextStyle{Monospace: true}
			}
			l.SetText(r.text)
		})
	p.list.OnSelected = func(id widget.ListItemID) {
		if id < 0 || id >= len(p.rows) || p.rows[id].loc == nil {
			return
		}
		loc := *p.rows[id].loc
		if loc.File == "" {
			return
		}
		g.selectTab("文件")
		g.files.openFileAt(loc.File, loc.Line)
		p.status.SetText(fmt.Sprintf("已定位 %s:%d", loc.File, loc.Line))
	}

	refreshBtn := widget.NewButtonWithIcon("刷新", theme.ViewRefreshIcon(), func() { go p.refresh() })
	checkBtn := widget.NewButtonWithIcon("诊断", theme.WarningIcon(), func() { go p.refresh() })

	top := container.NewBorder(nil, nil,
		container.NewHBox(refreshBtn, checkBtn), nil, p.filter)
	p.root = container.NewBorder(top, p.status, nil, nil, p.list)
	return p
}

// selectTab 按标题切标签页（标签顺序变化时不用改下标）。
func (g *gui) selectTab(name string) {
	for i, it := range g.tabs.Items {
		if it.Text == name {
			g.tabs.SelectIndex(i)
			return
		}
	}
}

func (p *springPanel) refresh() {
	key := p.g.selID
	if key == "" {
		p.curKey = ""
		p.status.SetText("先选一个项目")
		p.setData(nil, nil)
		return
	}
	p.curKey = key
	c, err := p.g.ensureClient()
	if err != nil {
		p.status.SetText("连不上 daemon：" + err.Error())
		return
	}
	go func() {
		m, mErr := c.IDEModel(key)
		var checks []ide.Check
		var cErr error
		if mErr == nil {
			checks, cErr = c.IDECheck(key)
		}
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if mErr != nil {
				p.status.SetText("分析失败：" + mErr.Error())
				return
			}
			if cErr != nil {
				p.status.SetText("诊断失败（模型已加载）：" + cErr.Error())
			}
			p.model, p.checks = m, checks
			p.setData(m, checks)
		})
	}()
}

func (p *springPanel) setData(m *ide.Model, checks []ide.Check) {
	filter := strings.ToLower(strings.TrimSpace(p.filter.Text))
	var rows []springRow
	addSection := func(title string) {
		if filter == "" {
			rows = append(rows, springRow{section: true, text: title})
		}
	}
	add := func(text string, loc *ide.Location) {
		if filter != "" && !strings.Contains(strings.ToLower(text), filter) {
			return
		}
		if loc != nil {
			l := *loc
			rows = append(rows, springRow{text: text, loc: &l})
			return
		}
		rows = append(rows, springRow{text: text})
	}

	if m == nil {
		p.rows = rows
		p.list.Refresh()
		return
	}

	addSection("概览")
	main := m.MainClass
	if main == "" {
		main = "（没有 @SpringBootApplication）"
	}
	add("启动类: "+main, nil)
	add(fmt.Sprintf("文件 %d · 端点 %d · Bean %d · 配置属性 %d · 配置键 %d",
		m.Files, len(m.Endpoints), len(m.Beans), len(m.ConfigProps), len(m.ConfigKeys)), nil)
	if len(m.Dependencies) > 0 {
		add("依赖: "+strings.Join(m.Dependencies, ", "), nil)
	}

	addSection(fmt.Sprintf("端点（%d）", len(m.Endpoints)))
	for _, ep := range m.Endpoints {
		mark := ""
		if !ep.Controller {
			mark = "  ⚠ 类上没有 @Controller"
		}
		add(fmt.Sprintf("%-6s %-30s %-24s %s:%d%s", ep.Method, ep.Path, ep.Handler, ep.File, ep.Line, mark),
			&ide.Location{File: ep.File, Line: ep.Line, Kind: "endpoint", Detail: ep.Method + " " + ep.Path})
	}

	addSection(fmt.Sprintf("Bean（%d）", len(m.Beans)))
	for _, b := range m.Beans {
		add(fmt.Sprintf("%-20s %-14s %s:%d", b.Name, b.Kind, b.File, b.Line),
			&ide.Location{File: b.File, Line: b.Line, Kind: "bean", Detail: b.Name})
	}

	addSection(fmt.Sprintf("配置属性（%d）", len(m.ConfigProps)))
	for _, cp := range m.ConfigProps {
		add(fmt.Sprintf("%-22s %-20s %s", cp.Prefix, cp.Class, strings.Join(cp.Keys, ", ")),
			&ide.Location{File: cp.File, Line: cp.Line, Kind: "config", Detail: cp.Prefix})
	}

	addSection(fmt.Sprintf("配置键（%d）", len(m.ConfigKeys)))
	for _, k := range m.ConfigKeys {
		add(fmt.Sprintf("%-40s %-12s %s:%d", k.Key, k.Source, k.File, k.Line),
			&ide.Location{File: k.File, Line: k.Line, Kind: "config", Detail: k.Key})
	}

	addSection(fmt.Sprintf("诊断（%d）", len(checks)))
	for _, ck := range checks {
		line := fmt.Sprintf("[%s] %s", ck.Severity, ck.Message)
		if ck.File != "" {
			line = fmt.Sprintf("[%s] %s   %s:%d", ck.Severity, ck.Message, ck.File, ck.Line)
			add(line, &ide.Location{File: ck.File, Line: ck.Line, Kind: "check", Detail: ck.Code})
			continue
		}
		add(line, nil)
	}

	p.rows = rows
	p.list.Refresh()
	errs := 0
	for _, ck := range checks {
		if ck.Severity == "error" {
			errs++
		}
	}
	mainLabel := m.MainClass
	if mainLabel == "" {
		mainLabel = "未找到启动类"
	}
	p.status.SetText(fmt.Sprintf("%s · %d 个端点 · %d 个错误 / %d 条诊断",
		mainLabel, len(m.Endpoints), errs, len(checks)))
}
