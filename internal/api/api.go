// Package api 是 daemon 的本地 HTTP 面：GUI、CLI、MCP 都走这里，保证状态唯一。
package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"runlite/internal/config"
	"runlite/internal/effects"
	"runlite/internal/env"
	"runlite/internal/fsutil"
	"runlite/internal/git"
	"runlite/internal/logs"
	"runlite/internal/proc"
	"runlite/internal/project"
	"runlite/internal/service"
)

type Server struct {
	svc        *service.Service
	token      string
	ln         net.Listener
	http       *http.Server
	onShutdown func()
}

func NewToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "runlite-insecure-token"
	}
	return hex.EncodeToString(b[:])
}

func New(svc *service.Service, token string) *Server {
	s := &Server{svc: svc, token: token}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/doctor", s.doctor)
	mux.HandleFunc("GET /api/projects", s.listProjects)
	mux.HandleFunc("POST /api/projects", s.addProject)
	mux.HandleFunc("DELETE /api/projects/{key}", s.removeProject)
	mux.HandleFunc("GET /api/projects/{key}", s.getProject)
	mux.HandleFunc("POST /api/projects/{key}/start", s.startProject)
	mux.HandleFunc("POST /api/projects/{key}/stop", s.stopProject)
	mux.HandleFunc("POST /api/projects/{key}/restart", s.restartProject)
	mux.HandleFunc("POST /api/projects/{key}/refresh", s.refreshProject)
	mux.HandleFunc("GET /api/projects/{key}/logs", s.projectLogs)
	mux.HandleFunc("GET /api/runs", s.listRuns)
	mux.HandleFunc("POST /api/prune", s.prune)
	mux.HandleFunc("POST /api/shutdown", s.shutdown)
	// Git 集成：分支显示 + 切换
	mux.HandleFunc("GET /api/projects/{key}/git/status", s.gitStatus)
	mux.HandleFunc("GET /api/projects/{key}/git/branches", s.gitBranches)
	mux.HandleFunc("POST /api/projects/{key}/git/checkout", s.gitCheckout)
	// IDEA 风格 Git 工作流：工作区改动、暂存、提交、推送、更新、差异、历史、贮藏、分支
	mux.HandleFunc("GET /api/projects/{key}/git/workspace", s.gitWorkspace)
	mux.HandleFunc("POST /api/projects/{key}/git/stage", s.gitStage)
	mux.HandleFunc("POST /api/projects/{key}/git/unstage", s.gitUnstage)
	mux.HandleFunc("POST /api/projects/{key}/git/discard", s.gitDiscard)
	mux.HandleFunc("POST /api/projects/{key}/git/commit", s.gitCommit)
	mux.HandleFunc("POST /api/projects/{key}/git/push", s.gitPush)
	mux.HandleFunc("POST /api/projects/{key}/git/pull", s.gitPull)
	mux.HandleFunc("POST /api/projects/{key}/git/fetch", s.gitFetch)
	mux.HandleFunc("GET /api/projects/{key}/git/diff", s.gitDiff)
	mux.HandleFunc("GET /api/projects/{key}/git/log", s.gitLog)
	mux.HandleFunc("GET /api/projects/{key}/git/stash", s.gitStashList)
	mux.HandleFunc("POST /api/projects/{key}/git/stash", s.gitStash)
	mux.HandleFunc("POST /api/projects/{key}/git/branch", s.gitCreateBranch)
	mux.HandleFunc("DELETE /api/projects/{key}/git/branch", s.gitDeleteBranch)
	mux.HandleFunc("POST /api/projects/{key}/git/merge", s.gitMerge)
	// Git 工具窗口其余动作：变基/中止、拣选、回退、重置、分支重命名、标签、远端、
	// blame、提交详情、文件历史、版本比较、冲突解决
	mux.HandleFunc("POST /api/projects/{key}/git/rebase", s.gitRebase)
	mux.HandleFunc("POST /api/projects/{key}/git/abort", s.gitAbort)
	mux.HandleFunc("POST /api/projects/{key}/git/cherry-pick", s.gitCherryPick)
	mux.HandleFunc("POST /api/projects/{key}/git/revert", s.gitRevert)
	mux.HandleFunc("POST /api/projects/{key}/git/reset", s.gitReset)
	mux.HandleFunc("POST /api/projects/{key}/git/rename-branch", s.gitRenameBranch)
	mux.HandleFunc("POST /api/projects/{key}/git/checkout-revision", s.gitCheckoutRevision)
	mux.HandleFunc("POST /api/projects/{key}/git/checkout-remote", s.gitCheckoutRemote)
	mux.HandleFunc("GET /api/projects/{key}/git/remote-branches", s.gitRemoteBranches)
	mux.HandleFunc("GET /api/projects/{key}/git/tags", s.gitTags)
	mux.HandleFunc("POST /api/projects/{key}/git/tag", s.gitCreateTag)
	mux.HandleFunc("DELETE /api/projects/{key}/git/tag", s.gitDeleteTag)
	mux.HandleFunc("POST /api/projects/{key}/git/tag/push", s.gitPushTag)
	mux.HandleFunc("GET /api/projects/{key}/git/remotes", s.gitRemotes)
	mux.HandleFunc("POST /api/projects/{key}/git/remotes", s.gitAddRemote)
	mux.HandleFunc("DELETE /api/projects/{key}/git/remotes", s.gitRemoveRemote)
	mux.HandleFunc("GET /api/projects/{key}/git/blame", s.gitBlame)
	mux.HandleFunc("GET /api/projects/{key}/git/commit", s.gitCommitDetail)
	mux.HandleFunc("GET /api/projects/{key}/git/commit/diff", s.gitCommitDiff)
	mux.HandleFunc("GET /api/projects/{key}/git/file-log", s.gitFileLog)
	mux.HandleFunc("GET /api/projects/{key}/git/compare", s.gitCompare)
	mux.HandleFunc("POST /api/projects/{key}/git/resolve", s.gitResolve)
	// JDWP 调试：attach、断点、单步、栈与局部变量
	mux.HandleFunc("POST /api/projects/{key}/debug/attach", s.debugAttach)
	mux.HandleFunc("GET /api/projects/{key}/debug/status", s.debugStatus)
	mux.HandleFunc("POST /api/projects/{key}/debug/break", s.debugBreak)
	mux.HandleFunc("POST /api/projects/{key}/debug/breakpoints/clear", s.debugClearBreakpoints)
	mux.HandleFunc("POST /api/projects/{key}/debug/resume", s.debugResume)
	mux.HandleFunc("POST /api/projects/{key}/debug/step", s.debugStep)
	mux.HandleFunc("GET /api/projects/{key}/debug/stack", s.debugStack)
	mux.HandleFunc("GET /api/projects/{key}/debug/locals", s.debugLocals)
	mux.HandleFunc("GET /api/projects/{key}/debug/wait", s.debugWait)
	mux.HandleFunc("POST /api/projects/{key}/debug/detach", s.debugDetach)
	// 3-way 逐块合并：读冲突块、按块选择 ours/theirs/both/skip
	mux.HandleFunc("GET /api/projects/{key}/git/conflicts", s.gitConflicts)
	mux.HandleFunc("POST /api/projects/{key}/git/resolve-blocks", s.gitResolveBlocks)
	// IDE 层：Spring 语义模型、补全、诊断、符号跳转、变更列表、提交图
	mux.HandleFunc("GET /api/projects/{key}/ide/model", s.ideModel)
	mux.HandleFunc("GET /api/projects/{key}/ide/check", s.ideCheck)
	mux.HandleFunc("GET /api/projects/{key}/ide/symbols", s.ideSymbols)
	mux.HandleFunc("POST /api/projects/{key}/ide/complete", s.ideComplete)
	// Java 语义（jdtls）：状态、定义、引用、悬停、诊断
	mux.HandleFunc("GET /api/projects/{key}/ide/java/status", s.javaStatus)
	mux.HandleFunc("POST /api/projects/{key}/ide/definition", s.javaDefinition)
	mux.HandleFunc("POST /api/projects/{key}/ide/references", s.javaReferences)
	mux.HandleFunc("POST /api/projects/{key}/ide/hover", s.javaHover)
	mux.HandleFunc("POST /api/projects/{key}/ide/java/complete", s.javaComplete)
	mux.HandleFunc("GET /api/projects/{key}/ide/java/diagnostics", s.javaDiagnostics)
	mux.HandleFunc("GET /api/projects/{key}/changelists", s.changelists)
	mux.HandleFunc("POST /api/projects/{key}/changelists", s.changelistAction)
	mux.HandleFunc("GET /api/projects/{key}/git/graph", s.gitGraph)
	// Spring Profile 管理
	mux.HandleFunc("GET /api/projects/{key}/profiles", s.profiles)
	mux.HandleFunc("POST /api/projects/{key}/profile", s.setProfile)
	// 失败原因提取
	mux.HandleFunc("GET /api/projects/{key}/failure", s.failureReason)
	// 文件查看 / 编辑
	mux.HandleFunc("GET /api/projects/{key}/files", s.listFiles)
	mux.HandleFunc("GET /api/projects/{key}/file", s.readFile)
	mux.HandleFunc("PUT /api/projects/{key}/file", s.writeFile)
	mux.HandleFunc("DELETE /api/projects/{key}/file", s.deleteFile)
	// 文件编辑的可撤回效果（LIFO + 乱序撤回 + 重做）
	mux.HandleFunc("GET /api/projects/{key}/effects", s.listEffects)
	mux.HandleFunc("GET /api/projects/{key}/effects/export", s.exportEffects)
	mux.HandleFunc("POST /api/projects/{key}/effects/import", s.importEffects)
	mux.HandleFunc("GET /api/effects", s.allEffects)
	mux.HandleFunc("POST /api/projects/{key}/revert", s.revert)
	mux.HandleFunc("POST /api/projects/{key}/redo", s.redo)
	// 一次性打包（package / build / jib）
	mux.HandleFunc("POST /api/projects/{key}/build", s.buildProject)
	// 测试运行：跑项目自己的 test 任务并解析 JUnit XML
	mux.HandleFunc("POST /api/projects/{key}/test", s.testProject)
	// 设置面板读写 settings.json
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	s.http = &http.Server{Handler: s.auth(mux)}
	return s
}

// auth 只允许带 token 的本机调用；拒绝带浏览器 Origin 的请求，避免网页里一段 JS
// 就能操作本机进程（端口虽然只绑 127.0.0.1，但浏览器可以访问本机回环）。
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && !strings.HasPrefix(origin, "runlite://") {
			writeErr(w, http.StatusForbidden, errors.New("拒绝来自浏览器来源的调用"))
			return
		}
		if r.URL.Path != "/api/health" && r.Header.Get("X-Runlite-Token") != s.token {
			writeErr(w, http.StatusUnauthorized, errors.New("token 缺失或不正确"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) Serve() error { return s.http.Serve(s.ln) }

func (s *Server) OnShutdown(f func()) { s.onShutdown = f }

func (s *Server) Shutdown(ctx context.Context) error { return s.http.Shutdown(ctx) }

// Listen 优先固定端口失败则让系统分配，返回实际端口。
// ErrDaemonExists 表示首选端口上已经有一个 runlite daemon 在服务。
// 第二个 daemon 必须拒绝启动：两个进程各有一份内存状态，GUI/CLI/MCP 就会看到互相
// 矛盾的项目状态，那正是"daemon 作为唯一事实源"要消除的东西。
var ErrDaemonExists = errors.New("该端口上已有 runlite daemon 在运行")

// Probe 不带 token 探一下某端口是不是 runlite daemon（/api/health 本来就免鉴权），
// 顺带取回它的主目录：两个 daemon 抢同一端口时，只有 home 能说明"那是谁的 daemon"。
// 探不到就返回 pid 0。
func Probe(port int, timeout time.Duration) (int, string) {
	c := http.Client{Timeout: timeout}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/api/health", port))
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	var out struct {
		OK   bool   `json:"ok"`
		PID  int    `json:"pid"`
		Home string `json:"home"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || !out.OK {
		return 0, ""
	}
	return out.PID, out.Home
}

func (s *Server) Listen(preferred int) (int, error) {
	addr := fmt.Sprintf("127.0.0.1:%d", preferred)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		// 绑不上先看是不是同行：是的话直接拒绝，不写 daemon.json，不去抢事实源。
		if pid, _ := Probe(preferred, 2*time.Second); pid > 0 {
			return 0, fmt.Errorf("%w（pid %d，端口 %d）", ErrDaemonExists, pid, preferred)
		}
		// 否则是被别的程序占了，退回临时端口，保证本机还能用一个 daemon。
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
	}
	s.ln = ln
	return ln.Addr().(*net.TCPAddr).Port, nil
}

type ProjectView struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name"`
	Dir     string                 `json:"dir"`
	Kind    string                 `json:"kind"`
	Active  string                 `json:"active"`
	Configs []project.LaunchConfig `json:"configs"`
	Notes   []string               `json:"notes,omitempty"`
	// Modules 是检测到的子模块（Gradle :a:b / Maven 相对路径），GUI 左侧模块列表用。
	Modules []string `json:"modules,omitempty"`
	// RequiredJava 是工程声明的 JDK 主版本，0 = 未声明。
	RequiredJava int `json:"requiredJava,omitempty"`
	// Spring Profile：从 application-*.yaml 提取，默认值来自 spring.profiles.active。
	Profiles       []string `json:"profiles,omitempty"`
	DefaultProfile string   `json:"defaultProfile,omitempty"`
	// Revision 是项目配置代数；GUI 切换 Profile 时回传，daemon 用它做乐观并发检查。
	Revision uint64    `json:"revision,omitempty"`
	Run      *proc.Run `json:"run,omitempty"`
}

func (s *Server) view(p *project.Project) ProjectView {
	v := ProjectView{ID: p.ID, Name: p.Name, Dir: p.Dir, Kind: string(p.Kind), Active: p.Active,
		Configs: p.Configs, Notes: p.Notes, Modules: p.Modules, RequiredJava: p.RequiredJava,
		Profiles: p.Profiles, DefaultProfile: p.DefaultProfile, Revision: p.Revision}
	// 正在跑的那次优先；没有就跑完最近一次，让 failed/zombie 也能被看见，
	// 而不是统一含糊成"停止"。
	if r, ok := s.svc.RunByID(p.ID); ok {
		v.Run = r
	} else if r, ok := s.svc.LastRun(p.ID); ok {
		v.Run = r
	}
	return v
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": Version, "pid": os.Getpid(), "home": s.svc.Home()})
}

func (s *Server) doctor(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.svc.InvalidateReport()
	}
	writeJSON(w, http.StatusOK, s.svc.Report())
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps := s.svc.Projects()
	out := make([]ProjectView, 0, len(ps))
	for _, p := range ps {
		out = append(out, s.view(p))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) addProject(w http.ResponseWriter, r *http.Request) {
	var req service.AddRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	p, err := s.svc.Add(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(p))
}

func (s *Server) removeProject(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.Remove(r.PathValue("key")); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": true})
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.svc.Resolve(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(p))
}

func (s *Server) startProject(w http.ResponseWriter, r *http.Request) {
	var req service.StartRequest
	// A malformed body must fail loudly, not silently start with a zero-value
	// request (addProject already answered 400 for the same shape).
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.Key = r.PathValue("key")
	run, err := s.svc.Start(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if wait := r.URL.Query().Get("wait"); wait == "1" {
		run = s.waitRun(run.ProjectID, run.ID)
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) waitRun(projectID, runID string) *proc.Run {
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		r, ok := s.svc.RunByID(projectID)
		if !ok {
			if rs := s.svc.Runs(); len(rs) > 0 && rs[0].ID == runID {
				return rs[0]
			}
			return nil
		}
		if r.ID != runID {
			return r
		}
		switch r.State {
		case proc.StateRunning, proc.StateFailed, proc.StateStopped, proc.StateZombie:
			return r
		case proc.StateStarting:
			// daemon 已经给出"启动比预期慢"的结论，再干等没有意义：
			// 把当前事实交回客户端，由它决定继续查还是先去做别的。
			if r.Reason != "" {
				return r
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	r, _ := s.svc.RunByID(projectID)
	return r
}

func (s *Server) stopProject(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1"
	run, err := s.svc.Stop(r.PathValue("key"), force)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) restartProject(w http.ResponseWriter, r *http.Request) {
	var req service.StartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.Key = r.PathValue("key")
	run, err := s.svc.Restart(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// refreshProject 重新识别一个已注册项目（老注册表没有模块/profile 这些新字段时用）。
func (s *Server) refreshProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.svc.ReDetect(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(p))
}

func (s *Server) projectLogs(w http.ResponseWriter, r *http.Request) {
	n := intQuery(r, "n", 200)
	since := intQuery(r, "since", 0)
	run, lines, err := s.svc.Logs(r.PathValue("key"), n, since, r.URL.Query().Get("grep"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "lines": lines})
}

// ---- Git handlers ----

func (s *Server) gitStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.GitStatus(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) gitBranches(w http.ResponseWriter, r *http.Request) {
	branches, err := s.svc.GitBranches(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"branches": branches})
}

func (s *Server) gitCheckout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Branch == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 branch 字段"))
		return
	}
	if err := s.svc.GitCheckout(r.PathValue("key"), req.Branch); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"switched": req.Branch})
}

// gitPaths 从请求体里读路径列表。多个端点共用同一形状：{"paths": [...]}。
func gitPaths(r *http.Request) ([]string, error) {
	var req struct {
		Paths []string `json:"paths"`
	}
	if r.ContentLength == 0 {
		return nil, nil // 空 body = 对整个仓库操作
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	return req.Paths, nil
}

func (s *Server) gitWorkspace(w http.ResponseWriter, r *http.Request) {
	ws, err := s.svc.GitWorkspace(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) gitStage(w http.ResponseWriter, r *http.Request) {
	paths, err := gitPaths(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.GitStage(r.PathValue("key"), paths); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"staged": paths})
}

func (s *Server) gitUnstage(w http.ResponseWriter, r *http.Request) {
	paths, err := gitPaths(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.GitUnstage(r.PathValue("key"), paths); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unstaged": paths})
}

func (s *Server) gitDiscard(w http.ResponseWriter, r *http.Request) {
	paths, err := gitPaths(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.GitDiscard(r.PathValue("key"), paths); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"discarded": paths})
}

func (s *Server) gitCommit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Message string `json:"message"`
		Amend   bool   `json:"amend"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.GitCommit(r.PathValue("key"), req.Message, req.Amend); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"committed": true, "message": req.Message})
}

func (s *Server) gitPush(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Force bool `json:"force"`
		Tags  bool `json:"tags"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	var err error
	if req.Force || req.Tags {
		err = s.svc.GitPushWith(r.PathValue("key"), req.Force, req.Tags)
	} else {
		err = s.svc.GitPush(r.PathValue("key"))
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pushed": true, "force": req.Force, "tags": req.Tags})
}

func (s *Server) gitPull(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Strategy string `json:"strategy"`
	}
	if r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if err := s.svc.GitPull(r.PathValue("key"), req.Strategy); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pulled": true})
}

func (s *Server) gitFetch(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.GitFetch(r.PathValue("key")); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"fetched": true})
}

func (s *Server) gitDiff(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	staged := r.URL.Query().Get("staged") == "1"
	diff, err := s.svc.GitDiff(r.PathValue("key"), path, staged)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"diff": diff, "path": path, "staged": staged})
}

func (s *Server) gitLog(w http.ResponseWriter, r *http.Request) {
	commits, err := s.svc.GitLog(r.PathValue("key"), intQuery(r, "n", 30))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commits": commits})
}

func (s *Server) gitStashList(w http.ResponseWriter, r *http.Request) {
	stashes, err := s.svc.GitStashes(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stashes": stashes})
}

func (s *Server) gitStash(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action  string `json:"action"` // ""/push/apply/pop/drop
		Ref     string `json:"ref"`
		Message string `json:"message"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	if err := s.svc.GitStash(r.PathValue("key"), req.Action, req.Ref, req.Message); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"action": req.Action, "ref": req.Ref})
}

func (s *Server) gitCreateBranch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		StartPoint string `json:"startPoint"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 name 字段"))
		return
	}
	if err := s.svc.GitCreateBranch(r.PathValue("key"), req.Name, req.StartPoint); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"created": req.Name})
}

func (s *Server) gitDeleteBranch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 name 参数"))
		return
	}
	if err := s.svc.GitDeleteBranch(r.PathValue("key"), name, q.Get("force") == "1"); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) gitMerge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Branch == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 branch 字段"))
		return
	}
	if err := s.svc.GitMerge(r.PathValue("key"), req.Branch); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"merged": req.Branch})
}

func (s *Server) gitRebase(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Onto string `json:"onto"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Onto == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 onto 字段"))
		return
	}
	if err := s.svc.GitRebase(r.PathValue("key"), req.Onto); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rebased": req.Onto})
}

func (s *Server) gitAbort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Operation string `json:"operation"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	op := req.Operation
	if err := s.svc.GitAbort(r.PathValue("key"), op); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if op == "" {
		if detected, oerr := s.svc.GitOperation(r.PathValue("key")); oerr == nil {
			op = detected
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"aborted": true, "operation": op})
}

func (s *Server) gitCherryPick(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Commits []string `json:"commits"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Commits) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 commits 字段"))
		return
	}
	if err := s.svc.GitCherryPick(r.PathValue("key"), req.Commits); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cherryPicked": req.Commits})
}

func (s *Server) gitRevert(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Commit string `json:"commit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Commit == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 commit 字段"))
		return
	}
	if err := s.svc.GitRevert(r.PathValue("key"), req.Commit); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reverted": req.Commit})
}

func (s *Server) gitReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Revision string `json:"revision"`
		Mode     string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Revision == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 revision 字段"))
		return
	}
	if err := s.svc.GitReset(r.PathValue("key"), req.Revision, req.Mode); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reset": req.Revision, "mode": req.Mode})
}

func (s *Server) gitRenameBranch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.New == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 new 字段"))
		return
	}
	if err := s.svc.GitRenameBranch(r.PathValue("key"), req.Old, req.New); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"renamed": req.New})
}

func (s *Server) gitCheckoutRevision(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Revision string `json:"revision"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Revision == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 revision 字段"))
		return
	}
	if err := s.svc.GitCheckoutRevision(r.PathValue("key"), req.Revision); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checkedOut": req.Revision, "detached": true})
}

func (s *Server) gitCheckoutRemote(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Remote string `json:"remote"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Remote == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 remote 字段"))
		return
	}
	if err := s.svc.GitCheckoutRemote(r.PathValue("key"), req.Remote); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tracking": req.Remote})
}

func (s *Server) gitRemoteBranches(w http.ResponseWriter, r *http.Request) {
	branches, err := s.svc.GitRemoteBranches(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"branches": branches})
}

func (s *Server) gitTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.svc.GitTags(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags})
}

func (s *Server) gitCreateTag(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Message  string `json:"message"`
		Revision string `json:"revision"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 name 字段"))
		return
	}
	if err := s.svc.GitCreateTag(r.PathValue("key"), req.Name, req.Message, req.Revision); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"created": req.Name})
}

func (s *Server) gitDeleteTag(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 name 参数"))
		return
	}
	if err := s.svc.GitDeleteTag(r.PathValue("key"), name); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) gitPushTag(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Remote string `json:"remote"`
		All    bool   `json:"all"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	var err error
	if req.All {
		err = s.svc.GitPushTags(r.PathValue("key"), req.Remote)
	} else {
		if req.Name == "" {
			writeErr(w, http.StatusBadRequest, errors.New("缺少 name 字段"))
			return
		}
		err = s.svc.GitPushTag(r.PathValue("key"), req.Remote, req.Name)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pushed": req.Name, "all": req.All})
}

func (s *Server) gitRemotes(w http.ResponseWriter, r *http.Request) {
	remotes, err := s.svc.GitRemotes(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"remotes": remotes})
}

func (s *Server) gitAddRemote(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" || req.URL == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 name 或 url 字段"))
		return
	}
	if err := s.svc.GitAddRemote(r.PathValue("key"), req.Name, req.URL); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"added": req.Name})
}

func (s *Server) gitRemoveRemote(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 name 参数"))
		return
	}
	if err := s.svc.GitRemoveRemote(r.PathValue("key"), name); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": name})
}

func (s *Server) gitBlame(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 path 参数"))
		return
	}
	res, err := s.svc.GitBlame(r.PathValue("key"), path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) gitCommitDetail(w http.ResponseWriter, r *http.Request) {
	hash := r.URL.Query().Get("hash")
	if hash == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 hash 参数"))
		return
	}
	d, err := s.svc.GitCommitDetail(r.PathValue("key"), hash)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) gitCommitDiff(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	hash := q.Get("hash")
	if hash == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 hash 参数"))
		return
	}
	diff, err := s.svc.GitCommitDiff(r.PathValue("key"), hash, q.Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"diff": diff, "hash": hash, "path": q.Get("path")})
}

func (s *Server) gitFileLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	path := q.Get("path")
	if path == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 path 参数"))
		return
	}
	commits, err := s.svc.GitFileLog(r.PathValue("key"), path, intQuery(r, "n", 30))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commits": commits, "path": path})
}

func (s *Server) gitCompare(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := q.Get("from")
	if from == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 from 参数"))
		return
	}
	diff, err := s.svc.GitCompare(r.PathValue("key"), from, q.Get("to"), q.Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"diff": diff, "from": from, "to": q.Get("to")})
}

func (s *Server) gitResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths []string `json:"paths"`
		Side  string   `json:"side"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 paths 字段"))
		return
	}
	if err := s.svc.GitResolve(r.PathValue("key"), req.Paths, req.Side); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"resolved": req.Paths, "side": req.Side})
}

// ---- Profile handlers ----

func (s *Server) profiles(w http.ResponseWriter, r *http.Request) {
	profiles, defaultProfile, err := s.svc.Profiles(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": profiles, "default": defaultProfile})
}

func (s *Server) setProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Profile  string `json:"profile"`
		Expected uint64 `json:"expectedRevision,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// 空 profile 是合法值："跟随项目配置"就是把它清掉，而不是保留旧值。
	rev, err := s.svc.SetProfile(r.PathValue("key"), req.Profile, req.Expected)
	if err != nil {
		// 乐观并发冲突不是"参数错了"，而是"你基于的视图已经过期"：409 让客户端知道该刷新。
		var rc *project.RevisionConflict
		if errors.As(err, &rc) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": req.Profile, "revision": rev})
}

// ---- Failure reason handler ----

func (s *Server) failureReason(w http.ResponseWriter, r *http.Request) {
	reason, err := s.svc.FailureReason(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reason": reason})
}

// ---- File handlers ----

func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	depth := intQuery(r, "depth", 2)
	entries, err := s.svc.ListFiles(r.PathValue("key"), rel, depth)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) readFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if rel == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 path 参数"))
		return
	}
	content, err := s.svc.ReadFile(r.PathValue("key"), rel)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": content, "path": rel})
}

func (s *Server) writeFile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 path 或 content 字段"))
		return
	}
	if err := s.svc.WriteFile(r.PathValue("key"), req.Path, req.Content); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"written": req.Path})
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if rel == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 path 参数"))
		return
	}
	if err := s.svc.DeleteFile(r.PathValue("key"), rel); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": rel})
}

// ---- 可撤回的文件效果 ----

// listEffects 列出效果栈与重做栈，附带乱序撤回冲突表（conflicts）：撤掉某条会把
// 哪些后写顶掉。冲突表由服务端统一计算——四个客户端各自算一遍就会有四份漂移。
// 可选 ?path= 前缀过滤两个栈（如 src/ 只显示 src/ 下的效果）。
func (s *Server) listEffects(w http.ResponseWriter, r *http.Request) {
	n := intQuery(r, "n", 10)
	pathPrefix := r.URL.Query().Get("path")
	es, err := s.svc.EffectsPath(r.PathValue("key"), n, pathPrefix)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if es == nil {
		es = []effects.Effect{}
	}
	redo, err := s.svc.RedoListPath(r.PathValue("key"), n, pathPrefix)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if redo == nil {
		redo = []effects.Effect{}
	}
	conflicts := effects.Conflicts(es)
	if conflicts == nil {
		conflicts = map[int64][]effects.Conflict{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"effects": es, "redo": redo, "conflicts": conflicts})
}

// exportEffects 下载项目效果归档（zip）。客户端拿字节流写文件。
func (s *Server) exportEffects(w http.ResponseWriter, r *http.Request) {
	data, err := s.svc.ExportEffects(r.PathValue("key"), Version)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=%s-effects.zip", url.PathEscape(r.PathValue("key"))))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// importEffects 从上传的归档导入效果到目标项目。body 是原始 zip 字节；
// ?replace=1 允许覆盖目标项目已有的效果栈（默认拒绝，防误操作）。
func (s *Server) importEffects(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(io.LimitReader(r.Body, archiveMaxBytes))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(data) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("缺少归档内容：请求体应为 zip 字节"))
		return
	}
	replace := r.URL.Query().Get("replace") == "1"
	report, err := s.svc.ImportEffects(r.PathValue("key"), data, replace)
	if err != nil {
		// 目标已有效果记录 → 409（语义正确：导入会覆盖目标数据，要显式 replace）。
		// 归档本身的问题 → 400 + ARCHIVE_INVALID。两者都是"客户端能据此
		// 决定下一步"的结构化错误，不用去猜文案。
		switch {
		case errors.Is(err, effects.ErrTargetNotEmpty):
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": err.Error(),
				"code":  CodeTargetNotEmpty,
			})
		case errors.Is(err, effects.ErrArchiveFormat):
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": err.Error(),
				"code":  CodeArchiveInvalid,
			})
		default:
			writeErr(w, http.StatusBadRequest, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// allEffects 跨项目效果总览：所有项目的最近效果合并在一个列表里（新的在前），
// 每条带 projectName。给 CLI --all 与 MCP 的 Agent 用——"最近改过哪些文件"
// 是跨项目的问题，不该让客户端逐个项目发 N 次请求再自己排序。可选 ?path= 前缀
// 过滤，与单项目端点同一条语义。
func (s *Server) allEffects(w http.ResponseWriter, r *http.Request) {
	n := intQuery(r, "n", 20)
	pathPrefix := r.URL.Query().Get("path")
	es, err := s.svc.AllEffects(n, pathPrefix)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if es == nil {
		es = []service.ProjectEffect{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"effects": es})
}

// revert 撤回一条文件效果。body 可选：{"seq": N, "force": bool}。
// seq=0（或空 body）是 LIFO 撤回栈顶——LIFO 天然无冲突，不受 force 影响；
// N>0 是乱序撤回第 N 条，force=false 且会覆盖后写时回 409 + 冲突详情。
// 返回被撤回的效果、剩余条数与当前重做栈。
func (s *Server) revert(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Seq   int64 `json:"seq"`
		Force bool  `json:"force"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	var (
		e        effects.Effect
		remained int
		err      error
	)
	if req.Seq == 0 {
		e, remained, err = s.svc.RevertLast(r.PathValue("key"))
	} else {
		e, remained, err = s.svc.RevertAt(r.PathValue("key"), req.Seq, req.Force)
	}
	if err != nil {
		var ce *effects.ConflictError
		if errors.As(err, &ce) {
			// 409 Conflict：语义正确——这次撤回与"后写的那条"冲突。
			// 客户端据此提示"先撤 #N"或让用户 force。
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":     ce.Error(),
				"code":      CodeConflict,
				"seq":       ce.Seq,
				"path":      ce.Path,
				"conflicts": ce.Conflicts,
			})
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	redo, _ := s.svc.RedoList(r.PathValue("key"), 0)
	writeJSON(w, http.StatusOK, map[string]any{"reverted": e, "remaining": remained, "redo": redo})
}

// redo 重做最近一次被撤回的效果：对它再次应用正向操作，插回效果栈。
func (s *Server) redo(w http.ResponseWriter, r *http.Request) {
	e, remained, err := s.svc.Redo(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"redoed": e, "remaining": remained})
}

// ---- 打包 ----

func (s *Server) buildProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Target string `json:"target"`
	}
	// 空 body 合法：默认按 jib → package/build 的顺序挑。
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	run, err := s.svc.Build(r.PathValue("key"), req.Target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if r.URL.Query().Get("wait") == "1" {
		run = s.waitRun(run.ProjectID, run.ID)
	}
	writeJSON(w, http.StatusOK, run)
}

// testProject 同步等测试跑完。测试可能几分钟，HTTP 客户端要有足够超时；
// 失败（有断言失败）仍是 200——报告本身就是结果。
func (s *Server) testProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filter string `json:"filter"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	out, err := s.svc.RunTests(r.PathValue("key"), req.Filter)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- 设置 ----

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": s.svc.Settings(),
		"home":     s.svc.Home(),
		"version":  Version,
	})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in config.Settings
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.svc.SaveSettings(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// restartRequired 是诚实的一句话：startTimeout/stopGrace/ringSize 在 Manager
	// 构造时读取，改完要重启 daemon 才生效；toolPaths 则会立刻被下一次探测用上。
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.svc.Settings(), "restartRequired": true})
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.Runs())
}

func (s *Server) prune(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"pruned": s.svc.Prune()})
}

// shutdown 只结束 daemon 自身。被管理的项目进程是独立进程，不随之退出——
// 这正是 daemon 存在的理由，所以这里刻意不做任何 KillTree。
func (s *Server) shutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"bye": true})
	if s.onShutdown != nil {
		go func() {
			time.Sleep(120 * time.Millisecond)
			s.onShutdown()
		}()
	}
}

func intQuery(r *http.Request, key string, def int) int {
	if v := r.URL.Query().Get(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// ---- 机器可读的错误码 ----
//
// 错误一旦跨 HTTP 边界，Go 的哨兵错误类型就丢了：writeErr 只能写 err.Error()
// 这个字符串。客户端之前靠猜中文文案区分"空栈"与"真出错"（改个措辞就悄悄坏掉）。
// 这里给已知哨兵错误配稳定 code，随响应一并返回；旧 daemon 没有 code 字段时，
// 客户端仍按文案兜底，所以这个改动向后兼容。
const (
	CodeEmptyStack     = "EMPTY_STACK"       // 撤回栈为空（effects.ErrEmpty）
	CodeEmptyRedo      = "EMPTY_REDO"        // 重做栈为空（effects.ErrEmptyRedo）
	CodeNotRunning     = "NOT_RUNNING"       // 项目本来没在跑（proc.ErrNotRunning）
	CodeRevision       = "REVISION_CONFLICT" // 项目代数冲突（*project.RevisionConflict）
	CodeConflict       = "EFFECT_CONFLICT"   // 乱序撤回会覆盖后写（*effects.ConflictError）
	CodeOutside        = "OUTSIDE_PROJECT"   // 路径越出项目目录（fsutil.ErrOutsideProject）
	CodeArchiveInvalid = "ARCHIVE_INVALID"   // 归档格式/校验和/版本不支持（effects.ErrArchiveFormat）
	CodeTargetNotEmpty = "TARGET_NOT_EMPTY"  // 导入目标已有效果记录（effects.ErrTargetNotEmpty）
)

// errorCode 把服务端错误映射成机器可读的 code，未知错误返回空串。
func errorCode(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, effects.ErrEmpty):
		return CodeEmptyStack
	case errors.Is(err, effects.ErrEmptyRedo):
		return CodeEmptyRedo
	case errors.Is(err, proc.ErrNotRunning):
		return CodeNotRunning
	case errors.Is(err, fsutil.ErrOutsideProject):
		return CodeOutside
	case errors.Is(err, effects.ErrArchiveFormat):
		return CodeArchiveInvalid
	case errors.Is(err, effects.ErrTargetNotEmpty):
		return CodeTargetNotEmpty
	default:
		var rc *project.RevisionConflict
		if errors.As(err, &rc) {
			return CodeRevision
		}
		var ce *effects.ConflictError
		if errors.As(err, &ce) {
			return CodeConflict
		}
		return ""
	}
}

func writeErr(w http.ResponseWriter, code int, err error) {
	body := map[string]any{"error": err.Error()}
	if ec := errorCode(err); ec != "" {
		body["code"] = ec
	}
	writeJSON(w, code, body)
}

// Version 是唯一版本号来源：/api/health 报它、`runlite version` 打印它，
// build.ps1 也从这里读它来给产物命名，避免"zip 叫 0.1.0、里面的 exe 说自己是 0.0.9"。
const Version = "0.1.0"

// HTTPError 是 daemon 返回非 2xx 时的结构化错误，保留状态码与机器可读 code：
// 客户端需要区分 409（乱序撤回与后写冲突，可提示"先撤新的"）、400 里的空栈
// （EMPTY_STACK / EMPTY_REDO）与 400 里的参数错误。旧 daemon 不返回 code，
// 所以 Code 为空时调用方要按文案兜底。
type HTTPError struct {
	StatusCode int
	Message    string
	Code       string
}

func (e *HTTPError) Error() string { return e.Message }

// IsCode 判断这个 HTTP 错误是不是指定机器可读码；拿不到 code 的旧 daemon
// 由调用方自行按文案兜底。
func (e *HTTPError) IsCode(code string) bool { return e != nil && e.Code == code }

// Client 供 CLI/GUI/MCP 复用。base+path 只来自本机 daemon.json，不接受外部 URL。
type Client struct {
	base  string
	token string
	http  *http.Client
}

func NewClient(info *config.DaemonInfo) *Client {
	return &Client{
		base:  fmt.Sprintf("http://127.0.0.1:%d", info.Port),
		token: info.Token,
		http:  &http.Client{Timeout: 3 * time.Minute},
	}
}

func (c *Client) Do(method, path string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("X-Runlite-Token", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 流式解析：daemon 端本来就 json.NewEncoder(w).Encode 一次写出去，客户端
	// 不需要 io.ReadAll 再 json.Unmarshal 两次全量拷贝；大日志响应时那层多余的
	// []byte 是最显眼的一次性峰值。同时把错误分支留在 ReadAll 上（错误体通常很小，
	// 而且错误消息本身需要完整读出来当字符串给用户）。
	if resp.StatusCode >= 400 {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if err != nil {
			return err
		}
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error != "" {
			return &HTTPError{StatusCode: resp.StatusCode, Message: e.Error, Code: e.Code}
		}
		return &HTTPError{StatusCode: resp.StatusCode,
			Message: fmt.Sprintf("daemon 返回 %s: %s", resp.Status, strings.TrimSpace(string(raw)))}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("解析 daemon 响应失败: %w", err)
	}
	return nil
}

// sendRequest 发出带令牌的请求。归档导出/导入走这里——zip 是原始字节，
// 不能走 Do 的 JSON 编解码路径。
func (c *Client) sendRequest(method, path, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Runlite-Token", c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return c.http.Do(req)
}

// checkStatus 非 2xx 统一解析成 *HTTPError（与 Do 同一条口径，含机器码）。
// archiveMaxBytes 是归档下载的读取上限，与 effects 包的导入预算一致
// （512 MB）；超过这个大小的归档本来就会被导入端拒绝。
const archiveMaxBytes = 512 << 20

func checkStatus(resp *http.Response) error {
	if resp.StatusCode < 400 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil {
		return err
	}
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(raw, &e)
	if e.Error != "" {
		return &HTTPError{StatusCode: resp.StatusCode, Message: e.Error, Code: e.Code}
	}
	return &HTTPError{StatusCode: resp.StatusCode,
		Message: fmt.Sprintf("daemon 返回 %s: %s", resp.Status, strings.TrimSpace(string(raw)))}
}

// GetRaw 下载原始字节（如效果归档 zip）。错误响应仍解析成 HTTPError。
func (c *Client) GetRaw(path string) ([]byte, error) {
	resp, err := c.sendRequest(http.MethodGet, path, "", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(resp.Body, archiveMaxBytes))
}

// PostRaw 上传原始字节（如导入效果归档），响应按 JSON 解析进 out。
func (c *Client) PostRaw(path, contentType string, body []byte, out any) error {
	resp, err := c.sendRequest(http.MethodPost, path, contentType, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("解析 daemon 响应失败: %w", err)
	}
	return nil
}

// ExportEffectsArchive 下载项目效果归档 zip 字节。
// 名字带 Archive 后缀是为了与 daemon 侧的其它 effects 动作区分：这里是"搬字节"，
// 不是"列栈"。MCP 的 export_effects_archive 直接用它。
func (c *Client) ExportEffectsArchive(key string) ([]byte, error) {
	return c.GetRaw("/api/projects/" + url.PathEscape(key) + "/effects/export")
}

// ImportEffectsArchive 上传归档导入效果。replace=true 覆盖目标已有效果栈（默认拒绝）。
func (c *Client) ImportEffectsArchive(key string, data []byte, replace bool) (*effects.ImportReport, error) {
	var out effects.ImportReport
	path := "/api/projects/" + url.PathEscape(key) + "/effects/import"
	if replace {
		path += "?replace=1"
	}
	if err := c.PostRaw(path, "application/zip", data, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Health() error { return c.Do(http.MethodGet, "/api/health", nil, nil) }

func (c *Client) Shutdown() error {
	return c.Do(http.MethodPost, "/api/shutdown", nil, nil)
}

func (c *Client) Projects() ([]ProjectView, error) {
	var out []ProjectView
	return out, c.Do(http.MethodGet, "/api/projects", nil, &out)
}

func (c *Client) Add(req service.AddRequest) (ProjectView, error) {
	var out ProjectView
	return out, c.Do(http.MethodPost, "/api/projects", req, &out)
}

func (c *Client) Remove(key string) error {
	return c.Do(http.MethodDelete, "/api/projects/"+url.PathEscape(key), nil, nil)
}

// Refresh 让 daemon 重新识别项目（模块列表、profile、jib 配置、JDK 要求）。
func (c *Client) Refresh(key string) (ProjectView, error) {
	var out ProjectView
	return out, c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/refresh", nil, &out)
}

func (c *Client) Start(key string, req service.StartRequest, wait bool) (*proc.Run, error) {
	var out proc.Run
	path := "/api/projects/" + url.PathEscape(key) + "/start"
	if wait {
		path += "?wait=1"
	}
	return &out, c.Do(http.MethodPost, path, req, &out)
}

func (c *Client) Stop(key string, force bool) (*proc.Run, error) {
	path := "/api/projects/" + url.PathEscape(key) + "/stop"
	if force {
		path += "?force=1"
	}
	var out proc.Run
	return &out, c.Do(http.MethodPost, path, nil, &out)
}

func (c *Client) Project(key string) (ProjectView, error) {
	var out ProjectView
	return out, c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key), nil, &out)
}

type LogsResponse struct {
	Run   *proc.Run   `json:"run"`
	Lines []logs.Line `json:"lines"`
}

func (c *Client) Logs(key string, n, since int, grep string) (*LogsResponse, error) {
	q := url.Values{}
	q.Set("n", strconv.Itoa(n))
	q.Set("since", strconv.Itoa(since))
	if grep != "" {
		q.Set("grep", grep)
	}
	var out LogsResponse
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/logs?"+q.Encode(), nil, &out)
	return &out, err
}

func (c *Client) Doctor() (*env.Report, error) {
	var out env.Report
	return &out, c.Do(http.MethodGet, "/api/doctor", nil, &out)
}

// ---- Git client methods ----

func (c *Client) GitStatus(key string) (*git.Status, error) {
	var out git.Status
	return &out, c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/status", nil, &out)
}

func (c *Client) GitBranches(key string) ([]string, error) {
	var out struct {
		Branches []string `json:"branches"`
	}
	if err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/branches", nil, &out); err != nil {
		return nil, err
	}
	return out.Branches, nil
}

func (c *Client) GitCheckout(key, branch string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/checkout",
		map[string]string{"branch": branch}, nil)
}

// ---- IDEA 风格 Git 客户端方法 ----

// GitWorkspace 拉 Git 工具窗口的完整状态（分支/upstream/ahead/behind/改动分组）。
func (c *Client) GitWorkspace(key string) (*git.Workspace, error) {
	var out git.Workspace
	return &out, c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/workspace", nil, &out)
}

// GitStage 把路径加入暂存区；paths 为空表示全部加入。
func (c *Client) GitStage(key string, paths []string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/stage",
		map[string]any{"paths": paths}, nil)
}

// GitUnstage 把路径移出暂存区。
func (c *Client) GitUnstage(key string, paths []string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/unstage",
		map[string]any{"paths": paths}, nil)
}

// GitDiscard 回滚工作区改动。
func (c *Client) GitDiscard(key string, paths []string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/discard",
		map[string]any{"paths": paths}, nil)
}

// GitCommit 提交暂存区。
func (c *Client) GitCommit(key, message string, amend bool) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/commit",
		map[string]any{"message": message, "amend": amend}, nil)
}

// GitPush 推送当前分支。
func (c *Client) GitPush(key string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/push", nil, nil)
}

// GitPull 更新当前分支（strategy="rebase" 走变基）。
func (c *Client) GitPull(key, strategy string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/pull",
		map[string]any{"strategy": strategy}, nil)
}

// GitFetch 拉取远端引用。
func (c *Client) GitFetch(key string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/fetch", nil, nil)
}

// GitDiff 取差异文本；path 为空看全部，staged 看暂存区。
func (c *Client) GitDiff(key, path string, staged bool) (string, error) {
	q := url.Values{}
	if path != "" {
		q.Set("path", path)
	}
	if staged {
		q.Set("staged", "1")
	}
	var out struct {
		Diff string `json:"diff"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/diff?"+q.Encode(), nil, &out)
	return out.Diff, err
}

// GitLog 取提交历史。
func (c *Client) GitLog(key string, n int) ([]git.CommitEntry, error) {
	q := url.Values{}
	q.Set("n", strconv.Itoa(n))
	var out struct {
		Commits []git.CommitEntry `json:"commits"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/log?"+q.Encode(), nil, &out)
	return out.Commits, err
}

// GitStashes 列贮藏。
func (c *Client) GitStashes(key string) ([]git.StashEntry, error) {
	var out struct {
		Stashes []git.StashEntry `json:"stashes"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/stash", nil, &out)
	return out.Stashes, err
}

// GitStash 对贮藏做动作：action 为空/push 新建，apply/pop/drop 操作指定 ref。
func (c *Client) GitStash(key, action, ref, message string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/stash",
		map[string]any{"action": action, "ref": ref, "message": message}, nil)
}

// GitCreateBranch 新建并切换到新分支。
func (c *Client) GitCreateBranch(key, name, startPoint string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/branch",
		map[string]any{"name": name, "startPoint": startPoint}, nil)
}

// GitDeleteBranch 删除本地分支。
func (c *Client) GitDeleteBranch(key, name string, force bool) error {
	q := url.Values{}
	q.Set("name", name)
	if force {
		q.Set("force", "1")
	}
	return c.Do(http.MethodDelete, "/api/projects/"+url.PathEscape(key)+"/git/branch?"+q.Encode(), nil, nil)
}

// GitMerge 把另一个分支合并进当前分支。
func (c *Client) GitMerge(key, branch string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/merge",
		map[string]string{"branch": branch}, nil)
}

// GitPushWith 推送；force 走 --force-with-lease，tags 连带推送标签。
func (c *Client) GitPushWith(key string, force, tags bool) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/push",
		map[string]any{"force": force, "tags": tags}, nil)
}

// GitRebase 把当前分支变基到 onto。
func (c *Client) GitRebase(key, onto string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/rebase",
		map[string]string{"onto": onto}, nil)
}

// GitAbort 中止进行中的合并/变基/拣选/回退；operation 为空时由 daemon 判断。
func (c *Client) GitAbort(key, operation string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/abort",
		map[string]string{"operation": operation}, nil)
}

// GitCherryPick 把若干提交拣选到当前分支。
func (c *Client) GitCherryPick(key string, commits []string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/cherry-pick",
		map[string]any{"commits": commits}, nil)
}

// GitRevert 生成一条反向提交。
func (c *Client) GitRevert(key, commit string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/revert",
		map[string]string{"commit": commit}, nil)
}

// GitReset 把当前分支重置到 revision（mode: soft/mixed/hard）。
func (c *Client) GitReset(key, revision, mode string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/reset",
		map[string]string{"revision": revision, "mode": mode}, nil)
}

// GitRenameBranch 重命名分支。
func (c *Client) GitRenameBranch(key, oldName, newName string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/rename-branch",
		map[string]string{"old": oldName, "new": newName}, nil)
}

// GitCheckoutRevision 以游离 HEAD 切到某个提交。
func (c *Client) GitCheckoutRevision(key, revision string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/checkout-revision",
		map[string]string{"revision": revision}, nil)
}

// GitCheckoutRemote 检出远端分支并建立本地跟踪分支。
func (c *Client) GitCheckoutRemote(key, remoteBranch string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/checkout-remote",
		map[string]string{"remote": remoteBranch}, nil)
}

// GitRemoteBranches 列出远端分支。
func (c *Client) GitRemoteBranches(key string) ([]string, error) {
	var out struct {
		Branches []string `json:"branches"`
	}
	if err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/remote-branches", nil, &out); err != nil {
		return nil, err
	}
	return out.Branches, nil
}

// GitTags 列标签。
func (c *Client) GitTags(key string) ([]git.TagEntry, error) {
	var out struct {
		Tags []git.TagEntry `json:"tags"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/tags", nil, &out)
	return out.Tags, err
}

// GitCreateTag 新建标签。
func (c *Client) GitCreateTag(key, name, message, revision string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/tag",
		map[string]any{"name": name, "message": message, "revision": revision}, nil)
}

// GitDeleteTag 删除本地标签。
func (c *Client) GitDeleteTag(key, name string) error {
	q := url.Values{}
	q.Set("name", name)
	return c.Do(http.MethodDelete, "/api/projects/"+url.PathEscape(key)+"/git/tag?"+q.Encode(), nil, nil)
}

// GitPushTag 推送标签（name 为空 = 推送全部）。
func (c *Client) GitPushTag(key, name, remote string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/tag/push",
		map[string]any{"name": name, "remote": remote, "all": name == ""}, nil)
}

// GitRemotes 列远端。
func (c *Client) GitRemotes(key string) ([]git.RemoteEntry, error) {
	var out struct {
		Remotes []git.RemoteEntry `json:"remotes"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/remotes", nil, &out)
	return out.Remotes, err
}

// GitAddRemote 添加远端。
func (c *Client) GitAddRemote(key, name, remoteURL string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/remotes",
		map[string]string{"name": name, "url": remoteURL}, nil)
}

// GitRemoveRemote 删除远端配置。
func (c *Client) GitRemoveRemote(key, name string) error {
	q := url.Values{}
	q.Set("name", name)
	return c.Do(http.MethodDelete, "/api/projects/"+url.PathEscape(key)+"/git/remotes?"+q.Encode(), nil, nil)
}

// GitBlame 逐行追溯文件（IDEA 的 Annotate）。
func (c *Client) GitBlame(key, path string) (*git.BlameResult, error) {
	q := url.Values{}
	q.Set("path", path)
	var out git.BlameResult
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/blame?"+q.Encode(), nil, &out)
	return &out, err
}

// GitCommitDetail 读一次提交的元信息与改动文件列表。
func (c *Client) GitCommitDetail(key, hash string) (*git.CommitDetail, error) {
	q := url.Values{}
	q.Set("hash", hash)
	var out git.CommitDetail
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/commit?"+q.Encode(), nil, &out)
	return &out, err
}

// GitCommitDiff 取一次提交的 diff；path 非空只看该文件。
func (c *Client) GitCommitDiff(key, hash, path string) (string, error) {
	q := url.Values{}
	q.Set("hash", hash)
	if path != "" {
		q.Set("path", path)
	}
	var out struct {
		Diff string `json:"diff"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/commit/diff?"+q.Encode(), nil, &out)
	return out.Diff, err
}

// GitFileLog 取单个文件的历史提交。
func (c *Client) GitFileLog(key, path string, n int) ([]git.CommitEntry, error) {
	q := url.Values{}
	q.Set("path", path)
	q.Set("n", strconv.Itoa(n))
	var out struct {
		Commits []git.CommitEntry `json:"commits"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/file-log?"+q.Encode(), nil, &out)
	return out.Commits, err
}

// GitCompare 比较两个版本；to 为空 = 和 working tree 比。
func (c *Client) GitCompare(key, from, to, path string) (string, error) {
	q := url.Values{}
	q.Set("from", from)
	if to != "" {
		q.Set("to", to)
	}
	if path != "" {
		q.Set("path", path)
	}
	var out struct {
		Diff string `json:"diff"`
	}
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/git/compare?"+q.Encode(), nil, &out)
	return out.Diff, err
}

// GitResolve 按 ours / theirs 解决冲突文件并标记为已解决。
func (c *Client) GitResolve(key string, paths []string, side string) error {
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/git/resolve",
		map[string]any{"paths": paths, "side": side}, nil)
}

// ---- Profile client methods ----

type ProfilesResponse struct {
	Profiles       []string `json:"profiles"`
	DefaultProfile string   `json:"default"`
}

func (c *Client) Profiles(key string) (*ProfilesResponse, error) {
	var out ProfilesResponse
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/profiles", nil, &out)
	return &out, err
}

// SetProfile 把项目 profile 改掉。传了 expected 就带上乐观并发代数：
// 服务端若已前进会返回 409，调用方应刷新视图后重试，而不是直接再写。
func (c *Client) SetProfile(key, profile string, expected ...uint64) error {
	body := map[string]any{"profile": profile}
	if len(expected) > 0 {
		body["expectedRevision"] = expected[0]
	}
	return c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/profile", body, nil)
}

// ---- Failure reason client method ----

func (c *Client) FailureReason(key string) (string, error) {
	var out struct {
		Reason string `json:"reason"`
	}
	if err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/failure", nil, &out); err != nil {
		return "", err
	}
	return out.Reason, nil
}

// ---- File client methods ----

func (c *Client) ListFiles(key, rel string, depth int) ([]*fsutil.Entry, error) {
	q := url.Values{}
	if rel != "" {
		q.Set("path", rel)
	}
	q.Set("depth", strconv.Itoa(depth))
	var out struct {
		Entries []*fsutil.Entry `json:"entries"`
	}
	if err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/files?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Entries, nil
}

func (c *Client) ReadFile(key, rel string) (string, error) {
	q := url.Values{}
	q.Set("path", rel)
	var out struct {
		Content string `json:"content"`
	}
	if err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/file?"+q.Encode(), nil, &out); err != nil {
		return "", err
	}
	return out.Content, nil
}

func (c *Client) WriteFile(key, rel, content string) error {
	return c.Do(http.MethodPut, "/api/projects/"+url.PathEscape(key)+"/file",
		map[string]string{"path": rel, "content": content}, nil)
}

func (c *Client) DeleteFile(key, rel string) error {
	q := url.Values{}
	q.Set("path", rel)
	return c.Do(http.MethodDelete, "/api/projects/"+url.PathEscape(key)+"/file?"+q.Encode(), nil, nil)
}

// ---- Effects client methods ----

type RevertResponse struct {
	Reverted  effects.Effect   `json:"reverted"`
	Remaining int              `json:"remaining"`
	Redo      []effects.Effect `json:"redo,omitempty"`
}

type RedoResponse struct {
	Redoed    effects.Effect `json:"redoed"`
	Remaining int            `json:"remaining"`
}

type EffectsResponse struct {
	Effects []effects.Effect `json:"effects"`
	Redo    []effects.Effect `json:"redo"`
	// Conflicts 是乱序撤回冲突表：键是效果编号，值是撤掉它会被顶掉的后写效果。
	// 服务端统一计算（effects.Conflicts），客户端只消费。
	Conflicts map[int64][]effects.Conflict `json:"conflicts"`
}

func (c *Client) Effects(key string, limit int) (*EffectsResponse, error) {
	return c.effectsQ(key, limit, "")
}

// EffectsPath 与 Effects 同形，但按路径前缀过滤两个栈（如 "src/"）。
func (c *Client) EffectsPath(key string, limit int, path string) (*EffectsResponse, error) {
	return c.effectsQ(key, limit, path)
}

func (c *Client) effectsQ(key string, limit int, path string) (*EffectsResponse, error) {
	q := url.Values{}
	q.Set("n", strconv.Itoa(limit))
	if path != "" {
		q.Set("path", path)
	}
	var out EffectsResponse
	err := c.Do(http.MethodGet, "/api/projects/"+url.PathEscape(key)+"/effects?"+q.Encode(), nil, &out)
	return &out, err
}

// AllEffect 是跨项目总览里的一条（服务端 service.ProjectEffect 的镜像）。
type AllEffect struct {
	effects.Effect
	ProjectName string `json:"projectName"`
}

type AllEffectsResponse struct {
	Effects []AllEffect `json:"effects"`
}

// AllEffects 拉跨项目效果总览（GET /api/effects），新的在前；path 为路径前缀过滤。
func (c *Client) AllEffects(limit int, path string) (*AllEffectsResponse, error) {
	q := url.Values{}
	q.Set("n", strconv.Itoa(limit))
	if path != "" {
		q.Set("path", path)
	}
	var out AllEffectsResponse
	err := c.Do(http.MethodGet, "/api/effects?"+q.Encode(), nil, &out)
	return &out, err
}

// Revert 撤回一条效果。seq=0 是 LIFO 撤回栈顶（不受 force 影响）；seq>0 是乱序
// 撤回第 seq 条，默认 force=false——会覆盖后写时返回 *HTTPError{StatusCode:409}。
func (c *Client) Revert(key string, seq int64) (*RevertResponse, error) {
	return c.RevertForce(key, seq, false)
}

// RevertForce 是 Revert 的显式版本：force=true 跳过冲突检查，用于"我知道后果，
// 就是要撤"。CLI 的 --force、TUI 的二次确认、MCP 的 force 参数都走它。
func (c *Client) RevertForce(key string, seq int64, force bool) (*RevertResponse, error) {
	var out RevertResponse
	err := c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/revert",
		map[string]any{"seq": seq, "force": force}, &out)
	return &out, err
}

// RevertLast 是 LIFO 撤回（seq=0）的便捷封装，GUI 的"撤回"按钮用它。
func (c *Client) RevertLast(key string) (*RevertResponse, error) {
	return c.Revert(key, 0)
}

// Redo 重做最近一次被撤回的效果。
func (c *Client) Redo(key string) (*RedoResponse, error) {
	var out RedoResponse
	err := c.Do(http.MethodPost, "/api/projects/"+url.PathEscape(key)+"/redo", nil, &out)
	return &out, err
}

// ---- Build client method ----

func (c *Client) Build(key, target string, wait bool) (*proc.Run, error) {
	var out proc.Run
	var body any
	if target != "" {
		body = map[string]string{"target": target}
	}
	path := "/api/projects/" + url.PathEscape(key) + "/build"
	if wait {
		path += "?wait=1"
	}
	return &out, c.Do(http.MethodPost, path, body, &out)
}

// ---- Settings client methods ----

type SettingsResponse struct {
	Settings config.Settings `json:"settings"`
	Home     string          `json:"home"`
	Version  string          `json:"version"`
}

func (c *Client) Settings() (*SettingsResponse, error) {
	var out SettingsResponse
	return &out, c.Do(http.MethodGet, "/api/settings", nil, &out)
}

// SaveSettings 返回 restartRequired：startTimeout/stopGrace/ringSize 这类
// 只有 daemon 重启才生效的项，GUI 要如实提示，不能装作已生效。
func (c *Client) SaveSettings(s *config.Settings) (bool, error) {
	var out struct {
		RestartRequired bool `json:"restartRequired"`
	}
	err := c.Do(http.MethodPut, "/api/settings", s, &out)
	return out.RestartRequired, err
}
