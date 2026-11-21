package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// identity 让本文件里通过 run() 执行的 commit 有确定的作者（run 继承进程环境）。
func identity(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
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

func findChange(ws *Workspace, path string, staged bool) (Change, bool) {
	for _, c := range ws.Changes {
		if c.Path == path && c.Staged == staged {
			return c, true
		}
	}
	return Change{}, false
}

func TestChangesSplitsStagedAndUnstaged(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "hello.txt", "staged-version\n")
	if err := Stage(dir, []string{"hello.txt"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "hello.txt", "worktree-version\n")
	writeFile(t, dir, "new.txt", "new\n")

	ws, err := Changes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Branch != "main" {
		t.Errorf("branch = %q, want main", ws.Branch)
	}
	if _, ok := findChange(ws, "hello.txt", true); !ok {
		t.Errorf("hello.txt 应有一条暂存改动, changes=%+v", ws.Changes)
	}
	if _, ok := findChange(ws, "hello.txt", false); !ok {
		t.Errorf("hello.txt 应有一条工作区改动, changes=%+v", ws.Changes)
	}
	if c, ok := findChange(ws, "new.txt", false); !ok || c.Status != "untracked" {
		t.Errorf("new.txt 应是未跟踪, got %+v", c)
	}
	if ws.Staged != 1 || ws.Unstaged < 1 || ws.Untracked != 1 {
		t.Errorf("counts = staged:%d unstaged:%d untracked:%d", ws.Staged, ws.Unstaged, ws.Untracked)
	}
}

func TestStageUnstageDiscard(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "hello.txt", "changed\n")

	if err := Stage(dir, []string{"hello.txt"}); err != nil {
		t.Fatal(err)
	}
	ws, _ := Changes(dir)
	if c, ok := findChange(ws, "hello.txt", true); !ok || c.Status != "modified" {
		t.Fatalf("stage 后应在暂存区, changes=%+v", ws.Changes)
	}
	if err := Unstage(dir, []string{"hello.txt"}); err != nil {
		t.Fatal(err)
	}
	ws, _ = Changes(dir)
	if _, ok := findChange(ws, "hello.txt", true); ok {
		t.Fatalf("unstage 后不应还在暂存区, changes=%+v", ws.Changes)
	}
	if err := Discard(dir, []string{"hello.txt"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if got := strings.TrimSpace(string(raw)); got != "hi" {
		t.Errorf("discard 后内容 = %q, want hi", got)
	}

	// 未跟踪文件用 clean 删除
	writeFile(t, dir, "scratch.txt", "x")
	if err := Discard(dir, []string{"scratch.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "scratch.txt")); !os.IsNotExist(err) {
		t.Errorf("discard 后未跟踪文件应被删除, err=%v", err)
	}
}

func TestStageRejectsOutsidePath(t *testing.T) {
	dir := initRepo(t)
	if err := Stage(dir, []string{"../escape.txt"}); err == nil {
		t.Fatal("越界路径必须被拒绝")
	}
}

func TestCommitAndLog(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	writeFile(t, dir, "hello.txt", "commit-me\n")
	if err := Stage(dir, []string{"hello.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := Commit(dir, "feat: hello world", false); err != nil {
		t.Fatal(err)
	}
	ws, _ := Changes(dir)
	if len(ws.Changes) != 0 {
		t.Errorf("提交后工作区应干净, changes=%+v", ws.Changes)
	}
	commits, err := Log(dir, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 {
		t.Fatalf("log count = %d, want 2", len(commits))
	}
	if commits[0].Subject != "feat: hello world" || len(commits[0].Hash) != 40 {
		t.Errorf("latest commit = %+v", commits[0])
	}
	if commits[0].Date == "" || commits[0].Author != "test" {
		t.Errorf("commit meta = %+v", commits[0])
	}
	if err := Commit(dir, "", false); err == nil {
		t.Error("空提交信息必须被拒绝")
	}
}

func TestDiff(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "hello.txt", "changed-content\n")
	diff, err := Diff(dir, "hello.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "changed-content") || !strings.HasPrefix(diff, "diff --git") {
		t.Errorf("diff 不像 unified diff: %q", diff)
	}
}

func TestStashLifecycle(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	writeFile(t, dir, "hello.txt", "wip\n")
	if err := Stash(dir, "my wip"); err != nil {
		t.Fatal(err)
	}
	ws, _ := Changes(dir)
	if len(ws.Changes) != 0 {
		t.Errorf("stash 后工作区应干净, changes=%+v", ws.Changes)
	}
	stashes, err := Stashes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(stashes) != 1 || !strings.Contains(stashes[0].Message, "my wip") {
		t.Fatalf("stashes = %+v", stashes)
	}
	if err := StashPop(dir, stashes[0].Ref); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "hello.txt"))
	// git 在 Windows 上可能按 core.autocrlf 把行尾换成 CRLF，比较时只看内容。
	if got := strings.TrimSpace(string(raw)); got != "wip" {
		t.Errorf("pop 后内容 = %q, want wip", got)
	}
}

func TestCreateAndDeleteBranch(t *testing.T) {
	dir := initRepo(t)
	if err := CreateBranch(dir, "feature/x", ""); err != nil {
		t.Fatal(err)
	}
	branch, _ := ReadHead(dir)
	if branch != "feature/x" {
		t.Fatalf("branch = %q, want feature/x", branch)
	}
	if err := Checkout(dir, "main"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteBranch(dir, "feature/x", false); err != nil {
		t.Fatal(err)
	}
	for _, b := range LocalBranches(dir) {
		if b == "feature/x" {
			t.Fatal("分支应从本地列表里删除")
		}
	}
}
