package main

// 文件树 + 查看/编辑，对应 jrunner 的 FileBrowser.swift + CodeEditor.swift。
//
// 数据仍然走 daemon 的 /api/projects/{key}/files|file（和 CLI 的 runlite files/view/edit
// 同一条路径），这里只负责把树画出来、把文件内容放进预览或编辑框。
//
// 两个刻意的取舍：
//   - 预览用 TextGrid：能上语法高亮和行号，但不能编辑；要改就切到 Entry。
//   - 编辑框是纯文本：Fyne 没有"带高亮的可编辑 NSTextView"，与其做一个半吊子
//     高亮编辑器，不如让预览负责读、编辑负责写，保存前后都是同一个文件。

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/api"
	"runlite/internal/effects"
	"runlite/internal/fsutil"
)

// 预览上限：超级大文件塞进 TextGrid 会把 UI 卡死，超出就只显示头部。
const previewMaxBytes = 512 * 1024

// jumpScroll 是包住预览的滚动区。
//
// 刚切到文件标签页时滚动区还没被布局（Size 为 0）、内容尺寸也还没算出来，此时
// ScrollToOffset 会被夹回 0——点击 Spring 面板的端点正好是这种时机。所以跳转
// 把目标偏移记下来，隔帧重试到真正滚过去为止，避免"打开文件了但没滚到行"。
type jumpScroll struct {
	*container.Scroll
	pending    float32
	hasPending bool
	tries      int
}

// JumpTo 滚到指定垂直偏移；还没布局就先记下来，等有尺寸后再生效。
func (s *jumpScroll) JumpTo(offset float32) {
	if offset < 0 {
		offset = 0
	}
	s.pending, s.hasPending, s.tries = offset, true, 0
	s.applyPending()
}

// applyPending 把记下的偏移真的滚过去。
//
// 只设一次不够：刚切到文件标签页时滚动区没有尺寸，或者内容尺寸还没算出来，
// Scroll 会把偏移夹回 0。所以隔一帧重试，直到偏移被采纳（约 24 帧为上限，
// 免得到不了的坐标一直刷）。
func (s *jumpScroll) applyPending() {
	if !s.hasPending {
		return
	}
	if s.tries >= 24 {
		s.hasPending = false
		return
	}
	s.tries++
	if s.Size().Width > 0 && s.Size().Height > 0 {
		s.Scroll.ScrollToOffset(fyne.NewPos(0, s.pending))
		if s.Scroll.Offset.Y > 0 || s.pending == 0 {
			s.hasPending = false
			return
		}
	}
	time.AfterFunc(16*time.Millisecond, func() {
		fyne.Do(func() { s.applyPending() })
	})
}

type filePanel struct {
	g *gui

	tree     *widget.Tree
	children map[string][]string
	isDir    map[string]bool
	loaded   map[string]bool

	preview       *previewGrid
	previewScroll *jumpScroll
	editor        *widget.Entry
	host          *fyne.Container
	// editHost 是编辑模式下“编辑框 + 实时高亮镜像”的分栏；离开编辑模式就丢掉，
	// 避免同一个 previewScroll 被两个容器同时持有。
	editHost *container.Split
	// highlightGen 是防抖代数：只有最后一次改动能刷新高亮，避免逐键重画 TextGrid。
	highlightGen int

	pathLabel   *widget.Label
	info        *widget.Label
	saveBtn     *widget.Button
	undoBtn     *widget.Button
	redoBtn     *widget.Button
	editBtn     *widget.Button
	completeBtn *widget.Button // Ctrl+Space：按光标上下文向 daemon 要补全候选
	defBtn      *widget.Button // F12：向 jdtls 要定义位置，见 gui/java.go
	reloadBtn   *widget.Button
	batchBtn    *widget.Button // 批量撤回：按编号列表逐条撤，见 batchRevert
	exportBtn   *widget.Button // 导出效果归档（zip），见 exportArchive
	importBtn   *widget.Button // 导入效果归档，见 gui/archive.go 的 importArchive

	key     string
	curPath string
	content string
	mode    string // "view" 或 "edit"
	// jumpLine 是最近一次定位的 1 基行号（0 表示没定位过）。预览滚过去之后就
	// 记在这里，切到编辑时用它把光标放到同一行，切回预览时也再滚一次——
	// 否则来回切一次标签，定位就丢了。
	jumpLine int
	// 预览里的“光标”：TextGrid 没有插入符，点击时记下所在格（0 基行列），
	// F12 用它向 jdtls 查定义。编辑模式改用 Entry 自己的光标。
	cursorRow int
	cursorCol int
	hasCursor bool
	dirty     bool

	root fyne.CanvasObject
}

func newFilePanel(g *gui) *filePanel {
	p := &filePanel{
		g:        g,
		children: map[string][]string{},
		isDir:    map[string]bool{},
		loaded:   map[string]bool{},
		mode:     "view",
	}
	p.tree = widget.NewTree(
		func(uid widget.TreeNodeID) []widget.TreeNodeID { return p.children[uid] },
		func(uid widget.TreeNodeID) bool {
			if uid == "" {
				return true
			}
			return p.isDir[uid]
		},
		func(branch bool) fyne.CanvasObject { return widget.NewLabel("") },
		func(uid widget.TreeNodeID, branch bool, o fyne.CanvasObject) {
			o.(*widget.Label).SetText(nodeLabel(uid, branch))
		})
	p.tree.OnBranchOpened = func(uid widget.TreeNodeID) { p.loadDir(uid) }
	p.tree.OnSelected = func(uid widget.TreeNodeID) {
		if uid == "" || p.isDir[uid] {
			return
		}
		p.openFile(uid)
	}

	p.preview = newPreviewGrid(p)
	p.preview.ShowLineNumbers = true
	p.preview.ShowWhitespace = false
	// TextGrid 只会按内容撑高，本身不负责滚动：跳转定位要靠外层 Scroll 改偏移。
	p.previewScroll = &jumpScroll{Scroll: container.NewScroll(p.preview)}

	p.editor = widget.NewMultiLineEntry()
	p.editor.TextStyle = fyne.TextStyle{Monospace: true}
	p.editor.Wrapping = fyne.TextWrapOff
	p.editor.OnChanged = func(string) {
		if p.mode != "edit" {
			return
		}
		p.setDirty(true)
		p.scheduleHighlight()
	}

	p.host = container.NewStack(p.previewScroll)

	p.pathLabel = widget.NewLabel("未选择文件")
	p.pathLabel.TextStyle = fyne.TextStyle{Monospace: true}
	p.info = widget.NewLabel("")
	p.info.TextStyle = fyne.TextStyle{Monospace: true}

	p.editBtn = widget.NewButtonWithIcon("编辑", theme.DocumentCreateIcon(), func() { p.toggleEdit() })
	p.saveBtn = widget.NewButtonWithIcon("保存", theme.DocumentSaveIcon(), func() { p.save() })
	p.undoBtn = widget.NewButtonWithIcon("撤回", theme.ContentUndoIcon(), p.undo)
	p.redoBtn = widget.NewButtonWithIcon("重做", theme.ContentRedoIcon(), p.redo)
	p.reloadBtn = widget.NewButtonWithIcon("重载", theme.ViewRefreshIcon(), func() { p.openFile(p.curPath) })
	p.batchBtn = widget.NewButtonWithIcon("批量撤回", theme.ListIcon(), func() { p.batchRevert() })
	p.exportBtn = widget.NewButtonWithIcon("导出", theme.DownloadIcon(), func() { p.exportArchive() })
	p.importBtn = widget.NewButtonWithIcon("导入", theme.UploadIcon(), func() { p.g.importArchive() })
	p.completeBtn = widget.NewButtonWithIcon("补全", theme.SearchIcon(), func() { p.complete() })
	p.defBtn = widget.NewButtonWithIcon("定义", theme.NavigateNextIcon(), func() { p.goToDefinition() })

	top := container.NewBorder(nil, nil, nil,
		container.NewHBox(p.reloadBtn, p.undoBtn, p.redoBtn, p.batchBtn, p.exportBtn, p.importBtn,
			p.completeBtn, p.defBtn, p.editBtn, p.saveBtn),
		p.pathLabel)
	content := container.NewBorder(top, p.info, nil, nil, p.host)
	p.root = content
	return p
}

func nodeLabel(uid string, branch bool) string {
	name := uid
	if idx := strings.LastIndex(uid, "/"); idx >= 0 {
		name = uid[idx+1:]
	}
	if branch {
		return "▸ " + name
	}
	return "   " + name
}

// reset 切项目：树、预览、编辑框全部换掉，避免上一个项目的文件残留在界面上。
//
// 只有"之前真的显示过文件"时才去动预览网格（切回预览 / 清空文本）。Fyne 2.8.2
// 的 TextGrid 在从未被布局过的网格上 Refresh/SetText 会踩到空 cells 而 panic
// （本机第一次跑交互测试就是这里炸的：文件标签页还没选中，网格没有尺寸）。
func (p *filePanel) reset(key string) {
	hadFile := p.curPath != ""
	p.key = key
	p.curPath = ""
	p.content = ""
	p.children = map[string][]string{}
	p.isDir = map[string]bool{}
	p.loaded = map[string]bool{}
	p.jumpLine = 0
	p.clearCursor()
	p.tree.Refresh()
	if hadFile {
		p.mode = "view"
		p.host.Objects = []fyne.CanvasObject{p.previewScroll}
		p.host.Refresh()
		p.preview.SetText("")
		p.editor.SetText("")
	}
	p.setDirty(false)
	p.pathLabel.SetText("未选择文件")
	p.info.SetText("")
	if key != "" {
		p.loadDir("")
	}
}

func (p *filePanel) client() (*api.Client, bool) {
	if p.key == "" {
		return nil, false
	}
	c, err := p.g.ensureClient()
	if err != nil || c == nil {
		p.info.SetText("未连接 daemon：" + errText(err))
		return nil, false
	}
	return c, true
}

// loadDir 取一层子项（api 的 depth=1），把目录/文件都记进 map 供 Tree 用。
// 目录展开时才加载：大工程第一次打开不该递归扫全部。
func (p *filePanel) loadDir(rel string) {
	c, ok := p.client()
	if !ok {
		return
	}
	entries, err := c.ListFiles(p.key, rel, 1)
	if err != nil {
		p.info.SetText("列目录失败：" + err.Error())
		return
	}
	p.applyEntries(rel, entries)
	if p.loaded[rel] || rel == "" {
		p.tree.Refresh()
	} else {
		p.tree.RefreshItem(rel)
	}
}

func (p *filePanel) applyEntries(rel string, entries []*fsutil.Entry) {
	kids := make([]string, 0, len(entries))
	for _, e := range entries {
		kids = append(kids, e.Path)
		p.isDir[e.Path] = e.IsDir
		if e.IsDir && !p.loaded[e.Path] {
			// 先给空子集，Tree 才知道它是分支；真正内容在展开时取。
			p.children[e.Path] = nil
		}
	}
	p.children[rel] = kids
	p.loaded[rel] = true
}

func (p *filePanel) openFile(rel string) { p.openFileAt(rel, 0) }

// openFileAt 打开文件并定位到 1 基的 line；line <= 0 时等价于 openFile。
func (p *filePanel) openFileAt(rel string, line int) {
	if rel == "" {
		return
	}
	c, ok := p.client()
	if !ok {
		return
	}
	content, err := c.ReadFile(p.key, rel)
	if err != nil {
		p.info.SetText("读文件失败：" + err.Error())
		return
	}
	p.curPath = rel
	p.content = content
	p.jumpLine = 0
	p.clearCursor()
	p.setDirty(false)
	p.pathLabel.SetText(rel)
	p.mode = "view"
	p.host.Objects = []fyne.CanvasObject{p.previewScroll}
	p.host.Refresh()

	shown := content
	if len(shown) > previewMaxBytes {
		shown = shown[:previewMaxBytes]
		p.info.SetText(fmt.Sprintf("文件 %d KB，只预览前 %d KB（编辑仍可保存全文）", len(content)/1024, previewMaxBytes/1024))
	} else {
		p.info.SetText(fmt.Sprintf("%d 行 · %s", countLines(content), languageFor(rel)))
	}
	p.preview.SetText(strings.ReplaceAll(shown, "\r\n", "\n"))
	applyHighlight(p.preview.TextGrid, shown, languageFor(rel))
	p.editor.SetText(content)
	if isBinary(content) {
		p.info.SetText("二进制文件：不预览，可在编辑模式下查看字节对应的文本")
		return
	}
	if line > 0 {
		p.jumpToLine(line)
		p.info.SetText(fmt.Sprintf("已定位 %s:%d · %d 行 · %s", rel, line, countLines(content), languageFor(rel)))
	}
}

// clearCursor 换文件时清掉预览里记录的点击位置。
func (p *filePanel) clearCursor() {
	p.cursorRow, p.cursorCol, p.hasCursor = 0, 0, false
}

// jumpToLine 滚到第 line 行（1 基），目标行上方留几行上下文。
//
// 只做滚动，不画"当前行"底色：TextGrid 的行/单元格样式在页面重建、滚动后再
// 上色都会出现半截行或整行不重算的怪现象（Fyne 2.8.2），而定位本身靠滚动
// 已经足够清楚，定位结果同时写在状态行（file:line）。
//
// 行高取相邻两行的坐标差；界面还没布局过时坐标差为 0，退回等宽字体的实测
// 高度，避免第一次点击时纹丝不动。
func (p *filePanel) jumpToLine(line int) {
	rows := len(p.preview.Rows)
	if rows == 0 {
		return
	}
	if line > rows {
		line = rows
	}
	if line < 1 {
		line = 1
	}
	row := line - 1

	p.jumpLine = line

	const contextRows = 3 // 目标行上方留几行上下文，别让它贴在最顶上
	top := row - contextRows
	if top < 0 {
		top = 0
	}
	p.previewScroll.JumpTo(float32(top) * p.lineHeight())

	if p.mode == "edit" {
		p.locateEditor(line)
	}
}

// locateEditor 把编辑框光标放到第 line 行（1 基），让 Entry 自己把光标滚进视野。
//
// Fyne 的 Entry 不暴露内部滚动偏移（ensureCursorVisible 在 renderer 里），能用的
// 就是"移动光标 + Refresh"：目标行会出现在视野里（靠下缘），不像预览那样页顶
// 对齐、留上下文行。这是控件能力边界，不是漏做。
func (p *filePanel) locateEditor(line int) {
	if line <= 0 {
		return
	}
	rows := countLines(strings.ReplaceAll(p.editor.Text, "\r\n", "\n"))
	if rows < 1 {
		rows = 1
	}
	if line > rows {
		line = rows
	}
	p.editor.CursorRow = line - 1
	p.editor.CursorColumn = 0
	p.editor.Refresh()
}

// scheduleHighlight 防抖刷新编辑时的高亮镜像。逐键 SetText 会把 TextGrid 的
// 单元格重建几十次，滚动后出现半截行；250ms 的合并输入既可接受又不闪。
func (p *filePanel) scheduleHighlight() {
	p.highlightGen++
	gen := p.highlightGen
	time.AfterFunc(250*time.Millisecond, func() {
		fyne.Do(func() {
			if p.mode == "edit" && p.highlightGen == gen {
				p.refreshEditPreview()
			}
		})
	})
}

// refreshEditPreview 用编辑框当前内容重画高亮镜像（只在编辑模式使用）。
func (p *filePanel) refreshEditPreview() {
	if p.curPath == "" {
		return
	}
	text := p.editor.Text
	p.preview.SetText(text)
	applyHighlight(p.preview.TextGrid, text, languageFor(p.curPath))
}

// lineHeight 是一行预览的高度（像素）。
func (p *filePanel) lineHeight() float32 {
	if h := p.preview.PositionForCursorLocation(1, 0).Y - p.preview.PositionForCursorLocation(0, 0).Y; h > 0 {
		return h
	}
	return fyne.MeasureText("X", theme.TextSize(), fyne.TextStyle{Monospace: true}).Height
}

func (p *filePanel) toggleEdit() {
	if p.curPath == "" {
		p.info.SetText("先从左边的文件树选一个文件")
		return
	}
	if p.mode == "view" {
		p.mode = "edit"
		// 编辑时下方保留一块实时高亮镜像：Fyne 的 Entry 不能带高亮，但可以
		// 把高亮放在它旁边。防抖 250ms，见 scheduleHighlight。
		p.editHost = container.NewVSplit(p.editor, p.previewScroll)
		p.editHost.SetOffset(0.55)
		p.host.Objects = []fyne.CanvasObject{p.editHost}
		p.host.Refresh()
		p.refreshEditPreview()
		p.editBtn.SetText("预览")
		// 从 Spring 面板/诊断定位过来的文件，进编辑也要落在同一行。
		if p.jumpLine > 0 {
			p.locateEditor(p.jumpLine)
			p.info.SetText(fmt.Sprintf("编辑 · 光标已定位 %s:%d", p.curPath, p.jumpLine))
		}
		return
	}
	p.mode = "view"
	p.editHost = nil
	p.highlightGen++ // 丢掉在飞的防抖刷新
	p.host.Objects = []fyne.CanvasObject{p.previewScroll}
	p.host.Refresh()
	p.editBtn.SetText("编辑")
	// 从编辑回到预览时用编辑框里的内容重画：所见即即将保存的内容。
	p.preview.SetText(p.editor.Text)
	applyHighlight(p.preview.TextGrid, p.editor.Text, languageFor(p.curPath))
	// SetText 会把滚动归零：有定位过的行就再滚一次，别让来回切标签把位置丢掉。
	if p.jumpLine > 0 {
		p.jumpToLine(p.jumpLine)
	}
}

func (p *filePanel) save() {
	if p.curPath == "" {
		return
	}
	c, ok := p.client()
	if !ok {
		return
	}
	if err := c.WriteFile(p.key, p.curPath, p.editor.Text); err != nil {
		p.info.SetText("保存失败：" + err.Error())
		return
	}
	p.content = p.editor.Text
	p.setDirty(false)
	p.info.SetText("已保存 " + p.curPath + "（" + fmt.Sprintf("%d 行", countLines(p.content)) + "）")
	p.preview.SetText(p.editor.Text)
	applyHighlight(p.preview.TextGrid, p.editor.Text, languageFor(p.curPath))
}

func (p *filePanel) setDirty(d bool) {
	if p.dirty == d {
		return
	}
	p.dirty = d
	if p.curPath != "" {
		mark := ""
		if d {
			mark = " *"
		}
		p.pathLabel.SetText(p.curPath + mark)
	}
}

// undo 撤回该项目最近一次文件效果。栈在 daemon 侧（跨 GUI/CLI 生效），
// 所以撤回的是"真正保存过的那一次"，不是界面里未保存的改动。
func (p *filePanel) undo() {
	c, ok := p.client()
	if !ok {
		return
	}
	key := p.key
	go func() {
		res, err := c.RevertLast(key)
		if err != nil {
			fyne.Do(func() {
				if p.key != key {
					return
				}
				p.info.SetText("撤回失败：" + err.Error())
				p.g.action.SetText("撤回：" + err.Error())
			})
			return
		}
		fyne.Do(func() {
			// 网络回来时可能已经切了项目：结果不属于当前上下文，丢弃。
			if p.key != key {
				return
			}
			e := res.Reverted
			msg := fmt.Sprintf("已撤回 #%d %s（剩余 %d 条）", e.Seq, e.Path, res.Remaining)
			p.g.action.SetText(msg)
			if p.curPath != e.Path {
				p.info.SetText(msg)
				return
			}
			if e.Kind == effects.KindDelete || e.HadTarget {
				p.openFile(e.Path) // 重新读回磁盘上的内容
				p.info.SetText(msg)
				return
			}
			// 新建文件的逆是删除：清掉预览/编辑框，别让界面留着一个已不存在的文件。
			p.curPath = ""
			p.content = ""
			p.preview.SetText(" ")
			p.editor.SetText("")
			p.pathLabel.SetText("已撤回新建：" + e.Path)
			p.setDirty(false)
			p.info.SetText(msg)
		})
	}()
}

// redo 重做该项目最近一次被撤回的文件效果。正向载荷（写效果的新内容）
// 在撤回时已经留好，所以重做能恢复成"撤回前的样子"；没有正向载荷的老记录
// 会明确报错，而不是偷偷写坏文件。
func (p *filePanel) redo() {
	c, ok := p.client()
	if !ok {
		return
	}
	key := p.key
	go func() {
		res, err := c.Redo(key)
		if err != nil {
			fyne.Do(func() {
				if p.key != key {
					return
				}
				p.info.SetText("重做失败：" + err.Error())
				p.g.action.SetText("重做：" + err.Error())
			})
			return
		}
		fyne.Do(func() {
			if p.key != key {
				return
			}
			e := res.Redoed
			msg := fmt.Sprintf("已重做 #%d %s（剩余 %d 条）", e.Seq, e.Path, res.Remaining)
			p.g.action.SetText(msg)
			if e.Kind == effects.KindWrite {
				p.openFile(e.Path) // 恢复的新内容要重新读回磁盘
				p.info.SetText(msg)
				return
			}
			// 删除的正向是"再删一次"：文件已经不存在，清掉界面残留。
			if p.curPath == e.Path {
				p.curPath = ""
				p.content = ""
				p.preview.SetText(" ")
				p.editor.SetText("")
				p.pathLabel.SetText("已重做删除：" + e.Path)
				p.setDirty(false)
			}
			p.info.SetText(msg)
		})
	}()
}

func (p *filePanel) saveIfDirty() bool {
	if !p.dirty || p.curPath == "" {
		return true
	}
	p.save()
	return !p.dirty
}

// exportArchive 导出效果归档（zip）：栈 + 重做栈 + 全部备份载荷，可搬到另一台
// 设备导入后继续撤回/重做。
//
// 用路径输入框而不是系统"另存为"对话框：Fyne 的文件对话框在桌面 driver 下
// 依赖 storage 抽象，写本机绝对路径不可靠；输入框预填默认路径（用户主目录），
// 用户改一下就行，行为确定、也能被测试驱动。
func (p *filePanel) exportArchive() {
	c, ok := p.client()
	if !ok {
		return
	}
	key := p.key

	pathEntry := widget.NewEntry()
	pathEntry.Text = defaultArchivePath(key)
	pathEntry.TextStyle = fyne.TextStyle{Monospace: true}
	pathEntry.SetPlaceHolder("归档要保存到的 .zip 路径")

	hint := widget.NewLabel("导出当前项目的可撤回文件效果（zip）：\n" +
		"含效果栈、重做栈与全部备份载荷，导入另一台设备后仍可撤回/重做。")
	hint.Wrapping = fyne.TextWrapWord

	form := dialog.NewForm("导出效果归档", "导出", "取消",
		[]*widget.FormItem{
			{Widget: hint},
			widget.NewFormItem("保存到", pathEntry),
		},
		func(ok bool) {
			if !ok {
				return
			}
			target := strings.TrimSpace(pathEntry.Text)
			if target == "" {
				p.info.SetText("导出取消：没有填保存路径")
				return
			}
			if !strings.HasSuffix(strings.ToLower(target), ".zip") {
				p.info.SetText("导出取消：文件名应以 .zip 结尾")
				return
			}
			p.execExportArchive(c, key, target)
		}, p.g.win)
	form.Resize(fyne.NewSize(620, 260))
	form.Show()
}

// execExportArchive 在后台向 daemon 要归档字节并写文件。导出期间界面不阻塞。
func (p *filePanel) execExportArchive(c *api.Client, key, target string) {
	go func() {
		data, err := c.ExportEffectsArchive(key)
		if err != nil {
			fyne.Do(func() {
				if p.key != key {
					return
				}
				msg := "导出失败：" + err.Error()
				p.info.SetText(msg)
				p.g.action.SetText("导出：" + err.Error())
			})
			return
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			fyne.Do(func() {
				if p.key != key {
					return
				}
				msg := "导出失败：建目录 " + filepath.Dir(target) + " 失败：" + err.Error()
				p.info.SetText(msg)
				p.g.action.SetText("导出：" + err.Error())
			})
			return
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			fyne.Do(func() {
				if p.key != key {
					return
				}
				msg := "导出失败：写文件 " + target + " 失败：" + err.Error()
				p.info.SetText(msg)
				p.g.action.SetText("导出：" + err.Error())
			})
			return
		}
		fyne.Do(func() {
			if p.key != key {
				return
			}
			msg := fmt.Sprintf("已导出效果归档：%s（%d KB）", target, len(data)/1024)
			p.info.SetText(msg)
			p.g.action.SetText(msg)
		})
	}()
}

// defaultArchivePath 给导出对话框一个预填路径：用户主目录下的 <项目>-effects.zip。
// 项目 id 可能含路径分隔符或 ".." 之类不适合做文件名的字符，这里整个换成
// "project"——宁可名字不好看，也不能让预填路径落到主目录之外。
func defaultArchivePath(projectID string) string {
	name := strings.TrimSpace(projectID)
	bad := name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\:*?"<>|`) || strings.Contains(name, "..")
	if bad {
		name = "project"
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, name+"-effects.zip")
}

// batchRevert 批量撤回：弹一个输入框让用户填编号列表（如 "3,1,5"），按 Seq 降序
// 逐条撤。GUI 的文件树是"单选"模型，给每行加复选框意味着把 Tree 换成自绘列表，
// 代价远超收益——编号就在「撤回」下拉的效果栈里，直接填更快，而且和 CLI 的
// --seq N,M 语义完全一致。任一条失败即停并报告已撤到哪。
func (p *filePanel) batchRevert() {
	c, ok := p.client()
	if !ok {
		return
	}
	key := p.key

	// 先拉效果栈填提示，让用户对着编号勾；拉不到也允许继续（用户可能刚在别处看过编号）。
	// 冲突表随栈一起来：乱序撤回会顶掉后写的行标 ⚠，把已知限制变成撤回前的可见警告。
	hintLabel := widget.NewLabel("")
	refreshHint := func(path string) {
		es, err := c.EffectsPath(key, 50, path)
		if err != nil || es == nil || len(es.Effects) == 0 {
			hintLabel.SetText("效果栈里没有匹配的记录（路径前缀 " + path + "）\n输入要撤回的编号，逗号分隔（如 3,1,5）：")
			return
		}
		var b strings.Builder
		b.WriteString("效果栈（最近在前）：\n")
		for _, e := range es.Effects {
			kind := "写"
			if e.Kind == effects.KindDelete {
				kind = "删"
			}
			warn := ""
			if len(es.Conflicts[e.Seq]) > 0 {
				warn = " ⚠撤它会顶掉后写的同路径"
			}
			fmt.Fprintf(&b, "  #%d %s %s%s\n", e.Seq, kind, e.Path, warn)
		}
		b.WriteString("\n输入要撤回的编号，逗号分隔（如 3,1,5）：")
		hintLabel.SetText(b.String())
	}
	refreshHint("")

	input := widget.NewEntry()
	input.SetPlaceHolder("3,1,5")
	input.MultiLine = true
	input.Wrapping = fyne.TextWrapOff
	input.TextStyle = fyne.TextStyle{Monospace: true}

	// 路径过滤字段：键入即重拉过滤后的栈（本地 daemon，不需要防抖）。
	pathEntry := widget.NewEntry()
	pathEntry.SetPlaceHolder("src/（可选）")
	pathEntry.MultiLine = false
	pathEntry.TextStyle = fyne.TextStyle{Monospace: true}
	pathEntry.OnChanged = func(s string) { refreshHint(strings.TrimSpace(s)) }

	form := dialog.NewForm("批量撤回", "撤回", "取消",
		[]*widget.FormItem{
			{Widget: hintLabel}, // 自由文本提示，随路径过滤实时刷新
			widget.NewFormItem("路径过滤（可选）", pathEntry),
			widget.NewFormItem("编号", input),
		},
		func(ok bool) {
			if !ok {
				return
			}
			spec := strings.TrimSpace(input.Text)
			if spec == "" {
				p.info.SetText("批量撤回已取消：没有填编号")
				return
			}
			seqs, err := effects.ParseSeqList(spec)
			if err != nil {
				p.info.SetText(err.Error())
				return
			}
			p.execBatchRevert(c, key, seqs)
		}, p.g.win)
	form.Resize(fyne.NewSize(560, 460))
	form.Show()
}

// execBatchRevert 在后台逐条撤回 seqs（已按 Seq 降序），全部完成后回读效果栈与
// 当前文件。顺序循环有意不做并发：撤回必须彼此有序（先撤较新的），并发会乱。
//
// 撞冲突（服务端 409）时不静默失败：弹确认框告诉用户"会覆盖后写的 #N"，
// 确认后以 force=true 重试同一批。force 只影响这一批，不改变服务端的默认安全语义。
func (p *filePanel) execBatchRevert(c *api.Client, key string, seqs []int64) {
	go func() {
		undone, lastPath, err := p.revertSeqs(c, key, seqs, false)
		if err == nil {
			msg := fmt.Sprintf("已批量撤回 %d 条：%v", len(undone), undone)
			fyne.Do(func() {
				// 网络回来时可能已经切了项目：结果不属于当前上下文，丢弃。
				if p.key != key {
					return
				}
				p.g.action.SetText(msg)
				p.info.SetText(msg)
				p.refreshViewedFile(c, key, lastPath)
			})
			return
		}
		var he *api.HTTPError
		if !errors.As(err, &he) || (!he.IsCode(api.CodeConflict) && he.StatusCode != http.StatusConflict) {
			fyne.Do(func() {
				if p.key != key {
					return
				}
				errText := fmt.Sprintf("批量撤回在第 %d 条后停止：%v（已撤 %d 条）", seqs[len(undone)], err, len(undone))
				p.info.SetText(errText)
				p.g.action.SetText("批量撤回：" + errText)
			})
			return
		}
		// 冲突：先确认，再以 force 重试**剩下没撤的**——前 len(undone) 条已经
		// 真的撤掉了，重试时再带上它们会对着不存在的编号报错。
		remaining := seqs[len(undone):]
		fyne.Do(func() {
			if p.key != key {
				return
			}
			dialog.ShowConfirm("撤回会覆盖后写的效果",
				fmt.Sprintf("%s\n\n仍要撤回 %v 吗？（已撤 %d 条）", he.Message, remaining, len(undone)),
				func(ok bool) {
					if !ok {
						return
					}
					p.execBatchRevertForce(c, key, remaining)
				}, p.g.win)
		})
	}()
}

// execBatchRevertForce 是冲突确认后的强制重试（force=true）。
func (p *filePanel) execBatchRevertForce(c *api.Client, key string, seqs []int64) {
	go func() {
		undone, lastPath, err := p.revertSeqs(c, key, seqs, true)
		if err != nil {
			fyne.Do(func() {
				if p.key != key {
					return
				}
				errText := fmt.Sprintf("强制撤回失败：%v（已撤 %d 条）", err, len(undone))
				p.info.SetText(errText)
				p.g.action.SetText("批量撤回：" + errText)
			})
			return
		}
		msg := fmt.Sprintf("已强制撤回 %d 条：%v", len(undone), undone)
		fyne.Do(func() {
			if p.key != key {
				return
			}
			p.g.action.SetText(msg)
			p.info.SetText(msg)
			p.refreshViewedFile(c, key, lastPath)
		})
	}()
}

// revertSeqs 逐条撤回，返回已撤编号、最后一条的路径与错误（错误里可能带 409 冲突）。
func (p *filePanel) revertSeqs(c *api.Client, key string, seqs []int64, force bool) ([]int64, string, error) {
	var undone []int64
	var lastPath string
	for _, n := range seqs {
		res, err := c.RevertForce(key, n, force)
		if err != nil {
			return undone, lastPath, fmt.Errorf("第 %d 条：%w", n, err)
		}
		undone = append(undone, res.Reverted.Seq)
		lastPath = res.Reverted.Path
	}
	return undone, lastPath, nil
}

// refreshViewedFile 按批量里最后撤的那条刷新当前文件视图：不存在就清空，还在就重读。
func (p *filePanel) refreshViewedFile(c *api.Client, key, lastPath string) {
	if lastPath == "" {
		return
	}
	if _, err := c.ReadFile(key, lastPath); err != nil {
		if p.curPath == lastPath {
			p.curPath = ""
			p.content = ""
			p.preview.SetText(" ")
			p.editor.SetText("")
			p.pathLabel.SetText("已撤回：" + lastPath)
			p.setDirty(false)
		}
		return
	}
	if p.curPath == lastPath {
		p.openFile(lastPath)
	}
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func isBinary(s string) bool {
	head := s
	if len(head) > 8000 {
		head = head[:8000]
	}
	if strings.ContainsRune(head, 0) {
		return true
	}
	// 头部不是合法 UTF-8（且像随机字节）就按二进制处理：预览出来只是一屏乱码。
	return !utf8.ValidString(head) && strings.ContainsAny(head, "\x00\x01\x02\x03")
}

func errText(err error) string {
	if err == nil {
		return "未知错误"
	}
	return err.Error()
}
