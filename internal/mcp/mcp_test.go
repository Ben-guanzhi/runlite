package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runlite/internal/api"
	"runlite/internal/effects"
	"runlite/internal/env"
	"runlite/internal/git"
	"runlite/internal/ide"
	"runlite/internal/logs"
	"runlite/internal/proc"
	"runlite/internal/project"
	"runlite/internal/service"
)

// fake 只记录"转给 daemon 的是什么"，不真起进程：MCP 面要保证的是协议与参数搬运正确，
// 真启停已经在 /api 那层验过。
type fake struct {
	projects      []api.ProjectView
	startKey      string
	startCfg      string
	startWait     bool
	stopKey       string
	stopForce     bool
	logsN         int
	logsGrep      string
	addDir        string
	removeKey     string
	startErr      error
	statusKey     string
	buildKey      string
	buildTo       string
	buildWait     bool
	effKey        string
	effLimit      int
	effPath       string
	allLimit      int
	allPath       string
	revertForce   bool
	revertKeys    []int64 // 批量按调用次序记录
	revertKey     string
	revertSeq     int64
	redoKey       string
	revertErr     error
	revertErrOn   map[int64]error // 按编号指定错误，造"部分成功再撞冲突"
	exportKey     string
	archiveData   []byte
	importKey     string
	importData    []byte
	importReplace bool
	importErr     error
	// Git 替身记录：验证 MCP 工具把参数原样转给了 Backend。
	gitKey      string
	gitPaths    []string
	gitMessage  string
	gitAmend    bool
	gitStrategy string
	gitStaged   bool
	gitAction   string
	gitRef      string
	gitBranch   string
	ideKey      string
	ideReq      ide.CompletionRequest
	javaReq     ide.PositionRequest
	testKey     string
	testFilter  string
}

func (f *fake) Build(key, target string, wait bool) (*proc.Run, error) {
	f.buildKey, f.buildTo, f.buildWait = key, target, wait
	return &proc.Run{RunInfo: proc.RunInfo{Name: "demo", ConfigID: "jib", State: proc.StateStarting}}, nil
}

func (f *fake) Projects() ([]api.ProjectView, error) { return f.projects, nil }

func (f *fake) Project(key string) (api.ProjectView, error) {
	f.statusKey = key
	return api.ProjectView{ID: "abc", Name: "demo", Configs: []project.LaunchConfig{{ID: "spring-boot-run"}}}, nil
}

func (f *fake) Start(key string, req service.StartRequest, wait bool) (*proc.Run, error) {
	f.startKey, f.startCfg, f.startWait = key, req.Config, wait
	if f.startErr != nil {
		return nil, f.startErr
	}
	return &proc.Run{RunInfo: proc.RunInfo{Name: "demo", State: proc.StateRunning, PID: 4321, Port: 8081, LogPath: `D:\tmp\x.log`}}, nil
}

func (f *fake) Stop(key string, force bool) (*proc.Run, error) {
	f.stopKey, f.stopForce = key, force
	return &proc.Run{RunInfo: proc.RunInfo{Name: "demo", State: proc.StateStopped, Reason: "本来就没有在运行", NoOp: true}}, nil
}

func (f *fake) Logs(key string, n, since int, grep string) (*api.LogsResponse, error) {
	f.logsN, f.logsGrep = n, grep
	return &api.LogsResponse{Run: &proc.Run{RunInfo: proc.RunInfo{Name: "demo", State: proc.StateFailed}},
		Lines: []logs.Line{{Text: "BUILD FAILURE"}}}, nil
}

func (f *fake) Add(req service.AddRequest) (api.ProjectView, error) {
	f.addDir = req.Dir
	return api.ProjectView{ID: "new1", Name: "fresh", Dir: req.Dir}, nil
}

func (f *fake) Remove(key string) error { f.removeKey = key; return nil }

func (f *fake) Doctor() (*env.Report, error) { return &env.Report{}, nil }

func (f *fake) Effects(key string, limit int) (*api.EffectsResponse, error) {
	return f.EffectsPath(key, limit, "")
}

func (f *fake) EffectsPath(key string, limit int, path string) (*api.EffectsResponse, error) {
	f.effKey, f.effLimit = key, limit
	f.effPath = path
	if len(f.revertKeys) == 0 && f.revertSeq == 0 {
		// 默认给两条，让 list_effects 的形状测试不用每个都自定义。
		return &api.EffectsResponse{Effects: []effects.Effect{
			{Seq: 2, Kind: effects.KindWrite, Path: "a.txt"},
			{Seq: 1, Kind: effects.KindDelete, Path: "old/b.txt"},
		}, Redo: []effects.Effect{{Seq: 3, Kind: effects.KindWrite, Path: "c.txt"}}}, nil
	}
	return &api.EffectsResponse{}, nil
}

func (f *fake) AllEffects(limit int, path string) (*api.AllEffectsResponse, error) {
	f.allLimit, f.allPath = limit, path
	return &api.AllEffectsResponse{Effects: []api.AllEffect{
		{Effect: effects.Effect{Seq: 2, Kind: effects.KindWrite, Path: "a.txt"}, ProjectName: "demo"},
	}}, nil
}

func (f *fake) RevertForce(key string, seq int64, force bool) (*api.RevertResponse, error) {
	f.revertKey = key
	f.revertSeq = seq
	f.revertForce = force
	f.revertKeys = append(f.revertKeys, seq)
	// 按编号指定错误：用来造"前一条成功、后一条撞冲突"的部分成功场景。
	if err, ok := f.revertErrOn[seq]; ok {
		return nil, err
	}
	if f.revertErr != nil {
		return nil, f.revertErr
	}
	return &api.RevertResponse{
		Reverted:  effects.Effect{Seq: seq, Kind: effects.KindWrite, Path: fmt.Sprintf("f%d.txt", seq)},
		Remaining: 10 - int(seq),
		Redo:      []effects.Effect{{Seq: seq}},
	}, nil
}

func (f *fake) ExportEffectsArchive(key string) ([]byte, error) {
	f.exportKey = key
	if f.archiveData == nil {
		// 最小可解析的 zip 字节（PK 魔数 + 空载荷）：MCP 工具只把它写到文件。
		f.archiveData = []byte("PK\x05\x06" + strings.Repeat("\x00", 18))
	}
	return f.archiveData, nil
}

func (f *fake) ImportEffectsArchive(key string, data []byte, replace bool) (*effects.ImportReport, error) {
	f.importKey = key
	f.importData = data
	f.importReplace = replace
	if f.importErr != nil {
		return nil, f.importErr
	}
	return &effects.ImportReport{EffectCount: 2, RedoCount: 0, FileCount: 1, SourceName: "demo"}, nil
}

func (f *fake) Redo(key string) (*api.RedoResponse, error) {
	f.redoKey = key
	return &api.RedoResponse{Redoed: effects.Effect{Seq: 2, Kind: effects.KindWrite, Path: "a.txt"}, Remaining: 1}, nil
}

// ---- Git 替身：MCP 层只验证参数解析与转发，真实 git 行为在 internal/git 里测 ----

func (f *fake) GitWorkspace(key string) (*git.Workspace, error) {
	f.gitKey = key
	return &git.Workspace{
		Branch: "main", Upstream: "origin/main", Ahead: 1,
		Changes: []git.Change{
			{Path: "a.txt", Status: "modified", Staged: true},
			{Path: "b.txt", Status: "untracked"},
		},
		Staged: 1, Unstaged: 1, Untracked: 1,
	}, nil
}

func (f *fake) GitStage(key string, paths []string) error {
	f.gitKey, f.gitPaths = key, paths
	return nil
}

func (f *fake) GitUnstage(key string, paths []string) error {
	f.gitKey, f.gitPaths = key, paths
	return nil
}

func (f *fake) GitDiscard(key string, paths []string) error {
	f.gitKey, f.gitPaths = key, paths
	return nil
}

func (f *fake) GitCommit(key, message string, amend bool) error {
	f.gitKey, f.gitMessage, f.gitAmend = key, message, amend
	return nil
}

func (f *fake) GitPush(key string) error { f.gitKey = key; return nil }

func (f *fake) GitPull(key, strategy string) error {
	f.gitKey, f.gitStrategy = key, strategy
	return nil
}

func (f *fake) GitDiff(key, path string, staged bool) (string, error) {
	f.gitKey, f.gitPaths, f.gitStaged = key, []string{path}, staged
	return "diff --git a/a.txt b/a.txt\n+hello\n", nil
}

func (f *fake) GitLog(key string, n int) ([]git.CommitEntry, error) {
	f.gitKey = key
	return []git.CommitEntry{
		{Hash: "0123456789abcdef0123456789abcdef01234567", Author: "me", Date: "2026-01-01", Subject: "init"},
	}, nil
}

func (f *fake) GitStashes(key string) ([]git.StashEntry, error) {
	f.gitKey = key
	return []git.StashEntry{{Ref: "stash@{0}", Message: "WIP on main: abc init", Branch: "main"}}, nil
}

func (f *fake) GitStash(key, action, ref, message string) error {
	f.gitKey, f.gitAction, f.gitRef, f.gitMessage = key, action, ref, message
	return nil
}

func (f *fake) GitCreateBranch(key, name, startPoint string) error {
	f.gitKey, f.gitBranch = key, name
	return nil
}

func (f *fake) GitCheckout(key, branch string) error {
	f.gitKey, f.gitBranch = key, branch
	return nil
}

func (f *fake) GitBranches(key string) ([]string, error) {
	f.gitKey = key
	return []string{"main", "dev"}, nil
}

func (f *fake) GitPushWith(key string, force, tags bool) error {
	f.gitKey = key
	return nil
}

func (f *fake) GitRebase(key, onto string) error {
	f.gitKey, f.gitBranch = key, onto
	return nil
}

func (f *fake) GitAbort(key, operation string) error {
	f.gitKey, f.gitAction = key, operation
	return nil
}

func (f *fake) GitCherryPick(key string, commits []string) error {
	f.gitKey, f.gitPaths = key, commits
	return nil
}

func (f *fake) GitRevert(key, commit string) error {
	f.gitKey, f.gitRef = key, commit
	return nil
}

func (f *fake) GitReset(key, revision, mode string) error {
	f.gitKey, f.gitRef, f.gitStrategy = key, revision, mode
	return nil
}

func (f *fake) GitRenameBranch(key, oldName, newName string) error {
	f.gitKey, f.gitBranch = key, newName
	return nil
}

func (f *fake) GitTags(key string) ([]git.TagEntry, error) {
	f.gitKey = key
	return []git.TagEntry{{Name: "v1.0.0", Hash: "abc1234", Date: "2026-01-01"}}, nil
}

func (f *fake) GitCreateTag(key, name, message, revision string) error {
	f.gitKey, f.gitBranch = key, name
	return nil
}

func (f *fake) GitDeleteTag(key, name string) error {
	f.gitKey, f.gitBranch = key, name
	return nil
}

func (f *fake) GitPushTag(key, name, remote string) error {
	f.gitKey, f.gitBranch = key, name
	return nil
}

func (f *fake) GitRemotes(key string) ([]git.RemoteEntry, error) {
	f.gitKey = key
	return []git.RemoteEntry{{Name: "origin", URL: "git@example.com:demo.git"}}, nil
}

func (f *fake) GitAddRemote(key, name, url string) error {
	f.gitKey, f.gitBranch = key, name
	return nil
}

func (f *fake) GitRemoveRemote(key, name string) error {
	f.gitKey, f.gitBranch = key, name
	return nil
}

func (f *fake) GitBlame(key, path string) (*git.BlameResult, error) {
	f.gitKey, f.gitPaths = key, []string{path}
	return &git.BlameResult{Path: path, Lines: []git.BlameLine{
		{Line: 1, Hash: "0123456789abcdef", Author: "me", Date: "2026-01-01", Text: "hello"},
	}}, nil
}

func (f *fake) GitCommitDetail(key, hash string) (*git.CommitDetail, error) {
	f.gitKey = key
	return &git.CommitDetail{
		Hash: hash, Author: "me", Date: "2026-01-01", Subject: "init",
		Files: []git.CommitFile{{Path: "a.txt", Status: "modified"}},
	}, nil
}

func (f *fake) GitCommitDiff(key, hash, path string) (string, error) {
	f.gitKey = key
	return "diff --git a/a.txt b/a.txt\n+hello\n", nil
}

func (f *fake) GitFileLog(key, path string, n int) ([]git.CommitEntry, error) {
	f.gitKey, f.gitPaths = key, []string{path}
	return []git.CommitEntry{{Hash: "0123456789abcdef0123456789abcdef01234567", Author: "me", Date: "2026-01-01", Subject: "init"}}, nil
}

func (f *fake) GitCompare(key, from, to, path string) (string, error) {
	f.gitKey = key
	return "diff --git a/a.txt b/a.txt\n+hello\n", nil
}

func (f *fake) GitResolve(key string, paths []string, side string) error {
	f.gitKey, f.gitPaths, f.gitAction = key, paths, side
	return nil
}

func call(t *testing.T, f *fake, method string, params map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	resp, reply := handle(raw, f)
	if !reply {
		t.Fatalf("%s 没有回包", method)
	}
	out, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func toolText(t *testing.T, resp map[string]any) string {
	t.Helper()
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 result: %v", resp)
	}
	arr, ok := res["content"].([]any)
	if !ok || len(arr) == 0 {
		t.Fatalf("响应里没有 content: %v", resp)
	}
	first, ok := arr[0].(map[string]any)
	if !ok {
		t.Fatalf("content[0] 不是对象: %v", arr[0])
	}
	s, _ := first["text"].(string)
	return s
}

func TestInitializeAndToolList(t *testing.T) {
	f := &fake{}
	init := call(t, f, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
	res, ok := init["result"].(map[string]any)
	if !ok {
		t.Fatalf("initialize 无 result: %v", init)
	}
	if res["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v, 期望原样回客户端要求的版本", res["protocolVersion"])
	}
	if info, ok := res["serverInfo"].(map[string]any); !ok || info["name"] != "runlite" {
		t.Errorf("serverInfo = %v, 期望 name=runlite", res["serverInfo"])
	}
	if _, ok := res["capabilities"].(map[string]any)["tools"]; !ok {
		t.Errorf("capabilities = %v, 期望声明 tools 能力", res["capabilities"])
	}

	list := call(t, f, "tools/list", nil)
	toolsOut, ok := list["result"].(map[string]any)["tools"].([]any)
	if !ok || len(toolsOut) != len(tools) {
		t.Fatalf("tools 条数 = %d, 期望 %d", len(toolsOut), len(tools))
	}
	want := []string{"add_project", "build_project", "doctor", "export_effects_archive",
		"git_abort", "git_blame", "git_branch", "git_checkout", "git_cherry_pick",
		"git_commit", "git_commit_details", "git_compare", "git_diff", "git_file_log",
		"git_graph", "git_log", "git_pull", "git_push", "git_rebase", "git_remotes", "git_rename_branch",
		"git_reset", "git_resolve", "git_revert", "git_stage", "git_stash", "git_tag",
		"git_unstage", "git_workspace",
		"import_effects_archive", "java_definition", "java_hover", "list_all_effects", "list_effects", "list_projects",
		"project_status", "read_logs", "redo_effect", "remove_project", "revert_effect",
		"spring_check", "spring_complete", "spring_model",
		"start_project", "stop_project", "test_project"}
	for i, name := range want {
		tv := toolsOut[i].(map[string]any)
		if tv["name"] != name {
			t.Errorf("第 %d 个工具 = %v, 期望 %s（列表按名字排序，Agent 靠它稳定寻址）", i, tv["name"], name)
		}
		schema, ok := tv["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Errorf("%s 的 inputSchema = %v, 期望 type=object", name, tv["inputSchema"])
		}
		if req, ok := schema["required"].([]any); !ok || (name == "start_project" && len(req) == 0) {
			t.Errorf("%s 的 required = %v, 期望列出必填项", name, schema["required"])
		}
	}
}

// TestGitToolsForwardArguments 验证 Git 工具把参数原样转给 Backend：
// MCP 这一层只负责协议与搬运，真正的 git 行为在 internal/git 里测。
func TestGitToolsForwardArguments(t *testing.T) {
	t.Run("workspace", func(t *testing.T) {
		f := &fake{}
		resp := call(t, f, "tools/call", map[string]any{"name": "git_workspace",
			"arguments": map[string]any{"project": "demo"}})
		if f.gitKey != "demo" {
			t.Errorf("转给 Backend 的 key = %q, 期望 demo", f.gitKey)
		}
		text := resultText(t, resp)
		if !strings.Contains(text, "modified") || !strings.Contains(text, "origin/main") {
			t.Errorf("结果应包含分支与改动信息: %s", text)
		}
	})

	t.Run("stage accepts winding arrays and scalars", func(t *testing.T) {
		f := &fake{}
		call(t, f, "tools/call", map[string]any{"name": "git_stage",
			"arguments": map[string]any{"project": "demo", "paths": []any{"a.txt", "b.txt"}}})
		if len(f.gitPaths) != 2 || f.gitPaths[0] != "a.txt" || f.gitPaths[1] != "b.txt" {
			t.Errorf("paths = %v, 期望 [a.txt b.txt]", f.gitPaths)
		}
		// Agent 把单个路径写成字符串也要认
		f2 := &fake{}
		call(t, f2, "tools/call", map[string]any{"name": "git_stage",
			"arguments": map[string]any{"project": "demo", "paths": "a.txt"}})
		if len(f2.gitPaths) != 1 || f2.gitPaths[0] != "a.txt" {
			t.Errorf("字符串 paths = %v, 期望 [a.txt]", f2.gitPaths)
		}
	})

	t.Run("commit requires message", func(t *testing.T) {
		f := &fake{}
		resp := call(t, f, "tools/call", map[string]any{"name": "git_commit",
			"arguments": map[string]any{"project": "demo"}})
		// 参数不对是协议层错误（JSON-RPC error），不是工具结果里的 isError。
		if resp["error"] == nil {
			t.Errorf("缺 message 应报参数错误，实际响应 = %v", resp)
		}
		if f.gitKey != "" {
			t.Error("参数不合格时不该转发给 Backend")
		}
	})

	t.Run("commit forwards message and amend", func(t *testing.T) {
		f := &fake{}
		call(t, f, "tools/call", map[string]any{"name": "git_commit",
			"arguments": map[string]any{"project": "demo", "message": "feat: x", "amend": true}})
		if f.gitMessage != "feat: x" || !f.gitAmend {
			t.Errorf("message=%q amend=%v", f.gitMessage, f.gitAmend)
		}
	})

	t.Run("diff forwards staged flag", func(t *testing.T) {
		f := &fake{}
		resp := call(t, f, "tools/call", map[string]any{"name": "git_diff",
			"arguments": map[string]any{"project": "demo", "path": "a.txt", "staged": true}})
		if !f.gitStaged || len(f.gitPaths) != 1 || f.gitPaths[0] != "a.txt" {
			t.Errorf("staged=%v paths=%v", f.gitStaged, f.gitPaths)
		}
		if !strings.Contains(resultText(t, resp), "+hello") {
			t.Error("diff 文本应原样返回")
		}
	})

	t.Run("pull forwards strategy", func(t *testing.T) {
		f := &fake{}
		call(t, f, "tools/call", map[string]any{"name": "git_pull",
			"arguments": map[string]any{"project": "demo", "strategy": "rebase"}})
		if f.gitStrategy != "rebase" {
			t.Errorf("strategy = %q, 期望 rebase", f.gitStrategy)
		}
	})

	t.Run("branch lists when name omitted", func(t *testing.T) {
		f := &fake{}
		resp := call(t, f, "tools/call", map[string]any{"name": "git_branch",
			"arguments": map[string]any{"project": "demo"}})
		if f.gitBranch != "" {
			t.Error("不给 name 时不该新建分支")
		}
		if !strings.Contains(resultText(t, resp), "dev") {
			t.Error("应列出本地分支")
		}
	})
}

// resultText 取 tools/call 结果里的文本内容；失败时用错误信息，便于断言。
func resultText(t *testing.T, resp map[string]any) string {
	t.Helper()
	res, _ := resp["result"].(map[string]any)
	content, _ := res["content"].([]any)
	var b strings.Builder
	for _, c := range content {
		if m, ok := c.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				b.WriteString(s)
			}
		}
	}
	return b.String()
}

// resultErr 返回结果里的错误文本（isError=true 时），否则空串。
func resultErr(t *testing.T, resp map[string]any) string {
	t.Helper()
	res, _ := resp["result"].(map[string]any)
	if isErr, ok := res["isError"].(bool); ok && isErr {
		return resultText(t, resp)
	}
	return ""
}

func TestStartProjectForwardsArgsAndWaitDefault(t *testing.T) {
	f := &fake{}
	resp := call(t, f, "tools/call", map[string]any{"name": "start_project",
		"arguments": map[string]any{"project": "lgsy", "config": "spring-boot-run"}})
	if f.startKey != "lgsy" || f.startCfg != "spring-boot-run" {
		t.Errorf("转给 daemon 的参数 = %q/%q, 期望 lgsy/spring-boot-run", f.startKey, f.startCfg)
	}
	if !f.startWait {
		t.Error("wait 没给时默认必须等就绪，否则 Agent 拿到 starting 就以为起来了")
	}
	text := toolText(t, resp)
	if !strings.Contains(text, `"state": "running"`) || !strings.Contains(text, `"port": 8081`) {
		t.Errorf("结果文本 = %q, 期望带上 state 与端口", text)
	}
	if resp["error"] != nil {
		t.Errorf("成功调用不应带协议错误: %v", resp["error"])
	}

	// 关掉等待必须真的传到 daemon，不能被默认值吃掉
	call(t, f, "tools/call", map[string]any{"name": "start_project",
		"arguments": map[string]any{"project": "lgsy", "wait": false}})
	if f.startWait {
		t.Error("wait=false 被忽略")
	}
}

// TestDaemonFailureIsToolErrorNotProtocolError 钉住两类错误的分工：
// 项目起不来是工具结果里的 isError（Agent 应该去读日志），参数写错才是协议错误。
// 少了这条区分，Agent 会把"端口被占"当成自己传参有误反复重试。
// TestBuildProjectForwardsTargetAndWait 盯住"打包"在 MCP 上的两个口径：
// target 原样转发（jib / package / 模块），以及默认不阻塞（打包可能跑几分钟）。
func TestBuildProjectForwardsTargetAndWait(t *testing.T) {
	f := &fake{}
	call(t, f, "tools/call", map[string]any{"name": "build_project",
		"arguments": map[string]any{"project": "lgsy", "target": "jib"}})
	if f.buildKey != "lgsy" || f.buildTo != "jib" {
		t.Errorf("转给 daemon 的 build 参数 = %q/%q，期望 lgsy/jib", f.buildKey, f.buildTo)
	}
	if f.buildWait {
		t.Error("默认不该阻塞：打包是后台任务，Agent 可以先去干别的")
	}
	call(t, f, "tools/call", map[string]any{"name": "build_project",
		"arguments": map[string]any{"project": "lgsy", "wait": true}})
	if !f.buildWait {
		t.Error("wait=true 被忽略")
	}
}

func TestDaemonFailureIsToolErrorNotProtocolError(t *testing.T) {
	f := &fake{startErr: errors.New("端口 8080 已被 PID 27208 占用")}
	resp := call(t, f, "tools/call", map[string]any{"name": "start_project",
		"arguments": map[string]any{"project": "lgsy"}})
	if resp["error"] != nil {
		t.Fatalf("后端失败被当成协议错误抛了: %v", resp["error"])
	}
	res := resp["result"].(map[string]any)
	if res["isError"] != true {
		t.Errorf("isError = %v, 期望 true", res["isError"])
	}
	if !strings.Contains(toolText(t, resp), "端口 8080 已被 PID 27208 占用") {
		t.Errorf("结果文本没带原始原因: %q", toolText(t, resp))
	}
}

func TestBadAndMissingParamsAreProtocolErrors(t *testing.T) {
	f := &fake{}
	// 缺必填：不能走到后端
	resp := call(t, f, "tools/call", map[string]any{"name": "start_project", "arguments": map[string]any{}})
	errObj, ok := resp["error"].(map[string]any)
	if !ok || errObj["code"] != float64(codeBadParams) {
		t.Fatalf("缺 project 时的响应 = %v, 期望 %d 参数错误", resp, codeBadParams)
	}
	if f.startKey != "" {
		t.Error("参数不全还去调了 daemon")
	}
	// 未知工具同样必须在协议层拒绝，不能静默返回空结果
	resp = call(t, f, "tools/call", map[string]any{"name": "drop_database", "arguments": map[string]any{}})
	if errObj, ok := resp["error"].(map[string]any); !ok || !strings.Contains(errObj["message"].(string), "未知工具") {
		t.Errorf("未知工具的响应 = %v, 期望报未知工具", resp)
	}
	// lines 写成非整数：报参数错误而不是悄悄按默认取
	resp = call(t, f, "tools/call", map[string]any{"name": "read_logs",
		"arguments": map[string]any{"project": "lgsy", "lines": "abc"}})
	if _, ok := resp["error"].(map[string]any); !ok {
		t.Errorf("lines=abc 的响应 = %v, 期望参数错误", resp)
	}
}

// TestNotificationsGetNoReply：通知回包会让客户端把响应错配到上一条请求上，
// 整个会话的 id 从此错位。
func TestNotificationsGetNoReply(t *testing.T) {
	var in strings.Builder
	in.WriteString(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":"req-7","method":"initialize","params":{"protocolVersion":"2024-11-05"}}` + "\n")
	var out strings.Builder
	if err := Serve(strings.NewReader(in.String()), &out, &fake{}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("输出 %d 行: %q, 期望通知不回包、只剩 initialize 的一行", len(lines), out.String())
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("第一行不是合法 JSON（%v）：%s", err, lines[0])
	}
	if m["id"] != "req-7" {
		t.Errorf("响应 id = %v, 期望原样回 req-7（客户端靠它配对请求）", m["id"])
	}
	if m["result"] == nil {
		t.Errorf("initialize 响应不完整: %s", lines[0])
	}
}

func TestGarbageLineGetsParseError(t *testing.T) {
	resp, reply := handle([]byte(`{not json`), &fake{})
	if !reply || resp.Error == nil || resp.Error.Code != codeParseError {
		t.Errorf("坏 JSON 的响应 = %+v, 期望 %d", resp, codeParseError)
	}
}

func TestReadLogsAndStopShape(t *testing.T) {
	f := &fake{}
	resp := call(t, f, "tools/call", map[string]any{"name": "read_logs",
		"arguments": map[string]any{"project": "lgsy", "lines": 50, "grep": "ERROR"}})
	if f.logsN != 50 || f.logsGrep != "ERROR" {
		t.Errorf("转给 daemon 的取参 = %d/%q, 期望 50/ERROR", f.logsN, f.logsGrep)
	}
	if !strings.Contains(toolText(t, resp), "BUILD FAILURE") {
		t.Errorf("日志文本缺内容: %q", toolText(t, resp))
	}

	resp = call(t, f, "tools/call", map[string]any{"name": "stop_project",
		"arguments": map[string]any{"project": "lgsy"}})
	if !f.stopForce {
		t.Error("force 默认应为 true")
	}
	if !strings.Contains(toolText(t, resp), `"noOp": true`) {
		t.Errorf("重复 stop 要能让 Agent 看出什么都没做: %q", toolText(t, resp))
	}

	call(t, f, "tools/call", map[string]any{"name": "add_project",
		"arguments": map[string]any{"dir": "D:/tmp/demo"}})
	if f.addDir != "D:/tmp/demo" {
		t.Errorf("add 转发的目录 = %q", f.addDir)
	}
	call(t, f, "tools/call", map[string]any{"name": "remove_project",
		"arguments": map[string]any{"project": "new1"}})
	if f.removeKey != "new1" {
		t.Errorf("remove 转发的键 = %q", f.removeKey)
	}
}

// TestEffectToolsContract 锁住三个效果工具在 MCP 上的契约：list 拿编号、revert 单条/批量、redo 重做。
// 批量的顺序（从大到小逐条）、失败即停带进度、坏参数在协议层拒绝，都是 Agent 实际依赖的语义。
func TestEffectToolsContract(t *testing.T) {
	f := &fake{}
	// list_effects：转发 limit，返回栈形状
	resp := call(t, f, "tools/call", map[string]any{"name": "list_effects",
		"arguments": map[string]any{"project": "lgsy", "limit": 5}})
	if f.effKey != "lgsy" || f.effLimit != 5 {
		t.Errorf("list_effects 转发 = %q/%d, 期望 lgsy/5", f.effKey, f.effLimit)
	}
	if !strings.Contains(toolText(t, resp), `"seq": 2`) || !strings.Contains(toolText(t, resp), `"redo"`) {
		t.Errorf("list_effects 应给出编号与重做栈: %q", toolText(t, resp))
	}

	// 单条乱序撤回：seq 透传
	f = &fake{}
	call(t, f, "tools/call", map[string]any{"name": "revert_effect",
		"arguments": map[string]any{"project": "lgsy", "seq": 2}})
	if f.revertKey != "lgsy" || f.revertSeq != 2 {
		t.Errorf("revert 转发 = %q/%d, 期望 lgsy/2", f.revertKey, f.revertSeq)
	}

	// 缺省：seq 不给就是 0（LIFO）
	f = &fake{}
	call(t, f, "tools/call", map[string]any{"name": "revert_effect",
		"arguments": map[string]any{"project": "lgsy"}})
	if f.revertSeq != 0 {
		t.Errorf("不带 seq 应转发 0（LIFO）, got %d", f.revertSeq)
	}
	if f.revertForce {
		t.Error("默认不该 force——冲突时服务端要先拒绝并提示")
	}

	// force=true 透传
	f = &fake{}
	call(t, f, "tools/call", map[string]any{"name": "revert_effect",
		"arguments": map[string]any{"project": "lgsy", "seq": 2, "force": true}})
	if !f.revertForce {
		t.Error("force=true 被忽略")
	}

	// 批量：[3,1,5] 按从大到小逐条撤
	f = &fake{}
	resp = call(t, f, "tools/call", map[string]any{"name": "revert_effect",
		"arguments": map[string]any{"project": "lgsy", "seqs": []any{3.0, 1.0, 5.0}}})
	want := []float64{5, 3, 1}
	if len(f.revertKeys) != 3 {
		t.Fatalf("批量应逐条撤 3 次, got %v", f.revertKeys)
	}
	for i, w := range want {
		if f.revertKeys[i] != int64(w) {
			t.Errorf("第 %d 次撤回应是 #%v（降序）, got %v", i, w, f.revertKeys[i])
		}
	}
	text := toolText(t, resp)
	if !strings.Contains(text, `"undone"`) || !strings.Contains(text, "5") {
		t.Errorf("批量结果应报告已撤编号: %q", text)
	}
	// 成功时不能有 stoppedAt（那是"中途停止"的标记，Agent 看到会误判为失败）；
	// 重做数量走顶层 redoCount。
	var success struct {
		Undone    []int64        `json:"undone"`
		RedoCount int            `json:"redoCount"`
		Stopped   map[string]any `json:"stoppedAt"`
	}
	if err := json.Unmarshal([]byte(text), &success); err != nil {
		t.Fatalf("解析成功结果: %v", err)
	}
	if success.Stopped != nil {
		t.Errorf("成功时 stoppedAt 应缺席, got %v", success.Stopped)
	}
	if success.RedoCount == 0 {
		t.Errorf("成功时应带 redoCount: %q", text)
	}
	if resp["error"] != nil {
		t.Errorf("成功调用不应带协议错误: %v", resp["error"])
	}

	// 批量中途失败：报告进度而不是吞掉，也不是协议错误
	f = &fake{revertErr: errors.New("效果栈里没有编号为 3 的记录")}
	resp = call(t, f, "tools/call", map[string]any{"name": "revert_effect",
		"arguments": map[string]any{"project": "lgsy", "seqs": []any{3.0, 1.0}}})
	if resp["error"] != nil {
		t.Fatalf("中途失败应是工具结果而非协议错误: %v", resp["error"])
	}
	text = toolText(t, resp)
	if !strings.Contains(text, `"stoppedAt"`) || !strings.Contains(text, `"seq": 3`) || !strings.Contains(text, `"reverted": 0`) {
		t.Errorf("中途失败应带 stoppedAt（编号+已撤进度）: %q", text)
	}

	// 批量撞冲突（409）：停下并标 needForce，不是协议错误
	f = &fake{revertErr: &api.HTTPError{StatusCode: http.StatusConflict, Message: "先撤 #2"}}
	resp = call(t, f, "tools/call", map[string]any{"name": "revert_effect",
		"arguments": map[string]any{"project": "lgsy", "seqs": []any{1.0}}})
	if resp["error"] != nil {
		t.Fatalf("冲突应是工具结果而非协议错误: %v", resp["error"])
	}
	text = toolText(t, resp)
	if !strings.Contains(text, `"needForce": true`) {
		t.Errorf("冲突应标 needForce 让 Agent 知道加 force 重试: %q", text)
	}
	if !strings.Contains(text, `"remaining"`) {
		t.Errorf("冲突应给出剩余编号，Agent 才能只重试剩下的: %q", text)
	}

	// 部分成功后撞冲突：#3 先撤、#1 撞冲突 → undone=[3]、remaining=[1]。
	// remaining 必须是"剩下没撤的"，否则 Agent 拿 [3,1] 重试会撞"不存在的效果"。
	f = &fake{revertErrOn: map[int64]error{
		1: &api.HTTPError{StatusCode: http.StatusConflict, Message: "先撤 #2"},
	}}
	resp = call(t, f, "tools/call", map[string]any{"name": "revert_effect",
		"arguments": map[string]any{"project": "lgsy", "seqs": []any{3.0, 1.0}}})
	if resp["error"] != nil {
		t.Fatalf("部分成功后撞冲突应是工具结果: %v", resp["error"])
	}
	var out struct {
		Undone  []int64        `json:"undone"`
		Stopped map[string]any `json:"stoppedAt"`
	}
	if err := json.Unmarshal([]byte(toolText(t, resp)), &out); err != nil {
		t.Fatalf("解析批量结果: %v (%s)", err, toolText(t, resp))
	}
	if len(out.Undone) != 1 || out.Undone[0] != 3 {
		t.Errorf("应报告已撤 #3, got %v", out.Undone)
	}
	rem, ok := out.Stopped["remaining"].([]any)
	if !ok || len(rem) != 1 || int64(rem[0].(float64)) != 1 {
		t.Errorf("剩余应只含 #1（#3 已撤掉）: %v", out.Stopped["remaining"])
	}
	if out.Stopped["needForce"] != true {
		t.Errorf("应标 needForce: %v", out.Stopped)
	}

	// 坏参数在协议层拒绝：负数、重复、空串元素、类型不对
	for _, bad := range []any{
		[]any{-1.0}, []any{0.0}, []any{1.0, 1.0}, []any{"x"}, []any{true}, "3,1",
	} {
		f = &fake{}
		resp = call(t, f, "tools/call", map[string]any{"name": "revert_effect",
			"arguments": map[string]any{"project": "lgsy", "seqs": bad}})
		if _, ok := resp["error"].(map[string]any); !ok {
			t.Errorf("seqs=%v 的响应 = %v, 期望协议层参数错误", bad, resp)
		}
		if len(f.revertKeys) > 0 {
			t.Errorf("seqs=%v 参数错误还去调了 daemon", bad)
		}
	}

	// redo_effect：转发键
	f = &fake{}
	call(t, f, "tools/call", map[string]any{"name": "redo_effect",
		"arguments": map[string]any{"project": "lgsy"}})
	if f.redoKey != "lgsy" {
		t.Errorf("redo 转发的键 = %q", f.redoKey)
	}
}

// TestListAllEffectsTool 跨项目总览工具：limit/path 转发，结果带项目名；
// 空结果给可读文案而不是空 JSON。
func TestListAllEffectsTool(t *testing.T) {
	f := &fake{}
	resp := call(t, f, "tools/call", map[string]any{"name": "list_all_effects",
		"arguments": map[string]any{"limit": 5.0, "path": "src/"}})
	if f.allLimit != 5 || f.allPath != "src/" {
		t.Errorf("转发 = %d/%q, 期望 5/src/", f.allLimit, f.allPath)
	}
	text := toolText(t, resp)
	if !strings.Contains(text, `"projectName": "demo"`) || !strings.Contains(text, `"path": "a.txt"`) {
		t.Errorf("总览应带项目名与路径: %q", text)
	}
	if resp["error"] != nil {
		t.Errorf("成功调用不应带协议错误: %v", resp["error"])
	}
}

// TestArchiveToolsMoveFilesLocally 归档工具只在本地路径间搬运：
// 导出把字节写到指定路径，导入把指定路径的字节读上来。协议里不传二进制。
func TestArchiveToolsMoveFilesLocally(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sub", "effects.zip")

	// 导出：写文件 + 建目录
	f := &fake{}
	resp := call(t, f, "tools/call", map[string]any{"name": "export_effects_archive",
		"arguments": map[string]any{"project": "lgsy", "path": out}})
	if f.exportKey != "lgsy" {
		t.Errorf("导出转发项目 = %q", f.exportKey)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("归档文件没写出: %v", err)
	}
	if !strings.Contains(toolText(t, resp), out) {
		t.Errorf("结果应报出路径: %q", toolText(t, resp))
	}

	// 已存在不覆盖（Agent 重试不该冲掉上一次的归档）。
	// 这是运行时冲突（参数合法），所以是工具结果里的 isError，不是协议错误。
	resp = call(t, f, "tools/call", map[string]any{"name": "export_effects_archive",
		"arguments": map[string]any{"project": "lgsy", "path": out}})
	if _, isProto := resp["error"].(map[string]any); isProto {
		t.Errorf("已存在应是工具错误而非协议错误: %v", resp)
	}
	if !strings.Contains(toolText(t, resp), "已存在") {
		t.Errorf("结果应说明文件已存在: %q", toolText(t, resp))
	}

	// 导入：读文件 → 上传
	f = &fake{}
	resp = call(t, f, "tools/call", map[string]any{"name": "import_effects_archive",
		"arguments": map[string]any{"project": "dst", "path": out}})
	if f.importKey != "dst" {
		t.Errorf("导入转发项目 = %q", f.importKey)
	}
	if len(f.importData) == 0 {
		t.Error("导入应把文件内容读上来")
	}
	if f.importReplace {
		t.Error("默认不该 replace")
	}
	if !strings.Contains(toolText(t, resp), "已导入") {
		t.Errorf("结果应报告导入: %q", toolText(t, resp))
	}

	// replace=true 透传
	f = &fake{}
	call(t, f, "tools/call", map[string]any{"name": "import_effects_archive",
		"arguments": map[string]any{"project": "dst", "path": out, "replace": true}})
	if !f.importReplace {
		t.Error("replace=true 被忽略")
	}

	// 缺参与坏后缀在协议层拒绝
	for _, args := range []map[string]any{
		{"path": out},                        // 缺 project
		{"project": "lgsy"},                  // 缺 path
		{"project": "lgsy", "path": "x.tar"}, // 后缀不对
	} {
		f = &fake{}
		resp = call(t, f, "tools/call", map[string]any{"name": "export_effects_archive",
			"arguments": args})
		if _, ok := resp["error"].(map[string]any); !ok {
			t.Errorf("参数 %v 应是协议层错误: %v", args, resp)
		}
		if f.exportKey != "" {
			t.Errorf("参数 %v 错误还去调了 daemon", args)
		}
	}
}

// TestServeSurvivesOversizedLine：一条超过 4MB 的输入行曾经让 Serve 直接返回
// ErrTooLong，整个 MCP 进程退出——一条胖消息就能打死服务。现在超限行被丢弃并
// 回一条解析错误，后面的合法请求照常服务。
func TestServeSurvivesOversizedLine(t *testing.T) {
	fat := strings.Repeat("x", maxLine+1)
	var in strings.Builder
	in.WriteString(`{"jsonrpc":"2.0","id":"req-1","method":"ping"}` + "\n")
	in.WriteString(fat + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":"req-2","method":"ping"}` + "\n")

	var out strings.Builder
	if err := Serve(strings.NewReader(in.String()), &out, &fake{}); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("输出 %d 行: %q, 期望 ping + 解析错误 + ping", len(lines), out.String())
	}
	var parseErr map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &parseErr); err != nil {
		t.Fatalf("第二行不是合法 JSON（%v）：%s", err, lines[1])
	}
	if code, _ := parseErr["error"].(map[string]any)["code"].(float64); code != codeParseError {
		t.Errorf("超限行响应 = %v, 期望 code=%d 的解析错误", lines[1], codeParseError)
	}
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &last); err != nil {
		t.Fatalf("第三行不是合法 JSON（%v）：%s", err, lines[2])
	}
	if last["id"] != "req-2" {
		t.Errorf("超限行之后的服务被打断: 第三行 = %s", lines[2])
	}
}
