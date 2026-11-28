package main

// 测试运行：和 IDEA 的 Run 工具窗口同一件事——用项目自己的 test 任务跑一遍，
// 把 JUnit 报告变成可读的结果。请求是同步的（daemon 等测试进程退出才回），
// 所以整段放在 goroutine 里，界面只负责“进行中”和最后的结果对话框。

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/service"
	"runlite/internal/testrun"
)

func (g *gui) askTests() {
	p, ok := g.selected()
	if !ok {
		g.action.SetText("测试：先在左侧选一个项目")
		return
	}
	filter := widget.NewEntry()
	filter.SetPlaceHolder("可选：com.demo.UserServiceTest 或 UserServiceTest#save")
	hint := widget.NewLabel("用项目自己的构建命令运行（mvn test / gradlew test），完成后解析 JUnit 报告。\n首次运行要下载依赖，可能几分钟；测试期间该项目不能同时启动服务。")
	hint.Wrapping = fyne.TextWrapWord

	form := dialog.NewForm("运行测试", "运行", "取消",
		[]*widget.FormItem{
			{Widget: hint},
			widget.NewFormItem("过滤", filter),
		},
		func(ok bool) {
			if !ok {
				return
			}
			g.startTests(p.ID, p.Name, strings.TrimSpace(filter.Text))
		}, g.win)
	form.Resize(fyne.NewSize(620, 270))
	form.Show()
}

// startTests 在后台跑测试；结果（含失败明细）用一个可滚动的对话框展示。
func (g *gui) startTests(key, name, filter string) {
	g.action.SetText("测试：运行中…")
	go func() {
		c, err := g.ensureClient()
		var out *service.TestOutcome
		if err == nil {
			out, err = c.RunTests(key, filter)
		}
		text := ""
		switch {
		case err != nil && out != nil && out.Report != nil:
			text = err.Error() + "\n\n" + formatTestReport(out.Report)
		case err != nil:
			text = err.Error()
		default:
			text = formatTestReport(out.Report)
		}
		headline := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
		fyne.Do(func() {
			g.action.SetText("测试：" + headline)
			label := widget.NewLabel(text)
			label.TextStyle = fyne.TextStyle{Monospace: true}
			label.Wrapping = fyne.TextWrapWord
			d := dialog.NewCustom("测试结果 · "+name, "关闭", container.NewPadded(container.NewScroll(label)), g.win)
			d.Resize(fyne.NewSize(760, 520))
			d.Show()
		})
	}()
}

func formatTestReport(r *testrun.Report) string {
	if r == nil {
		return "没有测试报告"
	}
	var b strings.Builder
	if r.Command != "" {
		b.WriteString("命令: " + r.Command + "\n")
	}
	fmt.Fprintf(&b, "测试 %d · 失败 %d · 错误 %d · 跳过 %d · %.2fs\n",
		r.Tests, r.Failures, r.Errors, r.Skipped, r.Time)
	switch {
	case r.Tests == 0:
		b.WriteString("\n没有找到测试用例。")
	case r.Passed:
		b.WriteString("\n全部通过。")
	default:
		b.WriteString("\n失败/错误明细：\n")
		for _, c := range r.Cases {
			if c.Status != "failed" && c.Status != "error" {
				continue
			}
			name := c.Name
			if c.Class != "" {
				name = c.Class + "#" + c.Name
			}
			fmt.Fprintf(&b, "  %-6s %s\n         %s\n", strings.ToUpper(c.Status), name, c.Message)
		}
	}
	return b.String()
}
