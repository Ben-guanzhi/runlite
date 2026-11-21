package main

// 日志控制台：级别过滤 + 着色 + 搜索 + 失败原因置顶 + 自动滚动。
//
// 事实口径不变：日志的唯一来源还是 /api（daemon 的环形缓冲 + 落盘文件），
// 这里只负责"怎么显示"。清空按钮只清界面窗口，日志文件仍在 runs/ 下——
// 用户翻旧账靠 runlite logs，不靠界面。

import (
	"fmt"
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/logs"
	"runlite/internal/proc"
)

var logLevelOptions = []string{"全部", "仅错误", "错误+警告", "INFO 及以上"}

type logView struct {
	grid   *widget.TextGrid
	scroll *container.Scroll

	title  *widget.Label
	state  *widget.Label
	count  *widget.Label
	level  *widget.Select
	query  *widget.Entry
	follow *widget.Check

	banner     *widget.Label
	bannerBox  *fyne.Container
	bannerCopy *widget.Button
	failure    string

	root fyne.CanvasObject

	all []logs.Line
	run *proc.Run
}

func newLogView(onClear func()) *logView {
	v := &logView{}
	v.grid = widget.NewTextGrid()
	v.grid.ShowWhitespace = false
	v.scroll = container.NewScroll(v.grid)

	v.title = widget.NewLabelWithStyle("控制台", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.state = widget.NewLabel("没有运行记录")
	v.count = widget.NewLabel("")
	v.count.TextStyle = fyne.TextStyle{Monospace: true}

	v.level = widget.NewSelect(logLevelOptions, func(string) { v.rebuild() })
	v.level.PlaceHolder = "级别"
	v.query = widget.NewEntry()
	v.query.SetPlaceHolder("过滤日志文本…")
	v.query.OnChanged = func(string) { v.rebuild() }
	v.follow = widget.NewCheck("跟随", nil)
	v.follow.SetChecked(true)

	v.banner = widget.NewLabel("")
	v.banner.TextStyle = fyne.TextStyle{Monospace: true}
	v.banner.Wrapping = fyne.TextWrapWord
	v.bannerCopy = widget.NewButtonWithIcon("复制", theme.ContentCopyIcon(), func() {
		app := fyne.CurrentApp()
		if app == nil || app.Clipboard() == nil {
			return
		}
		app.Clipboard().SetContent(v.failure)
	})
	v.bannerBox = container.NewBorder(nil, nil, widget.NewIcon(theme.ErrorIcon()), v.bannerCopy, v.banner)
	v.bannerBox.Hide()

	clear := widget.NewButtonWithIcon("清空", theme.DeleteIcon(), func() {
		if onClear != nil {
			onClear()
		} else {
			v.clear()
		}
	})

	// 全部左对齐：右侧组在本机会被窗口右缘裁掉（"级"只剩一个字）。
	titleRow := container.NewHBox(widget.NewIcon(theme.ComputerIcon()), v.title, v.state)
	// 搜索框单独一行并且撑满：挤在按钮行里时它的最小宽度会被压成十几个像素。
	searchRow := container.NewBorder(nil, nil, widget.NewIcon(theme.SearchIcon()), nil, v.query)
	controlRow := container.NewHBox(v.count, widget.NewLabel("级别"), v.level, v.follow, clear)
	top := container.NewVBox(titleRow, searchRow, controlRow, v.bannerBox, widget.NewSeparator())
	v.root = container.NewBorder(top, nil, nil, nil, v.scroll)
	// 控件都造好以后再设默认值：SetSelected 会同步触发重建，早一步就会碰到 nil。
	v.level.SetSelected("全部")
	v.rebuild()
	return v
}

// body 是给主布局用的整体：工具行 + 失败横幅 + 滚动区。
func (v *logView) body() fyne.CanvasObject { return v.root }

// setLines 接收一批"窗口里的"日志（已经按字节预算裁剪）。
func (v *logView) setLines(lines []logs.Line, run *proc.Run) {
	v.run = run
	v.all = lines
	v.rebuild()
}

func (v *logView) setFailure(text string) {
	v.failure = strings.TrimSpace(text)
	if v.failure == "" {
		v.bannerBox.Hide()
	} else {
		v.banner.SetText("✗ " + v.failure)
		v.bannerBox.Show()
	}
}

func (v *logView) clear() {
	v.all = nil
	v.setFailure("")
	v.rebuild()
}

// rebuild 从全量窗口重新算可见行并上色。过滤只影响显示，不影响 v.all——
// 失败摘要/游标都基于全量，和 jrunner 的 visibleLines 是同一口径。
func (v *logView) rebuild() {
	visible := v.visible()
	v.grid.SetText(logText(visible))
	v.applyStyles(visible)
	v.count.SetText(fmt.Sprintf("%d / %d 行", len(visible), len(v.all)))

	if v.run == nil {
		v.title.SetText("控制台")
		v.state.SetText("没有运行记录")
	} else {
		v.title.SetText(v.run.Name)
		v.state.SetText(logStateText(v.run))
	}
	// 只有被布局过（Size 非零）的滚动区才有意义；构造阶段直接滚会踩到 Fyne 的
	// 内部 scroller 空指针（本机第一次跑测试就炸在这里）。外层 Scroll 的
	// ScrollToBottom 不依赖 TextGrid 自己的内部滚动器——后者在渲染器建好前是 nil。
	if v.follow != nil && v.follow.Checked && v.scroll.Size().Height > 0 {
		v.scroll.ScrollToBottom()
	}
}

func (v *logView) visible() []logs.Line {
	level := ""
	if v.level != nil {
		level = v.level.Selected
	}
	q := ""
	if v.query != nil {
		q = strings.ToLower(strings.TrimSpace(v.query.Text))
	}
	out := make([]logs.Line, 0, len(v.all))
	for _, l := range v.all {
		if !matchLevel(l.Level, level) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(l.Text), q) {
			continue
		}
		out = append(out, l)
	}
	return out
}

func (v *logView) applyStyles(lines []logs.Line) {
	for i, l := range lines {
		if st := logRowStyle(l); st != nil {
			v.grid.SetRowStyle(i, st)
		}
	}
}

func logRowStyle(l logs.Line) *widget.CustomTextGridStyle {
	fg, bg := logLevelColors(l)
	if fg == nil && bg == nil {
		return nil
	}
	return &widget.CustomTextGridStyle{FGColor: fg, BGColor: bg}
}

func logLevelColors(l logs.Line) (fg, bg color.Color) {
	dark := darkVariant()
	errorFG := color.NRGBA{R: 0xD1, G: 0x3B, B: 0x3B, A: 0xFF}
	if dark {
		errorFG = color.NRGBA{R: 0xF1, G: 0x7C, B: 0x7C, A: 0xFF}
	}
	warnFG := color.NRGBA{R: 0xB5, G: 0x7A, B: 0x00, A: 0xFF}
	if dark {
		warnFG = color.NRGBA{R: 0xE5, G: 0xC0, B: 0x5B, A: 0xFF}
	}
	debugFG := color.NRGBA{R: 0x7A, G: 0x7A, B: 0x7A, A: 0xFF}
	if dark {
		debugFG = color.NRGBA{R: 0x9A, G: 0x9A, B: 0x9A, A: 0xFF}
	}
	// stderr 且级别不明时仍然点一下：Spring 的异常栈经常没有 ERROR 前缀。
	if l.Err && l.Level == "" {
		fg = errorFG
	}
	switch strings.ToUpper(l.Level) {
	case "ERROR", "FATAL", "SEVERE":
		fg = errorFG
		bg = color.NRGBA{R: 0xFD, G: 0xEC, B: 0xEA, A: 0xFF}
		if dark {
			bg = color.NRGBA{R: 0x3A, G: 0x1D, B: 0x1E, A: 0xFF}
		}
	case "WARN", "WARNING":
		fg = warnFG
		bg = color.NRGBA{R: 0xFB, G: 0xF3, B: 0xD5, A: 0xFF}
		if dark {
			bg = color.NRGBA{R: 0x33, G: 0x2B, B: 0x14, A: 0xFF}
		}
	case "DEBUG", "TRACE":
		fg = debugFG
	}
	return fg, bg
}

func matchLevel(level, filter string) bool {
	level = strings.ToUpper(level)
	isErr := level == "ERROR" || level == "FATAL" || level == "SEVERE"
	isWarn := level == "WARN" || level == "WARNING"
	isDebug := level == "DEBUG" || level == "TRACE"
	switch filter {
	case "仅错误":
		return isErr
	case "错误+警告":
		return isErr || isWarn
	case "INFO 及以上":
		return !isDebug
	default:
		return true
	}
}

func logStateText(r *proc.Run) string {
	if r == nil {
		return "没有运行记录"
	}
	s := string(r.State)
	if r.ConfigID != "" {
		s += " · " + r.ConfigID
	}
	if r.Port > 0 && r.State.Active() {
		s += fmt.Sprintf(" · 端口 %d", r.Port)
	}
	return s
}
