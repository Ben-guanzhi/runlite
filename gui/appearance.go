package main

// 外观：跟随系统 / 浅色 / 深色。选择写进 Fyne 的 Preferences（每个 app id 一份，
// 落在用户配置目录），下次启动直接生效——和 jrunner 把 appearanceMode 写进
// UserDefaults 是同一件事。

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

const appearancePrefKey = "appearance"

var appearanceOptions = []string{"跟随系统", "浅色", "深色"}

func savedAppearance(a fyne.App) string {
	if a == nil || a.Preferences() == nil {
		return appearanceOptions[0]
	}
	return a.Preferences().StringWithFallback(appearancePrefKey, appearanceOptions[0])
}

// applyAppearance 应用并记住选择。跟随系统 = Fyne 默认主题；浅/深色是显式覆盖。
func applyAppearance(a fyne.App, mode string) {
	if a == nil {
		return
	}
	switch mode {
	case "浅色":
		a.Settings().SetTheme(theme.LightTheme())
	case "深色":
		a.Settings().SetTheme(theme.DarkTheme())
	default:
		a.Settings().SetTheme(theme.DefaultTheme())
	}
	if p := a.Preferences(); p != nil {
		p.SetString(appearancePrefKey, mode)
	}
}
