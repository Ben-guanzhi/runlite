package main

// 编辑器补全：Ctrl+Space 或工具条的“补全”按钮，把当前文件全文（含未保存改动）
// 和光标位置发给 daemon，拿回候选再插回光标处。
//
// 这是"轻编辑器"能诚实做到的程度：候选来自 Spring 语义快照与配置键目录，
// 不假装是类型推导。插入时只替换光标前那个词，其余文本原样不动。

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/ide"
)

func (p *filePanel) complete() {
	if p.curPath == "" {
		p.info.SetText("补全：先在文件树里选一个文件")
		return
	}
	if p.mode != "edit" {
		p.info.SetText("补全：先点“编辑”切到编辑模式")
		return
	}
	c, ok := p.client()
	if !ok {
		return
	}
	row, col := p.editor.CursorRow, p.editor.CursorColumn
	items, err := c.IDEComplete(p.key, ide.CompletionRequest{
		Path: p.curPath, Content: p.editor.Text, Line: row + 1, Column: col,
	})
	if err != nil {
		p.info.SetText("补全失败：" + err.Error())
		return
	}
	if len(items) == 0 {
		p.info.SetText("没有候选（光标不在可补全的位置）")
		return
	}
	p.showCompletion(items)
}

func (p *filePanel) showCompletion(items []ide.CompletionItem) {
	labels := make([]string, len(items))
	for i, it := range items {
		labels[i] = fmt.Sprintf("%-28s %-10s %s", it.Label, it.Kind, it.Detail)
	}
	list := widget.NewList(
		func() int { return len(labels) },
		func() fyne.CanvasObject {
			l := widget.NewLabel("")
			l.TextStyle = fyne.TextStyle{Monospace: true}
			return l
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i >= 0 && i < len(labels) {
				o.(*widget.Label).SetText(labels[i])
			}
		},
	)
	var d *dialog.CustomDialog
	list.OnSelected = func(i widget.ListItemID) {
		if i >= 0 && i < len(items) {
			p.insertCompletion(items[i])
		}
		if d != nil {
			d.Hide()
		}
	}
	d = dialog.NewCustom("补全", "取消", list, p.g.win)
	d.Resize(fyne.NewSize(660, 400))
	d.Show()
}

func (p *filePanel) insertCompletion(it ide.CompletionItem) {
	insert := it.Insert
	if insert == "" {
		insert = it.Label
	}
	lines := strings.Split(strings.ReplaceAll(p.editor.Text, "\r\n", "\n"), "\n")
	row, col := p.editor.CursorRow, p.editor.CursorColumn
	if row < 0 || row >= len(lines) {
		p.info.SetText("补全：光标行越界")
		return
	}
	line := []rune(lines[row])
	if col < 0 {
		col = 0
	}
	if col > len(line) {
		col = len(line)
	}
	start := col
	for start > 0 && isCompletionWord(line[start-1]) {
		start--
	}
	lines[row] = string(line[:start]) + insert + string(line[col:])
	p.editor.SetText(strings.Join(lines, "\n"))
	p.editor.CursorRow = row
	p.editor.CursorColumn = start + len([]rune(insert))
	p.editor.Refresh()
	p.setDirty(true)
	p.info.SetText("已插入 " + insert)
}

func isCompletionWord(r rune) bool {
	return r == '_' || r == '$' || r == '-' ||
		(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}
