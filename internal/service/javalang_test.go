package service

import (
	"path/filepath"
	"strings"
	"testing"

	"runlite/internal/lsp"
)

// TestUTF16Column 是 LSP 列的换算：BMP 字符算 1，代理对（emoji）算 2。
// 差一列 jdtls 就把请求落到相邻的符号上，所以这条必须准。
func TestUTF16Column(t *testing.T) {
	cases := []struct {
		line string
		col  int
		want int
	}{
		{"userService.find()", 0, 0},
		{"userService.find()", 4, 4},
		{"中文标识符", 2, 2},
		{"😀x", 0, 0},
		{"😀x", 1, 2},
		{"😀x", 2, 3},
		{"abc", 99, 3},
		{"abc", -1, 0},
	}
	for _, c := range cases {
		if got := utf16Column(c.line, c.col); got != c.want {
			t.Errorf("utf16Column(%q, %d) = %d, 期望 %d", c.line, c.col, got, c.want)
		}
	}
}

// TestJavaRelRejectsEscape 确认请求路径不能越出工程。
func TestJavaRelRejectsEscape(t *testing.T) {
	dir := t.TempDir()
	rel, full, err := javaRel(dir, "/src/main/java/A.java")
	if err != nil {
		t.Fatalf("正常路径被拒: %v", err)
	}
	if rel != "src/main/java/A.java" {
		t.Errorf("rel = %q", rel)
	}
	if !strings.HasPrefix(full, dir) {
		t.Errorf("full = %q, 期望在 %q 下", full, dir)
	}
	for _, bad := range []string{"../A.java", "", `C:\Windows\A.java`, "src/../../A.java"} {
		if _, _, err := javaRel(dir, bad); err == nil {
			t.Errorf("javaRel(%q) 应该报错", bad)
		}
	}
}

// TestToIdeLocations 过滤工程外位置（JDK 源码）、去重并把行号换成 1 基。
func TestToIdeLocations(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "src", "A.java")
	outside := filepath.Join(filepath.Dir(dir), "Other.java")
	locs := []lsp.Location{
		{URI: lsp.PathToURI(in), Range: lsp.Range{Start: lsp.Position{Line: 4}}},
		{URI: lsp.PathToURI(in), Range: lsp.Range{Start: lsp.Position{Line: 4}}},
		{URI: lsp.PathToURI(outside), Range: lsp.Range{Start: lsp.Position{Line: 0}}},
	}
	got := toIdeLocations(dir, locs)
	if len(got) != 1 {
		t.Fatalf("位置数 = %d, 期望 1（去重 + 过滤工程外）: %+v", len(got), got)
	}
	if got[0].File != "src/A.java" || got[0].Line != 5 || got[0].Kind != "java" {
		t.Errorf("转换结果 = %+v", got[0])
	}
}

// TestJavaServersDataDirIsSafe 保证索引目录始终落在 lsp/ 下——项目 id 由用户
// 目录推导，不能让 ".." 之类的字符把缓存写到别处。
func TestJavaServersDataDirIsSafe(t *testing.T) {
	home := t.TempDir()
	j := newJavaServers(home, nil)
	for _, key := range []string{"demo", "../../evil", `C:\x`, "", "a/b"} {
		dir := j.dataDir(key)
		rel, err := filepath.Rel(filepath.Join(home, "lsp"), dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Errorf("dataDir(%q) = %q 越出了 lsp/", key, dir)
		}
	}
}

// TestJavaStatusWithoutInstall 覆盖“没装 jdtls”的如实报告；装了也不该报未安装。
func TestJavaStatusWithoutInstall(t *testing.T) {
	t.Setenv("RUNLITE_JDTLS", "")
	j := newJavaServers(t.TempDir(), nil)
	st := j.status("demo")
	found := j.find()
	if st.Available != (found != "") {
		t.Errorf("Available = %v，但 find = %q", st.Available, found)
	}
	if !st.Available && st.Detail == "" {
		t.Error("未安装时必须给出版本/安装提示，而不是空说明")
	}
	if st.Running {
		t.Error("没启动过会话时不该报告运行中")
	}
}
