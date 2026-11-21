package main

import (
	"strings"
	"testing"

	"runlite/internal/api"
	"runlite/internal/git"
	"runlite/internal/logs"
	"runlite/internal/project"
)

func TestMatchLevelFilters(t *testing.T) {
	cases := []struct {
		level  string
		filter string
		want   bool
	}{
		{"ERROR", "仅错误", true},
		{"WARN", "仅错误", false},
		{"WARN", "错误+警告", true},
		{"INFO", "错误+警告", false},
		{"DEBUG", "INFO 及以上", false},
		{"INFO", "INFO 及以上", true},
		{"", "INFO 及以上", true}, // 无级别（普通输出）不该被筛掉
		{"TRACE", "全部", true},
	}
	for _, c := range cases {
		if got := matchLevel(c.level, c.filter); got != c.want {
			t.Errorf("matchLevel(%q, %q) = %v，想要 %v", c.level, c.filter, got, c.want)
		}
	}
}

func TestLogRowStyleColorsErrorsAndWarnings(t *testing.T) {
	errStyle := logRowStyle(logs.Line{Text: "boom", Level: "ERROR"})
	if errStyle == nil || errStyle.BackgroundColor() == nil || errStyle.TextColor() == nil {
		t.Fatalf("ERROR 行应有前景/背景色，实得 %+v", errStyle)
	}
	warnStyle := logRowStyle(logs.Line{Text: "careful", Level: "WARN"})
	if warnStyle == nil || warnStyle.BackgroundColor() == nil {
		t.Fatalf("WARN 行应有背景色，实得 %+v", warnStyle)
	}
	if plain := logRowStyle(logs.Line{Text: "hello"}); plain != nil {
		t.Fatalf("普通行不该着色，实得 %+v", plain)
	}
	// stderr 但没级别：Spring 的栈经常这样，仍要点一下。
	if st := logRowStyle(logs.Line{Text: "java.net.BindException", Err: true}); st == nil {
		t.Fatal("stderr 且无级别的行该有颜色")
	}
}

// 日志文本必须保持既有口径：gui 测试与 CLI 的 logs 都依赖这个 "! " 前缀。
func TestLogTextUnchangedByLogView(t *testing.T) {
	got := logText([]logs.Line{
		{TS: "10:00:00", Text: "started"},
		{TS: "10:00:01", Err: true, Text: "stderr line"},
	})
	if !strings.Contains(got, "10:00:00  started") {
		t.Fatalf("stdout 行格式变了：%q", got)
	}
	if !strings.Contains(got, "10:00:01 ! stderr line") {
		t.Fatalf("stderr 行格式变了：%q", got)
	}
}

func TestConfigLabelIsUniqueAndCarriesID(t *testing.T) {
	cfg := project.LaunchConfig{ID: "module:app", Label: "gradlew :app:bootRun", Module: "app"}
	label := configLabel(cfg)
	if !strings.Contains(label, "gradlew :app:bootRun") || !strings.Contains(label, "module:app") {
		t.Fatalf("配置标签同时要有可读命令与 id：%q", label)
	}
	build := configLabel(project.LaunchConfig{ID: "jib", Label: "mvn jib:build", Build: true})
	if !strings.Contains(build, "打包") {
		t.Fatalf("一次性构建要在标签上标出来：%q", build)
	}
}

func TestProfileLabelsFollowAndProfiles(t *testing.T) {
	p := api.ProjectView{Profiles: []string{"dev", "prod"}, DefaultProfile: "dev"}
	labels := profileLabels(p, project.LaunchConfig{})
	if len(labels) != 3 || !strings.HasPrefix(labels[0], followProfileOption) {
		t.Fatalf("profile 选项应是 跟随 + dev + prod，实得 %+v", labels)
	}
	if !strings.Contains(labels[0], "dev") {
		t.Fatalf("跟随项该带上默认值提示，实得 %q", labels[0])
	}
	if got := profileLabel(p, project.LaunchConfig{Profile: "prod"}); got != "prod" {
		t.Fatalf("显式 profile 应原样显示，实得 %q", got)
	}
	if got := profileLabel(p, project.LaunchConfig{}); !strings.HasPrefix(got, followProfileOption) {
		t.Fatalf("空 profile 应显示跟随，实得 %q", got)
	}
}

func TestBranchLabelMatchesSelectOptions(t *testing.T) {
	clean := &git.Status{Branch: "dev", IsRepo: true}
	if got := branchLabel(clean); got != "dev" {
		t.Fatalf("branchLabel(clean) = %q，想要 dev", got)
	}
	// 有未提交改动也必须返回裸分支名：拼 " ●" 会让 Select.SetSelected 找不到选项，
	// 工具栏的"分支"下拉就显示空白（本机截图里就是这样）。
	dirty := &git.Status{Branch: "dev", IsRepo: true, IsDirty: true, ChangedCount: 2}
	if got := branchLabel(dirty); got != "dev" {
		t.Fatalf("branchLabel(dirty) = %q，必须是下拉里存在的裸分支名", got)
	}
	detached := &git.Status{Branch: "4307343", IsRepo: true, IsDetached: true}
	if got := branchLabel(detached); got != "detached 4307343" {
		t.Fatalf("branchLabel(detached) = %q", got)
	}
	if got := branchLabel(&git.Status{}); got != "（不是 git 仓库）" {
		t.Fatalf("非仓库 branchLabel = %q", got)
	}
}

func TestCountLinesAndBinaryDetection(t *testing.T) {
	if got := countLines(""); got != 0 {
		t.Errorf("空文件应有 0 行，实得 %d", got)
	}
	if got := countLines("a\nb\nc"); got != 3 {
		t.Errorf("三行应算 3，实得 %d", got)
	}
	if !isBinary("PK\x00\x01garbage") {
		t.Error("含 NUL 的内容应判为二进制")
	}
	if isBinary("普通文本\n第二行") {
		t.Error("UTF-8 文本被误判成二进制")
	}
}

func TestNodeLabelShowsBaseName(t *testing.T) {
	if got := nodeLabel("src/main/java", true); !strings.Contains(got, "java") {
		t.Errorf("目录节点应显示末段名字，实得 %q", got)
	}
	if got := nodeLabel("application.yml", false); !strings.Contains(got, "application.yml") {
		t.Errorf("文件节点应显示文件名，实得 %q", got)
	}
}
