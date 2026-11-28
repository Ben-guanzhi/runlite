package main

// 编辑器补全：Ctrl+Space 或工具条的“补全”按钮，把当前文件全文（含未保存改动）
// 和光标位置发给 daemon，拿回候选再插回光标处。
//
// Java 文件先问 jdtls（语义补全：方法、字段、局部变量），拿不到再回落到静态
// 候选（Spring 注解、工程内类型、配置键、starter）。语义查询是异步的——首次
// 导入工程可能要几十秒，不能冻住界面。其它文件类型直接走静态补全。

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/api"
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
	key, path := p.key, p.curPath
	req := ide.CompletionRequest{
		Path: path, Content: p.editor.Text, Line: p.editor.CursorRow + 1, Column: p.editor.CursorColumn,
	}

	if !strings.HasSuffix(strings.ToLower(path), ".java") {
		p.staticComplete(c, key, path, req, nil)
		return
	}

	p.info.SetText("正在向 jdtls 查询补全…")
	go func() {
		res, err := c.JavaComplete(key, req)
		fyne.Do(func() {
			// 网络回来时可能已经切了项目/文件：结果不属于当前上下文，丢弃。
			if p.key != key || p.curPath != path {
				return
			}
			if err == nil && res != nil && len(res.Items) > 0 {
				p.showCompletion(res.Items)
				p.info.SetText(fmt.Sprintf("补全：%d 个候选（%s）", len(res.Items), res.Source))
				return
			}
			p.staticComplete(c, key, path, req, err)
		})
	}()
}

// staticComplete 是原来的静态路径：同步请求 daemon 的 /ide/complete。
// cause 非空表示 jdtls 刚刚失败，用来解释“为什么给的是静态候选”。
func (p *filePanel) staticComplete(c *api.Client, key, path string, req ide.CompletionRequest, cause error) {
	items, err := c.IDEComplete(key, req)
	if p.key != key || p.curPath != path {
		return
	}
	if err != nil {
		p.info.SetText("补全失败：" + err.Error())
		return
	}
	if len(items) == 0 {
		if cause != nil {
			p.info.SetText("jdtls 没有候选（" + cause.Error() + "），静态目录也没有")
			return
		}
		p.info.SetText("没有候选（光标不在可补全的位置）")
		return
	}
	p.showCompletion(items)
	if cause != nil {
		p.info.SetText(fmt.Sprintf("静态补全：%d 个候选（jdtls 不可用：%s）", len(items), cause.Error()))
	}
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
	// NewPadded：列表直接贴对话框边框时首行/末行紧贴边线，补一点内边距。
	d = dialog.NewCustom("补全", "取消", container.NewPadded(list), p.g.win)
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
