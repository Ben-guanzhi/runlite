package service

import (
	"strings"
	"testing"

	"runlite/internal/project"
)

func mustFind(t *testing.T, p *project.Project, key, want string) *project.LaunchConfig {
	t.Helper()
	cfg, err := pickBuildConfig(p, key)
	if err != nil {
		t.Fatalf("pickBuildConfig(%q): %v", key, err)
	}
	if want != "" && cfg.ID != want {
		t.Fatalf("pickBuildConfig(%q) = %q，想要 %q", key, cfg.ID, want)
	}
	return cfg
}

// 默认打包语义跟 jrunner 一致：有 jib 就走 jib（推镜像），没有才回落到 package/build。
func TestPickBuildConfigPrefersJib(t *testing.T) {
	p := &project.Project{Name: "demo", Kind: project.KindMaven, Configs: []project.LaunchConfig{
		{ID: "spring-boot-run", Task: "spring-boot:run"},
		{ID: "package", Task: "package", Build: true},
		{ID: "jib", Task: "jib:build", Build: true},
	}}
	cfg := mustFind(t, p, "", "jib")
	if !cfg.Build {
		t.Fatal("jib 配置必须标记为一次性构建")
	}
}

func TestPickBuildConfigModuleTarget(t *testing.T) {
	p := &project.Project{Name: "demo", Kind: project.KindMaven, Configs: []project.LaunchConfig{
		{ID: "jib", Task: "jib:build", Build: true},
		{ID: "module:app", Module: "app", Task: "spring-boot:run"},
		{ID: "module:app:jib", Module: "app", Task: "jib:build", Build: true},
	}}
	cfg := mustFind(t, p, "module:app", "module:app:jib")
	if cfg.Module != "app" {
		t.Fatalf("模块打包配置的 Module = %q，想要 app", cfg.Module)
	}
}

// 项目没有任何构建配置时也要给出确定的兜底（否则"打包"按钮要么消失要么随机）。
func TestPickBuildConfigFallsBackByKind(t *testing.T) {
	maven := &project.Project{Name: "m", Kind: project.KindMaven}
	cfg := mustFind(t, maven, "", "package")
	if !cfg.Build || cfg.Task != "package" || strings.Join(cfg.Args, " ") != "-DskipTests" {
		t.Fatalf("maven 兜底打包配置不对：%+v", cfg)
	}

	gradle := &project.Project{Name: "g", Kind: project.KindGradle}
	if cfg := mustFind(t, gradle, "", "build"); cfg.Task != "build" {
		t.Fatalf("gradle 兜底打包配置不对：%+v", cfg)
	}

	jar := &project.Project{Name: "j", Kind: project.KindJar}
	if _, err := pickBuildConfig(jar, ""); err == nil {
		t.Fatal("jar 项目没有构建配置时该明确报错，而不是给一条假的打包命令")
	}
}

// target 写错要报错并列出可用项，不能静默挑一个别的。
func TestPickBuildConfigUnknownTargetListsChoices(t *testing.T) {
	p := &project.Project{Name: "demo", Kind: project.KindMaven, Configs: []project.LaunchConfig{
		{ID: "package", Task: "package", Build: true},
	}}
	_, err := pickBuildConfig(p, "nope")
	if err == nil {
		t.Fatal("未知 target 该报错")
	}
	if !strings.Contains(err.Error(), "package") {
		t.Fatalf("错误里应列出可用配置，实得 %v", err)
	}
}
