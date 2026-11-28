package main

// Git 工具窗口的交互测试：走真 widget 回调 + 真 daemon + 真 git 仓库。
//
// 这一层要验的是"IDEA 的分组语义在界面上成立"——同一个文件同时改了索引和工作区时
// 必须出现在两组里、状态字母对、点暂存/取消暂存会让它换组。git 本身的行为在
// internal/git 里测，接口形状在 internal/api 里测，这里只测界面。

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"runlite/internal/api"
	"runlite/internal/service"
)

// gitFixture 建一个临时 git 仓库并注册成项目，返回 client 与项目 id。
func gitFixture(t *testing.T, home string) (*api.Client, string, string) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")

	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = os.Environ()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("checkout", "-b", "main")
	writeFile(t, dir, "src/main/resources/application.yml", "server:\n  port: 8080\n")
	runGit("add", ".")
	runGit("commit", "-m", "init")

	added, err := c.Add(service.AddRequest{Dir: dir, Name: "git-fixture", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add 夹具: %v", err)
	}
	return c, added.ID, dir
}

func writeFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// waitGitPanel 等 Git 面板拿到这个项目的工作区状态（refresh 是 goroutine）。
func waitGitPanel(t *testing.T, g *gui, key string, want func(*gitPanel) bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		got := false
		done := make(chan struct{})
		go func() {
			// 面板状态只在 UI 线程改；用 fyne.Do 读，避免 data race。
			fyne.Do(func() {
				got = g.gitPane.curKey == key && g.gitPane.ws != nil && want(g.gitPane)
				close(done)
			})
		}()
		<-done
		if got {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("30s 内 Git 面板没拿到期望状态")
}

// TestGitPanelGroupsStagedAndUnstaged 钉住 IDEA 的分组：同一个文件既在暂存区
// 又在工作区有改动时，两行都要出现。
func TestGitPanelGroupsStagedAndUnstaged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	c, key, dir := gitFixture(t, home)

	// 同一个文件：先暂存一版，再改一版。
	writeFile(t, dir, "src/main/resources/application.yml", "server:\n  port: 9090\n")
	if err := c.GitStage(key, []string{"src/main/resources/application.yml"}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	writeFile(t, dir, "src/main/resources/application.yml", "server:\n  port: 9091\n")
	writeFile(t, dir, "notes.txt", "scratch\n")

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("git-test")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))

	g.refreshProjects()
	g.waitIdle(t, 30*time.Second)

	// 选中项目会让 OnSelected 里 reset + refresh Git 面板。
	selectProject(t, g, key)
	g.gitPane.refresh()
	waitGitPanel(t, g, key, func(p *gitPanel) bool {
		return p.ws != nil && len(p.ws.Changes) >= 3
	})

	// 界面上的行：分组标题 + 每条改动。
	var stagedRows, unstagedRows int
	var sawHeaderStaged, sawHeaderUnstaged bool
	for _, r := range g.gitPane.rows {
		if r.header {
			if strings.HasPrefix(r.title, "已暂存") {
				sawHeaderStaged = true
			}
			if strings.HasPrefix(r.title, "未暂存") {
				sawHeaderUnstaged = true
			}
			continue
		}
		if r.change.Staged {
			stagedRows++
		} else {
			unstagedRows++
		}
	}
	if !sawHeaderStaged || !sawHeaderUnstaged {
		t.Errorf("缺少分组标题：staged=%v unstaged=%v rows=%+v",
			sawHeaderStaged, sawHeaderUnstaged, g.gitPane.rows)
	}
	if stagedRows == 0 || unstagedRows == 0 {
		t.Errorf("两组都该有内容：staged=%d unstaged=%d", stagedRows, unstagedRows)
	}

	// 分支与 ahead/behind 的标题区。
	if !strings.Contains(g.gitPane.branch.Text, "main") {
		t.Errorf("分支标签 = %q", g.gitPane.branch.Text)
	}

	// 未跟踪文件用 ? 标记，和 IDEA 一致。
	var sawUntracked bool
	for _, r := range g.gitPane.rows {
		if !r.header && r.change.Path == "notes.txt" {
			if got := changeLabel(r.change); !strings.Contains(got, "?") {
				t.Errorf("未跟踪文件的标记 = %q, 期望带 ?", got)
			}
			sawUntracked = true
		}
	}
	if !sawUntracked {
		t.Errorf("notes.txt 应作为未跟踪改动出现，rows=%+v", g.gitPane.rows)
	}
}

// TestGitPanelStageMovesFileBetweenGroups：点"暂存"后同一文件从"未暂存"移到"已暂存"。
func TestGitPanelStageMovesFileBetweenGroups(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	_, key, dir := gitFixture(t, home)

	writeFile(t, dir, "notes.txt", "hello\n")

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("git-test")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))

	g.refreshProjects()
	g.waitIdle(t, 30*time.Second)
	selectProject(t, g, key)
	g.gitPane.refresh()
	waitGitPanel(t, g, key, func(p *gitPanel) bool {
		return p.ws != nil && p.ws.Untracked == 1
	})

	// 选中 notes.txt 那一行，再点"暂存"。轮询刷新会重建行，但面板保留选中
	// （按路径 + 暂存状态恢复），所以选完立刻断言也是对的。
	selectGitRow(t, g, "notes.txt")
	if d, ok := any(g.gitPane.stageBtn).(fyne.Disableable); ok && d.Disabled() {
		t.Fatalf("选中未暂存文件后暂存按钮不该禁用")
	}
	test.Tap(g.gitPane.stageBtn)

	waitGitPanel(t, g, key, func(p *gitPanel) bool {
		for _, ch := range p.ws.Changes {
			if ch.Path == "notes.txt" && ch.Staged {
				return true
			}
		}
		return false
	})
}

// TestGitPanelCommitThroughDialog 走一遍提交：填信息 → 提交 → 工作区干净。
func TestGitPanelCommitThroughDialog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	c, key, dir := gitFixture(t, home)

	writeFile(t, dir, "notes.txt", "hello\n")

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("git-test")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))

	g.refreshProjects()
	g.waitIdle(t, 30*time.Second)
	selectProject(t, g, key)
	g.gitPane.refresh()
	waitGitPanel(t, g, key, func(p *gitPanel) bool {
		return p.ws != nil && p.ws.Untracked == 1
	})

	// 直接调界面的提交执行路径（对话框本身的确认按钮在测试 driver 下不好驱动，
	// 这里验的是"暂存 + 提交 + 刷新"这条链路）。
	g.gitPane.execCommit(key, "feat: add notes", []string{"notes.txt"}, false)

	waitGitPanel(t, g, key, func(p *gitPanel) bool {
		return p.ws != nil && len(p.ws.Changes) == 0
	})

	commits, err := c.GitLog(key, 10)
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	if len(commits) != 2 {
		t.Fatalf("提交条数 = %d, 期望 2", len(commits))
	}
	if commits[0].Subject != "feat: add notes" {
		t.Errorf("最新提交 = %q", commits[0].Subject)
	}
}

// selectProject 在项目列表里选中指定 id 的项目，触发 OnSelected。
func selectProject(t *testing.T, g *gui, key string) {
	t.Helper()
	g.mu.Lock()
	idx := -1
	for i := range g.proj {
		if g.proj[i].ID == key {
			idx = i
			break
		}
	}
	g.mu.Unlock()
	if idx < 0 {
		t.Fatalf("项目列表里没有 %s", key)
	}
	g.list.Select(idx)
}

// selectGitRow 在 Git 面板里选中指定路径的那一行。
func selectGitRow(t *testing.T, g *gui, path string) {
	t.Helper()
	for i, r := range g.gitPane.rows {
		if !r.header && r.change.Path == path {
			g.gitPane.list.Select(i)
			return
		}
	}
	t.Fatalf("Git 面板里没有 %s，rows=%+v", path, g.gitPane.rows)
}
