package main

// Git 工具窗口里补的两块 IDEA 能力：
//   - 提交图（Log 左列的分支线，git graph 数据来自 daemon）；
//   - 变更列表（changelist）：把未提交文件分组，按组提交。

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

func (p *gitPanel) showGraph() {
	key := p.curKey
	if key == "" {
		p.status.SetText("提交图：先选一个项目")
		return
	}
	go func() {
		c, err := p.g.ensureClient()
		if err != nil {
			fyne.Do(func() { p.status.SetText("提交图：" + err.Error()) })
			return
		}
		nodes, err := c.GitGraph(key, 60)
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if err != nil {
				p.status.SetText("提交图失败：" + err.Error())
				return
			}
			if len(nodes) == 0 {
				p.status.SetText("提交图：没有提交")
				return
			}
			var b strings.Builder
			for _, n := range nodes {
				short := n.Hash
				if len(short) > 8 {
					short = short[:8]
				}
				fmt.Fprintf(&b, "%-8s %s  %-10s %-12s %s %s\n", n.Graph, short, n.Date, n.Author, n.Subject, n.Refs)
			}
			tg := widget.NewTextGrid()
			tg.SetText(b.String())
			content := container.NewScroll(tg)
			content.SetMinSize(fyne.NewSize(760, 420))
			d := dialog.NewCustom("提交图", "关闭", content, p.g.win)
			d.Resize(fyne.NewSize(860, 480))
			d.Show()
		})
	}()
}

func (p *gitPanel) showChangelists() {
	key := p.curKey
	if key == "" {
		p.status.SetText("变更列表：先选一个项目")
		return
	}
	go func() {
		c, err := p.g.ensureClient()
		if err != nil {
			fyne.Do(func() { p.status.SetText("变更列表：" + err.Error()) })
			return
		}
		lists, err := c.Changelists(key)
		fyne.Do(func() {
			if p.curKey != key {
				return
			}
			if err != nil {
				p.status.SetText("变更列表：" + err.Error())
				return
			}
			p.changelistDialog(key, c, lists)
		})
	}()
}

func (p *gitPanel) changelistDialog(key string, c *api.Client, lists []ide.Changelist) {
	body := widget.NewLabel("")
	body.TextStyle = fyne.TextStyle{Monospace: true}
	refresh := func(ls []ide.Changelist) {
		lists = ls
		var b strings.Builder
		for _, cl := range ls {
			fmt.Fprintf(&b, "%s（%d）\n", cl.Name, len(cl.Paths))
			for _, path := range cl.Paths {
				b.WriteString("    " + path + "\n")
			}
		}
		body.SetText(b.String())
	}
	refresh(lists)

	newName := widget.NewEntry()
	newName.SetPlaceHolder("新列表名，如：支付改动")
	createBtn := widget.NewButton("新建列表", func() {
		name := strings.TrimSpace(newName.Text)
		if name == "" {
			p.status.SetText("变更列表：名字不能为空")
			return
		}
		go func() {
			ls, err := c.ChangelistAction(key, api.ChangelistRequest{Action: "create", Name: name})
			fyne.Do(func() {
				if err != nil {
					p.status.SetText("新建列表失败：" + err.Error())
					return
				}
				refresh(ls)
				newName.SetText("")
				p.status.SetText("已新建变更列表 " + name)
			})
		}()
	})

	names := make([]string, 0, len(lists))
	for _, cl := range lists {
		names = append(names, cl.Name)
	}
	picker := widget.NewSelect(names, nil)
	if len(names) > 0 {
		picker.SetSelected(names[0])
	}

	assignBtn := widget.NewButton("把选中文件移到该列表", func() {
		ch, ok := p.selectedChange()
		if !ok {
			p.status.SetText("变更列表：先在改动列表里选一个文件")
			return
		}
		target := picker.Selected
		if target == "" {
			p.status.SetText("变更列表：先选一个目标列表")
			return
		}
		go func() {
			ls, err := c.ChangelistAction(key, api.ChangelistRequest{Action: "assign", Name: target, Paths: []string{ch.Path}})
			fyne.Do(func() {
				if err != nil {
					p.status.SetText("移动失败：" + err.Error())
					return
				}
				refresh(ls)
				p.status.SetText("已把 " + ch.Path + " 移到 " + target)
			})
		}()
	})

	commitBtn := widget.NewButton("提交该列表…", func() {
		target := picker.Selected
		if target == "" {
			p.status.SetText("变更列表：先选一个列表")
			return
		}
		var paths []string
		for _, cl := range lists {
			if cl.Name == target {
				paths = append(paths, cl.Paths...)
			}
		}
		if len(paths) == 0 {
			p.status.SetText("变更列表 " + target + " 是空的")
			return
		}
		p.commitChangelist(target, paths)
	})

	hint := widget.NewLabel("IDEA 的 changelist：文件按组归类，提交时只暂存该组的文件。默认列表始终存在。")
	hint.Wrapping = fyne.TextWrapWord

	content := container.NewBorder(
		container.NewVBox(hint, container.NewBorder(nil, nil, nil, createBtn, newName),
			container.NewBorder(nil, nil, nil, container.NewHBox(assignBtn, commitBtn), picker)),
		nil, nil, nil,
		container.NewScroll(body))
	content.Resize(fyne.NewSize(700, 420))
	d := dialog.NewCustom("变更列表", "关闭", content, p.g.win)
	d.Resize(fyne.NewSize(760, 480))
	d.Show()
}

func (p *gitPanel) commitChangelist(name string, paths []string) {
	msg := widget.NewMultiLineEntry()
	msg.SetPlaceHolder("提交信息")
	msg.SetMinRowsVisible(4)

	items := []*widget.FormItem{
		widget.NewFormItem("变更列表", widget.NewLabel(name)),
		widget.NewFormItem("文件", widget.NewLabel(strings.Join(paths, "\n"))),
		widget.NewFormItem("提交信息", msg),
	}
	d := dialog.NewForm("提交 "+name, "提交", "取消", items, func(ok bool) {
		if !ok {
			return
		}
		text := strings.TrimSpace(msg.Text)
		if text == "" {
			p.status.SetText("提交信息不能为空")
			return
		}
		p.act("提交变更列表", func(c *api.Client, k string) (string, error) {
			if err := c.GitStage(k, paths); err != nil {
				return "", err
			}
			if err := c.GitCommit(k, text, false); err != nil {
				return "", err
			}
			return "已提交变更列表 " + name, nil
		})
	}, p.g.win)
	d.Resize(fyne.NewSize(660, 440))
	d.Show()
}
