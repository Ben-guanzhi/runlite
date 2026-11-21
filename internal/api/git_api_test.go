package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"runlite/internal/config"
	"runlite/internal/git"
	"runlite/internal/service"
)

// gitTestRepo 建一个临时 git 仓库并注册成项目，返回 (服务, 项目ID)。
// 这里刻意用真 git 进程而不是替身：这一层要保证的是"HTTP 契约 + service +
// internal/git"三者串起来仍然成立。
func gitTestRepo(t *testing.T) (*Server, string, string) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")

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
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.txt")
	runGit("commit", "-m", "init")

	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: dir, Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	return New(svc, "test-token"), p.ID, dir
}

func doReq(t *testing.T, s *Server, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	r.Header.Set("X-Runlite-Token", "test-token")
	rr := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(rr, r)
	var out map[string]any
	if rr.Body.Len() > 0 {
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
	}
	return rr, out
}

// TestGitWorkspaceReportsStagedAndUnstaged 钉住 /git/workspace 的形状：
// 同一个文件既能出现在已暂存也能出现在未暂存，客户端据此画两组列表。
func TestGitWorkspaceReportsStagedAndUnstaged(t *testing.T) {
	s, id, dir := gitTestRepo(t)
	base := "/api/projects/" + id + "/git"

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rr, _ := doReq(t, s, "POST", base+"/stage", `{"paths":["a.txt"]}`); rr.Code != http.StatusOK {
		t.Fatalf("stage: %d %s", rr.Code, rr.Body.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rr, out := doReq(t, s, "GET", base+"/workspace", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("workspace: %d %s", rr.Code, rr.Body.String())
	}
	if out["branch"] != "main" {
		t.Errorf("branch = %v, 期望 main", out["branch"])
	}
	changes, _ := out["changes"].([]any)
	var staged, unstaged, untracked int
	for _, c := range changes {
		m, _ := c.(map[string]any)
		switch {
		case m["status"] == "untracked":
			untracked++
		case m["staged"] == true:
			staged++
		default:
			unstaged++
		}
	}
	if staged != 1 || unstaged != 1 || untracked != 1 {
		t.Errorf("分组计数 = staged:%d unstaged:%d untracked:%d, 期望 1/1/1（changes=%v）",
			staged, unstaged, untracked, changes)
	}
}

// TestGitCommitAndLog 走一遍完整的 HTTP 提交链路。
func TestGitCommitAndLog(t *testing.T) {
	s, id, dir := gitTestRepo(t)
	base := "/api/projects/" + id + "/git"

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rr, _ := doReq(t, s, "POST", base+"/stage", `{"paths":["a.txt"]}`); rr.Code != http.StatusOK {
		t.Fatalf("stage: %d %s", rr.Code, rr.Body.String())
	}
	if rr, _ := doReq(t, s, "POST", base+"/commit", `{"message":"feat: two"}`); rr.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", rr.Code, rr.Body.String())
	}

	rr, out := doReq(t, s, "GET", base+"/log?n=10", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("log: %d %s", rr.Code, rr.Body.String())
	}
	commits, _ := out["commits"].([]any)
	if len(commits) != 2 {
		t.Fatalf("log 条数 = %d, 期望 2", len(commits))
	}
	first, _ := commits[0].(map[string]any)
	if first["subject"] != "feat: two" {
		t.Errorf("最新提交 = %v", first)
	}
}

// TestGitCommitWithoutMessageIs400：空提交信息必须在 API 层就被拒绝，
// 不能落到 git 的编辑器上。
func TestGitCommitWithoutMessageIs400(t *testing.T) {
	s, id, _ := gitTestRepo(t)
	rr, _ := doReq(t, s, "POST", "/api/projects/"+id+"/git/commit", `{"message":"  "}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("空提交信息应 400，实得 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "提交信息不能为空") {
		t.Errorf("错误信息应说清原因: %s", rr.Body.String())
	}
}

// TestGitDiffEndpoint 返回 unified diff 文本。
func TestGitDiffEndpoint(t *testing.T) {
	s, id, dir := gitTestRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rr, out := doReq(t, s, "GET", "/api/projects/"+id+"/git/diff?path=a.txt", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("diff: %d %s", rr.Code, rr.Body.String())
	}
	diff, _ := out["diff"].(string)
	if !strings.Contains(diff, "diff --git") || !strings.Contains(diff, "changed") {
		t.Errorf("diff = %q", diff)
	}
}

// TestGitDiscardOutsidePathIs400：越界路径必须在 API 层就被拒，不能去动项目外的文件。
func TestGitDiscardOutsidePathIs400(t *testing.T) {
	s, id, _ := gitTestRepo(t)
	rr, _ := doReq(t, s, "POST", "/api/projects/"+id+"/git/discard", `{"paths":["../escape.txt"]}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("越界路径应 400，实得 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "越出项目目录") {
		t.Errorf("错误信息应说清原因: %s", rr.Body.String())
	}
}

// TestGitBranchLifecycle 新建 / 切换 / 删除分支。
func TestGitBranchLifecycle(t *testing.T) {
	s, id, _ := gitTestRepo(t)
	base := "/api/projects/" + id + "/git"

	if rr, _ := doReq(t, s, "POST", base+"/branch", `{"name":"feature/x"}`); rr.Code != http.StatusOK {
		t.Fatalf("create branch: %d %s", rr.Code, rr.Body.String())
	}
	rr, out := doReq(t, s, "GET", base+"/workspace", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("workspace: %d %s", rr.Code, rr.Body.String())
	}
	if out["branch"] != "feature/x" {
		t.Errorf("当前分支 = %v, 期望 feature/x", out["branch"])
	}
	if rr, _ := doReq(t, s, "POST", base+"/checkout", `{"branch":"main"}`); rr.Code != http.StatusOK {
		t.Fatalf("checkout: %d %s", rr.Code, rr.Body.String())
	}
	if rr, _ := doReq(t, s, "DELETE", base+"/branch?name=feature%2Fx", ""); rr.Code != http.StatusOK {
		t.Fatalf("delete branch: %d %s", rr.Code, rr.Body.String())
	}
	if rr, _ := doReq(t, s, "GET", base+"/branches", ""); rr.Code != http.StatusOK {
		t.Fatalf("branches: %d %s", rr.Code, rr.Body.String())
	}
}

// TestGitEndpointsOnNonRepoIs400：非仓库目录给出明确错误，而不是空状态。
func TestGitEndpointsOnNonRepoIs400(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	s := New(svc, "test-token")
	rr, _ := doReq(t, s, "GET", "/api/projects/"+p.ID+"/git/workspace", "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("非仓库应 400，实得 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "不是 git 仓库") {
		t.Errorf("错误信息应说清原因: %s", rr.Body.String())
	}
}

// 编译期确认 git 包的类型确实被这一层的 JSON 形状覆盖（workspace 的字段名
// 一旦改动，客户端与测试都会一起发现）。这里只做静态引用。
var _ = git.Workspace{}

// TestGitIdeaEndpoints 串一遍新增的 IDEA 风格端点：路由、请求体、客户端方法
// 三者必须对得上（REST 层最容易出的错是同一个动作两个地方写法不同）。
func TestGitIdeaEndpoints(t *testing.T) {
	s, id, _ := gitTestRepo(t)
	base := "/api/projects/" + id + "/git"

	// 标签：新建、列表、删除
	if rr, _ := doReq(t, s, "POST", base+"/tag", `{"name":"v1","message":"first"}`); rr.Code != http.StatusOK {
		t.Fatalf("新建标签 = %d, body=%s", rr.Code, rr.Body.String())
	}
	rr, out := doReq(t, s, "GET", base+"/tags", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("列标签 = %d", rr.Code)
	}
	tags, _ := out["tags"].([]any)
	if len(tags) != 1 {
		t.Fatalf("tags = %v, want 1 条", out["tags"])
	}
	if rr, _ := doReq(t, s, "DELETE", base+"/tag?name=v1", ""); rr.Code != http.StatusOK {
		t.Fatalf("删除标签 = %d", rr.Code)
	}

	// 远端：添加、列表、删除
	if rr, _ := doReq(t, s, "POST", base+"/remotes", `{"name":"origin","url":"https://example.com/x.git"}`); rr.Code != http.StatusOK {
		t.Fatalf("添加远端 = %d, body=%s", rr.Code, rr.Body.String())
	}
	rr, out = doReq(t, s, "GET", base+"/remotes", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("列远端 = %d", rr.Code)
	}
	remotes, _ := out["remotes"].([]any)
	if len(remotes) != 1 {
		t.Fatalf("remotes = %v, want 1 条", out["remotes"])
	}
	if rr, _ := doReq(t, s, "DELETE", base+"/remotes?name=origin", ""); rr.Code != http.StatusOK {
		t.Fatalf("删除远端 = %d", rr.Code)
	}

	// blame：一行一个 BlameLine
	rr, out = doReq(t, s, "GET", base+"/blame?path=a.txt", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("blame = %d, body=%s", rr.Code, rr.Body.String())
	}
	lines, _ := out["lines"].([]any)
	if len(lines) != 1 {
		t.Fatalf("blame lines = %v", out["lines"])
	}

	// 提交详情 / diff / 文件历史 / 版本比较：都基于 HEAD
	rr, out = doReq(t, s, "GET", base+"/log?n=1", "")
	commits, _ := out["commits"].([]any)
	if len(commits) != 1 {
		t.Fatalf("log = %v", out["commits"])
	}
	hash, _ := commits[0].(map[string]any)["hash"].(string)
	if hash == "" {
		t.Fatalf("log 里没有 hash: %v", commits[0])
	}
	for _, path := range []string{
		base + "/commit?hash=" + hash,
		base + "/commit/diff?hash=" + hash,
		base + "/file-log?path=a.txt",
		base + "/compare?from=" + hash,
		base + "/remote-branches",
	} {
		if rr, _ := doReq(t, s, "GET", path, ""); rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, body=%s", path, rr.Code, rr.Body.String())
		}
	}

	// 没有进行中的操作时 abort 应该明确失败，而不是静默成功。
	if rr, _ := doReq(t, s, "POST", base+"/abort", `{}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("空 abort = %d, want 400", rr.Code)
	}

}
