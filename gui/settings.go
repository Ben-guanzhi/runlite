package main

// 设置面板：工具路径（java/mvn/gradle/node…）+ 超时/缓冲参数。
//
// 写的是 daemon 的 ~/.runlite/settings.json（PUT /api/settings），不是 GUI 自己的
// 配置文件——工具的发现、doctor、启动环境都在 daemon 那侧，界面不能另存一份事实。

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

var toolPathKeys = []string{"java", "jdtls", "mvn", "gradle", "node", "npm", "python"}

func (g *gui) doSettings() {
	if g.win == nil {
		return
	}
	c, err := g.ensureClient()
	if err != nil {
		dialog.ShowError(err, g.win)
		return
	}
	resp, err := c.Settings()
	if err != nil {
		dialog.ShowError(fmt.Errorf("读取设置失败: %w", err), g.win)
		return
	}

	paths := map[string]*widget.Entry{}
	pathItems := make([]*widget.FormItem, 0, len(toolPathKeys))
	for _, k := range toolPathKeys {
		e := widget.NewEntry()
		e.SetPlaceHolder("留空 = 从 PATH 找")
		if v := resp.Settings.JdkPaths[k]; v != "" {
			e.SetText(v)
		}
		paths[k] = e
		pathItems = append(pathItems, widget.NewFormItem(k, e))
	}

	startTimeout := widget.NewEntry()
	startTimeout.SetPlaceHolder("默认 120s，例如 5m")
	startTimeout.SetText(resp.Settings.StartTimeout)
	stopGrace := widget.NewEntry()
	stopGrace.SetPlaceHolder("默认 15s")
	stopGrace.SetText(resp.Settings.StopGrace)
	ringSize := widget.NewEntry()
	ringSize.SetPlaceHolder("默认 2000")
	if resp.Settings.RingSize > 0 {
		ringSize.SetText(strconv.Itoa(resp.Settings.RingSize))
	}

	hint := widget.NewLabel(fmt.Sprintf("daemon %s · %s\n工具路径改完立刻用于下一次探测；超时/缓冲在 daemon 重启后生效。",
		resp.Version, resp.Home))
	hint.TextStyle = fyne.TextStyle{Monospace: true}
	hint.Wrapping = fyne.TextWrapWord

	items := make([]*widget.FormItem, 0, len(pathItems)+4)
	items = append(items, pathItems...)
	items = append(items,
		widget.NewFormItem("启动超时", startTimeout),
		widget.NewFormItem("停止宽限", stopGrace),
		widget.NewFormItem("日志缓冲行数", ringSize),
		widget.NewFormItem("", hint),
	)

	d := dialog.NewForm("设置", "保存", "取消", items, func(ok bool) {
		if !ok {
			return
		}
		in := resp.Settings
		in.JdkPaths = map[string]string{}
		for k, e := range paths {
			if v := strings.TrimSpace(e.Text); v != "" {
				in.JdkPaths[k] = v
			}
		}
		in.StartTimeout = strings.TrimSpace(startTimeout.Text)
		in.StopGrace = strings.TrimSpace(stopGrace.Text)
		for name, raw := range map[string]string{"启动超时": in.StartTimeout, "停止宽限": in.StopGrace} {
			if raw == "" {
				continue
			}
			if _, err := time.ParseDuration(raw); err != nil {
				dialog.ShowError(fmt.Errorf("%s 不是合法时长（例如 120s、5m）: %s", name, raw), g.win)
				return
			}
		}
		if v := strings.TrimSpace(ringSize.Text); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				dialog.ShowError(fmt.Errorf("日志缓冲行数要正整数，收到 %q", v), g.win)
				return
			}
			in.RingSize = n
		}
		restart, err := c.SaveSettings(&in)
		if err != nil {
			dialog.ShowError(fmt.Errorf("保存设置失败: %w", err), g.win)
			return
		}
		msg := "设置已保存"
		if restart {
			msg += "（启动超时/停止宽限/缓冲行数需重启 daemon 生效）"
		}
		g.action.SetText(msg)
	}, g.win)
	d.Resize(fyne.NewSize(640, 560))
	d.Show()
}
