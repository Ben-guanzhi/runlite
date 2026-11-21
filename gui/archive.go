package main

// archive.go — 效果归档的 GUI 入口：导出（见 files.go 的 exportArchive）与导入。
//
// 导入的交互比导出多一步：必须指定**目标项目**（效果要映射到谁），而且目标项目
// 已有效果栈时服务端会拒绝（409 TARGET_NOT_EMPTY）——这时弹确认框问用户是否覆盖，
// 确认后带 replace 重试。两条路径的语义与 CLI `effects import` 完全一致。

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/api"
)

// importArchive 导入效果归档：选归档路径 + 选目标项目 → 导入。
// 目标项目必须显式选——导入是把效果映射到某个项目的动作，猜错会把效果装到
// 别的项目上（虽然不会破坏源数据，但目标项目的栈会莫名其妙多出东西）。
func (g *gui) importArchive() {
	c, err := g.ensureClient()
	if err != nil || c == nil {
		return
	}

	// 目标项目下拉：列出所有已注册项目。
	options := g.projectOptions()
	if len(options) == 0 {
		dialog.ShowError(fmt.Errorf("还没有注册任何项目，先添加一个再导入"), g.win)
		return
	}

	pathEntry := widget.NewEntry()
	pathEntry.TextStyle = fyne.TextStyle{Monospace: true}
	pathEntry.SetPlaceHolder("要导入的 .zip 归档路径")

	targetSelect := widget.NewSelect(options, nil)

	hint := widget.NewLabel("把另一台设备导出的效果归档导入当前项目：\n" +
		"含效果栈、重做栈与全部备份载荷，导入后仍可撤回/重做。\n" +
		"目标项目已有效果时会先确认，不会直接覆盖。")
	hint.Wrapping = fyne.TextWrapWord

	form := dialog.NewForm("导入效果归档", "导入", "取消",
		[]*widget.FormItem{
			{Widget: hint},
			widget.NewFormItem("归档文件", pathEntry),
			widget.NewFormItem("目标项目", targetSelect),
		},
		func(ok bool) {
			if !ok {
				return
			}
			path := strings.TrimSpace(pathEntry.Text)
			if path == "" {
				g.action.SetText("导入：没有填归档路径")
				return
			}
			if !strings.HasSuffix(strings.ToLower(path), ".zip") {
				g.action.SetText("导入：文件名应以 .zip 结尾")
				return
			}
			target := targetSelect.Selected
			if target == "" {
				g.action.SetText("导入：没有选目标项目")
				return
			}
			p, found := g.projectByOption(target)
			if !found {
				g.action.SetText("导入：目标项目已不在列表里，选一个当前存在的项目")
				return
			}
			g.execImportArchive(c, p.ID, path, false)
		}, g.win)
	form.Resize(fyne.NewSize(640, 340))
	form.Show()
}

// projectOptions 把已注册项目列成下拉选项（显示名 + 目录，便于区分同名项目）。
func (g *gui) projectOptions() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.proj))
	for _, p := range g.proj {
		out = append(out, projectOptionLabel(p))
	}
	return out
}

// projectOptionLabel 是下拉里的一项：名字 + 目录（同名项目靠目录区分）。
func projectOptionLabel(p api.ProjectView) string {
	if p.Dir == "" {
		return p.Name
	}
	return p.Name + "  (" + p.Dir + ")"
}

// projectByOption 按选项文本反查项目。
func (g *gui) projectByOption(label string) (api.ProjectView, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.proj {
		if projectOptionLabel(p) == label {
			return p, true
		}
	}
	return api.ProjectView{}, false
}

// execImportArchive 读归档 → 上传 daemon → 导入。
// 服务端因"目标非空"拒绝时（409 + TARGET_NOT_EMPTY）弹确认框问是否覆盖，
// 确认后带 replace 重试——两次都不做的话，界面必须说清为什么没导进去。
func (g *gui) execImportArchive(c *api.Client, projectID, path string, replace bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		g.action.SetText("导入失败：" + err.Error())
		return
	}
	go func() {
		rep, err := c.ImportEffectsArchive(projectID, data, replace)
		fyne.Do(func() {
			if err != nil {
				var he *api.HTTPError
				// 只认"目标非空"这一类：409 也可能是别的冲突（比如效果冲突），
				// 拿它去问"要不要覆盖"是错的——那会盖掉用户没同意的东西。
				// 机器码优先；旧 daemon 没有 code 时才退回按状态码判断。
				isTargetFull := false
				if errors.As(err, &he) {
					isTargetFull = he.IsCode(api.CodeTargetNotEmpty) ||
						(he.Code == "" && he.StatusCode == 409)
				}
				if isTargetFull && !replace {
					dialog.ShowConfirm("目标项目已有效果",
						he.Message+"\n\n要用归档覆盖目标项目现有的效果吗？（现有效果会被清空）",
						func(yes bool) {
							if !yes {
								g.action.SetText("导入已取消：目标项目已有效果")
								return
							}
							g.execImportArchive(c, projectID, path, true)
						}, g.win)
					return
				}
				msg := "导入失败：" + err.Error()
				g.action.SetText(msg)
				g.status.SetText(msg)
				return
			}
			action := "已导入"
			if rep.Replaced {
				action = "已覆盖导入"
			}
			msg := fmt.Sprintf("%s %d 条效果、%d 条重做记录（备份 %d 个文件）",
				action, rep.EffectCount, rep.RedoCount, rep.FileCount)
			if rep.SourceName != "" {
				msg += "；来源项目：" + rep.SourceName
			}
			g.action.SetText(msg)
			g.status.SetText(msg)
			g.refreshProjects()
		})
	}()
}
