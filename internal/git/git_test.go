package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// initRepo 创建一个临时 git 仓库，返回其路径。
func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=t@t",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s failed: %s\n%s", args, err, out)
		}
	}
	git("init")
	git("checkout", "-b", "main")
	// 写一个文件并提交，这样 status 不会报告 dirty
	os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hi"), 0o644)
	git("add", "hello.txt")
	git("commit", "-m", "init")
	return dir
}

func TestRepoRoot(t *testing.T) {
	dir := initRepo(t)
	root, ok := RepoRoot(dir)
	if !ok {
		t.Fatal("RepoRoot should find the repo")
	}
	if root != dir {
		t.Fatalf("RepoRoot returned %s, want %s", root, dir)
	}
	// 子目录也应能被找到
	sub := filepath.Join(dir, "sub")
	os.Mkdir(sub, 0o755)
	root2, ok := RepoRoot(sub)
	if !ok || root2 != dir {
		t.Fatalf("RepoRoot from subdir: got %s,%v want %s,true", root2, ok, dir)
	}
}

func TestReadHead(t *testing.T) {
	dir := initRepo(t)
	branch, detached := ReadHead(dir)
	if branch != "main" || detached {
		t.Fatalf("ReadHead: got %s,%v want main,false", branch, detached)
	}
	// 创建一个新分支并切换
	gitCmd := exec.Command("git", "checkout", "-b", "dev")
	gitCmd.Dir = dir
	if out, err := gitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout -b dev failed: %s\n%s", err, out)
	}
	branch, detached = ReadHead(dir)
	if branch != "dev" || detached {
		t.Fatalf("ReadHead after checkout: got %s,%v want dev,false", branch, detached)
	}
}

func TestLocalBranches(t *testing.T) {
	dir := initRepo(t)
	// 创建几个分支
	for _, name := range []string{"dev", "feature/a", "hotfix"} {
		gitCmd := exec.Command("git", "checkout", "-b", name)
		gitCmd.Dir = dir
		if out, err := gitCmd.CombinedOutput(); err != nil {
			t.Fatalf("git checkout -b %s failed: %s\n%s", name, err, out)
		}
	}
	// 回到 main
	gitCmd := exec.Command("git", "checkout", "main")
	gitCmd.Dir = dir
	if out, err := gitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout main failed: %s\n%s", err, out)
	}

	branches := LocalBranches(dir)
	// 应包含 main、dev、feature/a、hotfix
	found := map[string]bool{}
	for _, b := range branches {
		found[b] = true
	}
	for _, want := range []string{"main", "dev", "feature/a", "hotfix"} {
		if !found[want] {
			t.Errorf("LocalBranches missing %q, got %v", want, branches)
		}
	}
	// dev 应排前面
	if len(branches) > 1 && branches[0] != "dev" {
		t.Errorf("dev should be first, got %v", branches)
	}
}

func TestWorkingTreeStatus(t *testing.T) {
	dir := initRepo(t)
	dirty, count, err := WorkingTreeStatus(dir)
	if err != nil {
		t.Fatalf("WorkingTreeStatus: %v", err)
	}
	if dirty || count > 0 {
		t.Fatalf("clean repo should be not dirty: dirty=%v count=%d", dirty, count)
	}
	// 改一个文件
	os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("modified"), 0o644)
	dirty, count, err = WorkingTreeStatus(dir)
	if err != nil {
		t.Fatalf("WorkingTreeStatus after modify: %v", err)
	}
	if !dirty || count != 1 {
		t.Fatalf("modified repo should be dirty: dirty=%v count=%d", dirty, count)
	}
}

func TestCheckout(t *testing.T) {
	dir := initRepo(t)
	// 创建分支
	gitCmd := exec.Command("git", "checkout", "-b", "newbranch")
	gitCmd.Dir = dir
	if out, err := gitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout -b newbranch failed: %s\n%s", err, out)
	}
	// 回到 main
	gitCmd = exec.Command("git", "checkout", "main")
	gitCmd.Dir = dir
	if out, err := gitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout main failed: %s\n%s", err, out)
	}
	// 切换到 newbranch
	if err := Checkout(dir, "newbranch"); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	branch, _ := ReadHead(dir)
	if branch != "newbranch" {
		t.Fatalf("after Checkout branch=%s, want newbranch", branch)
	}
	// 切换到不存在的分支应该报错
	err := Checkout(dir, "no-such-branch")
	if err == nil {
		t.Fatal("Checkout nonexistent branch should fail")
	}
}

func TestStatus(t *testing.T) {
	dir := initRepo(t)
	s, err := GetStatus(dir)
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if !s.IsRepo {
		t.Fatal("GetStatus: should be a repo")
	}
	if s.Branch != "main" {
		t.Fatalf("GetStatus: branch=%s want main", s.Branch)
	}
}

func TestStatusNotRepo(t *testing.T) {
	dir := t.TempDir()
	s, err := GetStatus(dir)
	if err != nil {
		t.Fatalf("GetStatus non-repo: %v", err)
	}
	if s.IsRepo {
		t.Fatal("GetStatus: temp dir should not be a repo")
	}
}
