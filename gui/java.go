package main

// Java 语义跳转：把预览里点到/编辑框光标所在的位置交给 daemon，daemon 再问
// jdtls 要定义位置，拿到后走和 Spring 面板一样的 openFileAt(file, line)。
//
// 预览是 TextGrid，没有插入符，也不接受键盘焦点；所以“光标”是一个点击记录：
// 点哪一格就记哪一格，F12 用它查询。编辑模式直接用 Entry 的 CursorRow/Column。
// 这是控件能力边界，不是语义上的将就——查询用的行列与编辑器里看到的一致。

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/ide"
)

// previewGrid 在 TextGrid 上补一个 Tapped：Fyne 的 TextGrid 自己不是 Tappable，
// 也没有对外暴露“当前格”的概念（只有 CursorLocationForPosition）。
type previewGrid struct {
	*widget.TextGrid
	panel *filePanel
}

func newPreviewGrid(p *filePanel) *previewGrid {
	return &previewGrid{TextGrid: widget.NewTextGrid(), panel: p}
}

func (g *previewGrid) Tapped(ev *fyne.PointEvent) {
	row, col := g.TextGrid.CursorLocationForPosition(ev.Position)
	g.panel.setPreviewCursor(row, col)
}

// setPreviewCursor 记录预览里的点击位置（0 基行列，列按 rune）。
func (p *filePanel) setPreviewCursor(row, col int) {
	rows := len(p.preview.Rows)
	if rows == 0 {
		return
	}
	if row < 0 {
		row = 0
	}
	if row >= rows {
		row = rows - 1
	}
	line := []rune(p.preview.RowText(row))
	if col < 0 {
		col = 0
	}
	if col > len(line) {
		col = len(line)
	}
	p.hasCursor = true
	p.cursorRow, p.cursorCol = row, col
	p.info.SetText(fmt.Sprintf("光标 %s:%d:%d · F12 跳转到定义", p.curPath, row+1, col))
}

// goToDefinition 对应 IDEA 的 Ctrl+B / F12。
func (p *filePanel) goToDefinition() {
	if p.curPath == "" {
		p.info.SetText("跳转定义：先在文件树里选一个文件")
		return
	}
	if !strings.HasSuffix(strings.ToLower(p.curPath), ".java") {
		p.info.SetText("跳转定义：只支持 Java 文件（jdtls 的语言范围）")
		return
	}
	c, ok := p.client()
	if !ok {
		return
	}

	var row, col int
	var content string
	if p.mode == "edit" {
		row, col = p.editor.CursorRow, p.editor.CursorColumn
		content = p.editor.Text
	} else {
		if !p.hasCursor {
			p.info.SetText("跳转定义：先在预览里点一下要查询的位置（或切到编辑模式用光标）")
			return
		}
		row, col = p.cursorRow, p.cursorCol
		content = p.preview.Text()
	}
	key, path := p.key, p.curPath
	req := ide.PositionRequest{Path: path, Line: row + 1, Column: col, Content: content}
	p.info.SetText("正在向 jdtls 查询定义…")

	go func() {
		locs, err := c.JavaDefinition(key, req)
		fyne.Do(func() {
			// 网络回来时可能已经切了项目：结果不属于当前上下文，丢弃。
			if p.key != key || p.curPath != path {
				return
			}
			if err != nil {
				msg := "定义查询失败：" + err.Error()
				p.info.SetText(msg)
				p.g.action.SetText(msg)
				return
			}
			if len(locs) == 0 {
				p.info.SetText("没有找到定义（光标可能不在符号上，或工程还在导入）")
				return
			}
			loc := locs[0]
			p.openFileAt(loc.File, loc.Line)
			if len(locs) > 1 {
				p.info.SetText(fmt.Sprintf("定义 %s:%d（另有 %d 处候选）", loc.File, loc.Line, len(locs)-1))
			}
			p.g.action.SetText(fmt.Sprintf("定义：%s:%d", loc.File, loc.Line))
		})
	}()
}

// showJavaStatus 把 jdtls 的安装/导入状态显示给用户：没装时明确说怎么装，
// 而不是让“跳转没有反应”变成一个谜。
func (p *filePanel) showJavaStatus() {
	c, ok := p.client()
	if !ok {
		return
	}
	key := p.key
	go func() {
		st, err := c.JavaStatus(key)
		fyne.Do(func() {
			if p.key != key {
				return
			}
			if err != nil {
				p.info.SetText("Java 语义状态查询失败：" + err.Error())
				return
			}
			var b strings.Builder
			if st.Available {
				b.WriteString("jdtls: " + st.Exec + "\n")
			} else {
				b.WriteString("jdtls: 未安装\n请安装 eclipse.jdt.ls，或用 RUNLITE_JDTLS / settings.json 的 toolPaths.jdtls 指定路径。\n\n")
			}
			if st.Running {
				b.WriteString("会话: 运行中")
				if st.Ready {
					b.WriteString("（工程已导入）")
				} else {
					b.WriteString("（正在导入工程）")
				}
			} else {
				b.WriteString("会话: 未启动（第一次跳转定义时启动）")
			}
			if st.DataDir != "" {
				b.WriteString("\n索引目录: " + st.DataDir)
			}
			if st.Detail != "" {
				b.WriteString("\n" + st.Detail)
			}
			dialog.ShowInformation("Java 语义（jdtls）", b.String(), p.g.win)
		})
	}()
}
