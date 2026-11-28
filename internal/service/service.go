// Package service 把注册表、检测、启停引擎粘成一个可被 HTTP/CLI/MCP 共用的门面。
package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"runlite/internal/config"
	"runlite/internal/detect"
	"runlite/internal/effects"
	"runlite/internal/env"
	"runlite/internal/fsutil"
	"runlite/internal/git"
	"runlite/internal/ide"
	"runlite/internal/logs"
	"runlite/internal/netx"
	"runlite/internal/proc"
	"runlite/internal/project"
)

type Service struct {
	paths *config.Paths
	reg   *project.Registry
	mgr   *proc.Manager
	set   *config.Settings

	mu       sync.Mutex
	report   *env.Report
	reportAt time.Time

	setMu    sync.Mutex // 保护 set：GUI 改配置与日志/轮询读配置可能并发
	gitCache *git.Cache

	// effects 是文件编辑的可撤回日志（论文 §3.1 的 accumulator），
	// fileMu 让同一进程里的写/删/撤回串行，保证效果栈与磁盘状态同序。
	effects *effects.Log
	fileMu  sync.Mutex

	// IDE 应用层：Spring 语义快照 + 变更列表。快照自己按文件签名失效，
	// 变更列表持久化在 daemon 主目录（不写用户仓库）。
	ide         *ide.Engine
	changelists *ide.ChangelistStore

	// java 是每个工程一个的 jdtls 会话（懒启动）。索引缓存写在主目录 lsp/ 下，
	// 不碰用户仓库。
	java *javaServers

	// debug 是每个工程最多一个的 JDWP 会话（attach 才有）。
	debugMu sync.Mutex
	debug   map[string]*debugSession
}

func New(paths *config.Paths) (*Service, error) {
	if err := paths.Ensure(); err != nil {
		return nil, err
	}
	set, err := config.LoadSettings(paths.Settings)
	if err != nil {
		return nil, err
	}
	reg, err := project.LoadRegistry(paths.Projects)
	if err != nil {
		return nil, err
	}
	s := &Service{paths: paths, reg: reg, set: set, gitCache: git.NewCache(2 * time.Second),
		effects:     effects.New(paths.Effects),
		ide:         ide.NewEngine(),
		changelists: ide.NewChangelistStore(paths.Home)}
	s.debug = map[string]*debugSession{}
	s.java = newJavaServers(paths.Home, func() map[string]string {
		s.setMu.Lock()
		defer s.setMu.Unlock()
		out := make(map[string]string, len(s.set.JdkPaths))
		for k, v := range s.set.JdkPaths {
			out[k] = v
		}
		return out
	})
	s.mgr = proc.NewManager(proc.Options{
		RunsDir:        paths.Runs,
		RingSize:       set.RingSize,
		StartTimeout:   duration(set.StartTimeout, 120*time.Second),
		DefaultGrace:   duration(set.StopGrace, 15*time.Second),
		ReportProvider: func() *env.Report { return s.Report() },
	})
	return s, nil
}

func duration(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return def
}

func (s *Service) Close() {
	s.java.closeAll()
	s.closeDebug()
	s.mgr.Close()
}

func (s *Service) Report() *env.Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.report == nil || time.Since(s.reportAt) > 5*time.Minute {
		s.setMu.Lock()
		jdkPaths := s.set.JdkPaths
		s.setMu.Unlock()
		s.report = env.Detect(jdkPaths)
		s.reportAt = time.Now()
	}
	return s.report
}

func (s *Service) InvalidateReport() {
	s.mu.Lock()
	s.report = nil
	s.mu.Unlock()
}

func (s *Service) Projects() []*project.Project { return s.reg.Snapshot() }

func (s *Service) Resolve(key string) (*project.Project, error) { return s.reg.Resolve(key) }

type AddRequest struct {
	Dir     string
	Name    string
	Cmd     string // 指定则按 exec 类型注册，绕过自动检测
	Profile string
	Port    int
}

func (s *Service) Add(req AddRequest) (*project.Project, error) {
	// daemon 的 cwd 是 ~/.runlite，相对路径在这里已经失去意义，必须由客户端先展开
	if !filepath.IsAbs(req.Dir) {
		return nil, fmt.Errorf("目录必须是绝对路径（收到 %q）", req.Dir)
	}
	dir, err := project.NormalizeDir(req.Dir)
	if err != nil {
		return nil, err
	}
	var p *project.Project
	if req.Cmd != "" {
		p = &project.Project{
			Name: firstNonEmpty(req.Name, filepath.Base(dir)),
			Dir:  filepath.ToSlash(dir),
			Kind: project.KindExec,
			Configs: []project.LaunchConfig{{
				ID: "exec", Label: req.Cmd, Task: req.Cmd, Port: req.Port, Profile: req.Profile,
			}},
			Active: "exec",
			Notes:  []string{"手工指定的命令行项目，未做自动检测"},
		}
	} else {
		res, err := detect.Detect(dir)
		if err != nil {
			return nil, err
		}
		p = res.Project
		if req.Name != "" {
			p.Name = req.Name
		}
		if req.Port > 0 {
			for i := range p.Configs {
				p.Configs[i].Port = req.Port
			}
		}
		if req.Profile != "" {
			for i := range p.Configs {
				p.Configs[i].Profile = req.Profile
			}
		}
	}
	p.ID = project.IDFor(dir)
	p.AddedAt = time.Now()
	if err := s.reg.Put(p); err != nil {
		return nil, err
	}
	// 返回注册表里真正存下来的那份（带代数），别把刚构造的裸对象交出去。
	return s.reg.Resolve(p.ID)
}

// ReDetect 重新识别一个已注册的项目并合并结果：模块列表、profile、jib 配置、
// JDK 要求这些是"从磁盘读出来的事实"，老注册表里没有（升级前的记录）；
// 用户自己保存的端口/profile/名称不能被一次重新检测覆盖。
//
// 只对自动识别的 maven/gradle/jar/node 生效：exec 项目是用户手写的命令行，
// 重新检测只会把它换成别的东西，必须拒绝。
func (s *Service) ReDetect(key string) (*project.Project, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	// 服务还在跑的时候替换它的启动配置，等于让运行中的进程失去自己的定义。
	// 论文里的 L-Unload 守卫（provider 先等依赖方退出）在单个项目上的对应：
	// 先停，再重新识别。
	if r, ok := s.mgr.Get(p.ID); ok && r.State.Active() {
		return nil, fmt.Errorf("%s 正在运行（%s），先 runlite stop %s 再重新检测", p.Name, r.State, p.Name)
	}
	if p.Kind == project.KindExec {
		return nil, fmt.Errorf("%s 是手工命令行项目（exec），没有可重新检测的内容", p.Name)
	}
	res, err := detect.Detect(filepath.FromSlash(p.Dir))
	if err != nil {
		return nil, err
	}
	np := res.Project
	np.ID = p.ID
	np.AddedAt = p.AddedAt
	if p.Name != "" {
		np.Name = p.Name
	}
	// 按配置 id 合并：老记录里的 Profile/Port 是用户改过的，不能丢。
	for i := range np.Configs {
		for _, old := range p.Configs {
			if old.ID != np.Configs[i].ID {
				continue
			}
			if old.Profile != "" {
				np.Configs[i].Profile = old.Profile
			}
			if old.Port != 0 {
				np.Configs[i].Port = old.Port
			}
		}
	}
	if p.Active != "" {
		for _, c := range np.Configs {
			if c.ID == p.Active {
				np.Active = p.Active
				break
			}
		}
	}
	if err := s.reg.Put(np); err != nil {
		return nil, err
	}
	// 返回注册表里那份（代数已 +1），保证调用方拿到的是当前视图。
	return s.reg.Resolve(np.ID)
}

func (s *Service) Remove(key string) error {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return err
	}
	if r, ok := s.mgr.Get(p.ID); ok && r.State.Active() {
		return fmt.Errorf("项目 %s 正在运行，先 runlite stop %s 再移除", p.Name, p.Name)
	}
	if _, err := s.reg.Remove(p.ID); err != nil {
		return err
	}
	// 注销项目等于卸载这个组件：它的逆操作累积器（效果栈 + 重做栈 + 备份）
	// 也一起收走，否则 ~/.runlite/effects 会留下永远没人能撤回的孤儿。
	_ = os.Remove(filepath.Join(s.paths.Effects, p.ID+".json"))
	_ = os.Remove(filepath.Join(s.paths.Effects, p.ID+".redo.json"))
	_ = os.RemoveAll(filepath.Join(s.paths.Effects, p.ID))
	s.mgr.Remove(p.ID)
	return nil
}

type StartRequest struct {
	Key    string
	Config string
	Args   []string
}

func (s *Service) Start(req StartRequest) (*proc.Run, error) {
	p, err := s.reg.Resolve(req.Key)
	if err != nil {
		return nil, err
	}
	cfg, err := pickConfig(p, req.Config)
	if err != nil {
		return nil, err
	}
	if cfg.Port > 0 && netx.PortBusy(cfg.Port) {
		owners := netx.PIDsOnPort(cfg.Port)
		return nil, fmt.Errorf("端口 %d 已被 PID %v 占用；先停掉占用者，或改配置里的 port（runlite 不会自动换端口，Spring Boot 依赖固定端口调前端）", cfg.Port, owners)
	}
	return s.mgr.Start(proc.StartSpec{Project: p, Config: cfg, Args: req.Args})
}

func pickConfig(p *project.Project, id string) (*project.LaunchConfig, error) {
	if id == "" {
		return p.ActiveConfig()
	}
	return p.Config(id)
}

func (s *Service) Stop(key string, force bool) (*proc.Run, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	r, err := s.mgr.Stop(p.ID, force)
	if !errors.Is(err, proc.ErrNotRunning) {
		return r, err
	}
	// "没在跑"不当失败：stop 在脚本里的语义是"确保停下来"，重复执行应该成功并说清
	// 这次没做事。本机实测连按两次 stop 第二次 rc=1，看起来像上一条命令出了错。
	return s.stoppedRecord(p), nil
}

// stoppedRecord 造一条"本来就没在运行"的说明：有历史就带上上一次的结局，没有就直说没记录。
func (s *Service) stoppedRecord(p *project.Project) *proc.Run {
	if last, ok := s.mgr.Latest(p.ID); ok {
		last.NoOp = true
		last.Reason = "本来就没有在运行（" + lastSummary(last) + "）"
		return last
	}
	return &proc.Run{RunInfo: proc.RunInfo{ProjectID: p.ID, Name: p.Name,
		State: proc.StateStopped, NoOp: true, Reason: "本来就没有在运行（没有运行记录）"}}
}

func lastSummary(r *proc.Run) string {
	if r.EndedAt.IsZero() {
		return "上次记录 " + string(r.State)
	}
	return fmt.Sprintf("上次 %s，%s 结束，运行 %s",
		r.State, r.EndedAt.Local().Format("15:04:05"), r.Uptime().Round(time.Second))
}

func (s *Service) Restart(req StartRequest) (*proc.Run, error) {
	p, err := s.reg.Resolve(req.Key)
	if err != nil {
		return nil, err
	}
	cfg, err := pickConfig(p, req.Config)
	if err != nil {
		return nil, err
	}
	return s.mgr.Restart(proc.StartSpec{Project: p, Config: cfg, Args: req.Args})
}

func (s *Service) Status(key string) (*project.Project, *proc.Run, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, nil, err
	}
	r, _ := s.mgr.Get(p.ID)
	return p, r, nil
}

// RunByID 供 API 组装视图时使用（调用方已经拿到项目 ID，不必再解析名称）。
func (s *Service) RunByID(projectID string) (*proc.Run, bool) { return s.mgr.Get(projectID) }

// LastRun 是该项目最近一次运行，包含已经结束的。
func (s *Service) LastRun(projectID string) (*proc.Run, bool) { return s.mgr.Latest(projectID) }

func (s *Service) Runs() []*proc.Run { return s.mgr.List() }

func (s *Service) Prune() int { return s.mgr.Prune() }

// Reclaim 在 daemon 启动时接管上一次遗留、仍在运行的项目进程。
func (s *Service) Reclaim() (int, int) { return s.mgr.Reclaim() }

// Logs 返回某项目最近一次运行的日志尾部；grep 为可选的正则过滤。
func (s *Service) Logs(key string, n int, since int, grep string) (*proc.Run, []logs.Line, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, nil, err
	}
	r, ok := s.mgr.Get(p.ID)
	if !ok {
		r, ok = s.mgr.Latest(p.ID)
	}
	if !ok {
		return nil, nil, fmt.Errorf("项目 %s 还没有运行记录", p.Name)
	}
	var out []logs.Line
	if lg, ok := s.mgr.Logs(r.ID); ok {
		out = lg.Tail(n, since)
	} else if r.LogPath != "" {
		// daemon 重启后内存里没有这次运行的日志了，但文件一直都在：
		// 看日志是这产品最主要用途，不能让用户自己去翻 runs 目录。
		fromFile, err := logs.ReadFile(r.LogPath, n, since)
		if err != nil {
			return r, nil, fmt.Errorf("读日志文件 %s 失败: %w", r.LogPath, err)
		}
		out = fromFile
	}
	if grep != "" {
		re, err := regexp.Compile(grep)
		if err != nil {
			return r, nil, fmt.Errorf("grep 不是合法正则: %w", err)
		}
		var filtered []logs.Line
		for _, ln := range out {
			if re.MatchString(ln.Text) {
				filtered = append(filtered, ln)
			}
		}
		out = filtered
	}
	return r, logs.WithLevels(out), nil
}

func (s *Service) CodeAction(key, uri string, only []string) ([]any, error) {
	return []any{}, nil
}

func (s *Service) LogPath(key string) (string, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return "", err
	}
	r, ok := s.mgr.Get(p.ID)
	if !ok {
		return "", fmt.Errorf("项目 %s 当前没有运行中的实例", p.Name)
	}
	return filepath.ToSlash(r.LogPath), nil
}

func (s *Service) Paths() *config.Paths { return s.paths }

func (s *Service) Executable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}

// Home 是本 daemon 的存放目录。写进 /api/health 是为了让客户端在"端口被同行占了"时
// 能说清那是哪一个主目录的 daemon，而不是让人对着 15 秒超时发现场猜。
func (s *Service) Home() string { return s.paths.Home }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---- Git 集成（jrunner GitInfo 的 Go 移植）----

// GitStatus 返回项目的 git 工作区状态（分支、是否有未提交改动）。
func (s *Service) GitStatus(key string) (*git.Status, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	return s.gitCache.Get(p.Dir, false)
}

// GitBranches 列出项目的本地分支。
func (s *Service) GitBranches(key string) ([]string, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	root, ok := git.RepoRoot(p.Dir)
	if !ok {
		return nil, fmt.Errorf("目录 %s 不是 git 仓库", p.Dir)
	}
	return git.LocalBranches(root), nil
}

// GitCheckout 切换分支。切换成功后重新检测项目（不同分支的模块/profile 可能不同）。
func (s *Service) GitCheckout(key, branch string) error {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return err
	}
	if err := git.Checkout(p.Dir, branch); err != nil {
		return err
	}
	s.gitCache.Invalidate(p.Dir)
	return nil
}

// ---- IDEA 风格 Git 工作流 ----
//
// 下面这些方法都是"一个动作 = 一条 git 命令"，门面只负责解析项目路径、
// 在成功之后让状态缓存失效。git 的原始报错原样往上传，客户端直接展示。

// gitDirOf 解析项目并返回它的目录。
func (s *Service) gitDirOf(key string) (string, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return "", err
	}
	return filepath.FromSlash(p.Dir), nil
}

// GitWorkspace 返回 Git 工具窗口需要的全部状态：分支、upstream、ahead/behind、
// 以及分组的已暂存/未暂存改动。这是 IDEA 的 Local Changes 标签页。
func (s *Service) GitWorkspace(key string) (*git.Workspace, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.Changes(dir)
}

// GitStage 把路径加入暂存区；paths 为空表示全部加入。
func (s *Service) GitStage(key string, paths []string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Stage(dir, paths); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitUnstage 把路径移出暂存区。
func (s *Service) GitUnstage(key string, paths []string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Unstage(dir, paths); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitDiscard 回滚工作区改动（IDEA 的 Rollback）。
func (s *Service) GitDiscard(key string, paths []string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Discard(dir, paths); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitCommit 提交暂存区。
func (s *Service) GitCommit(key, message string, amend bool) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Commit(dir, message, amend); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitPush 推送当前分支。
func (s *Service) GitPush(key string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Push(dir); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitPull 更新当前分支；strategy="rebase" 走变基。
func (s *Service) GitPull(key, strategy string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Pull(dir, strategy); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitFetch 拉取远端引用。
func (s *Service) GitFetch(key string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Fetch(dir); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitDiff 返回差异文本；path 为空看全部，staged 看暂存区。
func (s *Service) GitDiff(key, path string, staged bool) (string, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return "", err
	}
	return git.Diff(dir, path, staged)
}

// GitLog 返回提交历史。
func (s *Service) GitLog(key string, limit int) ([]git.CommitEntry, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.Log(dir, limit)
}

// GitStashes 列出贮藏。
func (s *Service) GitStashes(key string) ([]git.StashEntry, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.Stashes(dir)
}

// GitStash 贮藏当前改动；action 为空则新建。
func (s *Service) GitStash(key, action, ref, message string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	var err2 error
	switch action {
	case "", "push":
		err2 = git.Stash(dir, message)
	case "apply":
		err2 = git.StashApply(dir, ref)
	case "pop":
		err2 = git.StashPop(dir, ref)
	case "drop":
		err2 = git.StashDrop(dir, ref)
	default:
		return fmt.Errorf("未知的 stash 动作 %q（可用 push/apply/pop/drop）", action)
	}
	if err2 != nil {
		return err2
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitCreateBranch 新建并切换到新分支。
func (s *Service) GitCreateBranch(key, name, startPoint string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.CreateBranch(dir, name, startPoint); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitDeleteBranch 删除本地分支。
func (s *Service) GitDeleteBranch(key, name string, force bool) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.DeleteBranch(dir, name, force); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitMerge 把另一个分支合并进当前分支。
func (s *Service) GitMerge(key, branch string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Merge(dir, branch); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitRenameBranch 重命名分支（old 为空 = 当前分支）。
func (s *Service) GitRenameBranch(key, old, new string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.RenameBranch(dir, old, new); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitRebase 把当前分支变基到 onto 上。
func (s *Service) GitRebase(key, onto string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Rebase(dir, onto); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitOperation 返回进行中的多步操作（merge/rebase/cherry-pick/revert）。
func (s *Service) GitOperation(key string) (string, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return "", err
	}
	return git.Operation(dir), nil
}

// GitAbort 中止进行中的合并 / 变基 / 拣选 / 回退；operation 为空时自动判断。
func (s *Service) GitAbort(key, operation string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Abort(dir, operation); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitCherryPick 把若干提交拣选到当前分支。
func (s *Service) GitCherryPick(key string, commits []string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.CherryPick(dir, commits); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitRevert 生成一条反向提交。
func (s *Service) GitRevert(key, commit string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.RevertCommit(dir, commit); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitReset 把当前分支重置到 revision（mode: soft/mixed/hard）。
func (s *Service) GitReset(key, revision, mode string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.Reset(dir, revision, mode); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitCheckoutRevision 以游离 HEAD 切到某个提交。
func (s *Service) GitCheckoutRevision(key, revision string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.CheckoutRevision(dir, revision); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitCheckoutRemote 检出一个远端分支并在本地建立跟踪分支。
func (s *Service) GitCheckoutRemote(key, remoteBranch string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.CheckoutTracking(dir, remoteBranch); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitRemoteBranches 列出远端分支。
func (s *Service) GitRemoteBranches(key string) ([]string, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.RemoteBranches(dir)
}

// GitTags 列出标签。
func (s *Service) GitTags(key string) ([]git.TagEntry, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.Tags(dir)
}

// GitCreateTag 新建标签（message 非空 = 附注标签）。
func (s *Service) GitCreateTag(key, name, message, revision string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	return git.CreateTag(dir, name, message, revision)
}

// GitDeleteTag 删除本地标签。
func (s *Service) GitDeleteTag(key, name string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	return git.DeleteTag(dir, name)
}

// GitPushTag 推送单个标签。
func (s *Service) GitPushTag(key, remote, name string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	return git.PushTag(dir, remote, name)
}

// GitPushTags 推送全部标签。
func (s *Service) GitPushTags(key, remote string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	return git.PushTags(dir, remote)
}

// GitPushForce 强制推送（--force-with-lease）。
func (s *Service) GitPushForce(key string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.PushForce(dir); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitPushWith 按选项推送：force = 覆盖远端（--force-with-lease），tags = 连带推送标签。
func (s *Service) GitPushWith(key string, force, tags bool) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if tags {
		if err := git.PushTags(dir, ""); err != nil {
			return err
		}
	}
	if force {
		if err := git.PushForce(dir); err != nil {
			return err
		}
	} else if err := git.Push(dir); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// GitRemotes 列出远端。
func (s *Service) GitRemotes(key string) ([]git.RemoteEntry, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.Remotes(dir)
}

// GitAddRemote 添加远端。
func (s *Service) GitAddRemote(key, name, url string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	return git.AddRemote(dir, name, url)
}

// GitRemoveRemote 删除远端配置。
func (s *Service) GitRemoveRemote(key, name string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	return git.RemoveRemote(dir, name)
}

// GitBlame 逐行追溯文件（IDEA 的 Annotate）。
func (s *Service) GitBlame(key, path string) (*git.BlameResult, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.Blame(dir, path)
}

// GitCommitDetail 读一次提交的元信息与改动文件。
func (s *Service) GitCommitDetail(key, hash string) (*git.CommitDetail, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.CommitDetailOf(dir, hash)
}

// GitCommitDiff 返回一次提交的 diff；path 非空只看该文件。
func (s *Service) GitCommitDiff(key, hash, path string) (string, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return "", err
	}
	return git.CommitDiff(dir, hash, path)
}

// GitFileLog 返回单个文件的历史。
func (s *Service) GitFileLog(key, path string, limit int) ([]git.CommitEntry, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.FileLog(dir, path, limit)
}

// GitCompare 比较两个版本（to 为空 = 和 working tree 比）。
func (s *Service) GitCompare(key, from, to, path string) (string, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return "", err
	}
	return git.Compare(dir, from, to, path)
}

// GitResolve 按 ours / theirs 解决冲突文件并标记为已解决。
func (s *Service) GitResolve(key string, paths []string, side string) error {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return err
	}
	if err := git.ResolveConflict(dir, paths, side); err != nil {
		return err
	}
	s.gitCache.Invalidate(dir)
	return nil
}

// ---- 失败原因提取（jrunner LogConsole.errorSummary 的 Go 移植）----

// FailureReason 从最近一次运行的日志里提取启动失败的根因摘要。
func (s *Service) FailureReason(key string) (string, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return "", err
	}
	r, ok := s.mgr.Get(p.ID)
	if !ok {
		r, ok = s.mgr.Latest(p.ID)
	}
	if !ok {
		return "", fmt.Errorf("项目 %s 还没有运行记录", p.Name)
	}
	var lines []logs.Line
	if lg, ok := s.mgr.Logs(r.ID); ok {
		lines = lg.Tail(2000, 0)
	} else if r.LogPath != "" {
		fromFile, err := logs.ReadFile(r.LogPath, 2000, 0)
		if err != nil {
			return "", err
		}
		lines = fromFile
	}
	return logs.ExtractFailure(lines), nil
}

// ---- Profile 管理 ----

// Profiles 返回项目可用的 Spring profiles（从 application-*.yaml 提取）。
func (s *Service) Profiles(key string) ([]string, string, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, "", err
	}
	return p.Profiles, p.DefaultProfile, nil
}

// SetProfile 为项目配置设置当前 profile。这会更新 active 配置的 Profile 字段并持久化。
// expected 是写方读到的代数：传 0 表示不检查（老客户端/新建）。代数对不上时
// 返回 *project.RevisionConflict，由 API 层翻译成 409，绝不静默覆盖。
func (s *Service) SetProfile(key, profile string, expected uint64) (uint64, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return 0, err
	}
	np, err := s.reg.Update(p.ID, expected, func(p *project.Project) error {
		cfg, err := p.ActiveConfig()
		if err != nil {
			return err
		}
		cfg.Profile = profile
		return nil
	})
	if err != nil {
		return 0, err
	}
	return np.Revision, nil
}

// ---- 文件查看 / 编辑（jrunner FileBrowser + CodeEditor 的 Go 移植）----

// ListFiles 列出项目目录下的文件树。rel 为相对路径（"" = 项目根），depth 控制递归深度。
func (s *Service) ListFiles(key, rel string, depth int) ([]*fsutil.Entry, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	return fsutil.List(p.Dir, rel, depth)
}

// ReadFile 读取项目目录下一个文件的完整内容。rel 为相对项目的路径。
func (s *Service) ReadFile(key, rel string) (string, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return "", err
	}
	return fsutil.Read(p.Dir, rel)
}

// WriteFile 写文件到项目目录下。rel 为相对路径，content 为完整文件内容（覆盖写入）。
func (s *Service) WriteFile(key, rel, content string) error {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return s.writeFileLocked(p, rel, content)
}

// writeFileLocked 是"写文件"这一效果的完整生命周期（论文 §3.1 的 𝔈∗Γ）：
//  1. 应用前先留好旧内容（不存在则逆操作是删除新文件）；
//  2. 应用写入；
//  3. 把逆操作压进效果栈；记账失败就回滚，绝不让磁盘与效果栈不一致。
func (s *Service) writeFileLocked(p *project.Project, rel, content string) error {
	rel = filepath.ToSlash(filepath.Clean(rel))
	st, had := fsutil.Stat(p.Dir, rel)
	if had && st.IsDir() {
		return fmt.Errorf("%s 是目录，不能当作文件写入", rel)
	}
	seq, err := s.effects.NextSeq(p.ID)
	if err != nil {
		return fmt.Errorf("读取撤销日志失败: %w", err)
	}
	e := effects.Effect{Seq: seq, ProjectID: p.ID, Kind: effects.KindWrite, Path: rel, HadTarget: had, At: time.Now()}
	if had {
		if err := fsutil.CopyOut(p.Dir, rel, s.effects.BackupPath(p.ID, seq, rel)); err != nil {
			return fmt.Errorf("备份旧内容失败（本次未写入）: %w", err)
		}
		e.Backup = rel
	}
	if err := fsutil.Write(p.Dir, rel, content); err != nil {
		_ = os.RemoveAll(s.effects.BackupRoot(p.ID, seq))
		return err
	}
	if strings.TrimSpace(rel) != "" {
		// 正向载荷：把刚写下去的新内容也留一份，撤回后才能重做。
		if err := fsutil.CopyOut(p.Dir, rel, s.effects.ForwardPath(p.ID, seq, rel)); err != nil {
			rollbackEffect(p.Dir, e, s.effects)
			_ = os.RemoveAll(s.effects.BackupRoot(p.ID, seq))
			return fmt.Errorf("备份正向内容失败（本次未写入）: %w", err)
		}
		e.Forward = rel
		if err := s.effects.Push(e); err != nil {
			// 记不下逆操作就把写回滚：宁可这次编辑失败，也不要留下"撤不回去"的改动。
			rollbackEffect(p.Dir, e, s.effects)
			_ = os.RemoveAll(s.effects.BackupRoot(p.ID, seq))
			return fmt.Errorf("记录撤销信息失败，已回滚写入: %w", err)
		}
	}
	return nil
}

// DeleteFile 删除项目目录下的一个文件或目录；删除前先快照，撤回时原样放回。
// 不存在的路径按幂等处理（脚本里重复删同一条不该报错）。
func (s *Service) DeleteFile(key, rel string) error {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	rel = filepath.ToSlash(filepath.Clean(rel))
	if _, ok := fsutil.Stat(p.Dir, rel); !ok {
		return nil
	}
	seq, err := s.effects.NextSeq(p.ID)
	if err != nil {
		return fmt.Errorf("读取撤销日志失败: %w", err)
	}
	if err := fsutil.CopyOut(p.Dir, rel, s.effects.BackupPath(p.ID, seq, rel)); err != nil {
		return fmt.Errorf("备份失败（本次未删除）: %w", err)
	}
	if err := fsutil.Delete(p.Dir, rel); err != nil {
		_ = os.RemoveAll(s.effects.BackupRoot(p.ID, seq))
		return err
	}
	e := effects.Effect{Seq: seq, ProjectID: p.ID, Kind: effects.KindDelete, Path: rel, Backup: rel, HadTarget: true, At: time.Now()}
	if err := s.effects.Push(e); err != nil {
		_ = fsutil.CopyIn(p.Dir, rel, s.effects.BackupPath(p.ID, seq, rel))
		_ = os.RemoveAll(s.effects.BackupRoot(p.ID, seq))
		return fmt.Errorf("记录撤销信息失败，已恢复删除: %w", err)
	}
	return nil
}

// Effects 列出项目最近的文件效果（新的在前），GUI/CLI 展示用。
func (s *Service) Effects(key string, limit int) ([]effects.Effect, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	return s.effects.Recent(p.ID, limit)
}

// ExportEffects 把项目的效果栈与备份打包成归档字节。daemon 是唯一事实源：
// 打包必须在服务端做（含 fileMu 锁），客户端只拿到字节流写文件。
// version 由调用方传入（api.Version），effects 包不知道 daemon 的版本常量。
func (s *Service) ExportEffects(key, version string) ([]byte, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	return s.effects.ExportArchive(p.ID, p.Name, p.Dir, version)
}

// ImportEffects 从归档字节导入效果到目标项目。replace 语义见 effects.ImportArchive。
func (s *Service) ImportEffects(key string, data []byte, replace bool) (effects.ImportReport, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return effects.ImportReport{}, err
	}
	return s.effects.ImportArchive(p.ID, data, replace)
}

// ProjectEffect 是跨项目总览里的一条：效果本身 + 它属于哪个项目。
// 内嵌 Effect 让 JSON 保持扁平（seq/kind/path... 在顶层），客户端解析无需两层结构。
type ProjectEffect struct {
	effects.Effect
	ProjectName string `json:"projectName"`
}

// AllEffects 汇总所有项目的最近效果（新的在前），跨项目总览用。
// Seq 是每个项目自己的编号，全局排序只能按时间；同一批写入时间相同（Go 的时间
// 精度到纳秒，但批量写完全可能同刻），再按项目 id 与 Seq 定序保证输出稳定。
// pathPrefix 非空时只保留该前缀下的效果（与单项目过滤同一条语义）。
// 单个项目的效果文件读不动时跳过该项目——总览是观察面，一个坏文件不该把它打死。
func (s *Service) AllEffects(limit int, pathPrefix string) ([]ProjectEffect, error) {
	ps := s.Projects()
	out := make([]ProjectEffect, 0, len(ps)*4)
	for _, p := range ps {
		es, err := s.effects.RecentPath(p.ID, limit, pathPrefix)
		if err != nil {
			continue
		}
		for _, e := range es {
			out = append(out, ProjectEffect{Effect: e, ProjectName: p.Name})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].Seq > out[j].Seq
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// EffectsPath 与 Effects 同形，但只返回路径以 pathPrefix 开头的效果。
func (s *Service) EffectsPath(key string, limit int, pathPrefix string) ([]effects.Effect, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	return s.effects.RecentPath(p.ID, limit, pathPrefix)
}

// RedoList 列出项目可重做的效果（最近撤回的在前）。
func (s *Service) RedoList(key string, limit int) ([]effects.Effect, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	return s.effects.RedoList(p.ID, limit)
}

// RedoListPath 与 RedoList 同形，但只返回路径以 pathPrefix 开头的效果。
func (s *Service) RedoListPath(key string, limit int, pathPrefix string) ([]effects.Effect, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	return s.effects.RedoListPath(p.ID, limit, pathPrefix)
}

// RevertLast 撤回最近一次文件效果（LIFO，Theorem 16 的逆序精确性）。
func (s *Service) RevertLast(key string) (effects.Effect, int, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return effects.Effect{}, 0, err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	e, ok, err := s.effects.Last(p.ID)
	if err != nil {
		return effects.Effect{}, 0, err
	}
	if !ok {
		return effects.Effect{}, 0, effects.ErrEmpty
	}
	return s.revertLocked(p, e)
}

// RevertAt 乱序撤回：撤回任意一条效果（按 Seq），而不只是栈顶。
// 对当前文件系统应用该效果自己的逆操作，并把效果移到重做栈。
//
// 这不是 LIFO：结果只保证"该效果的逆被应用"，不保证回到它发生前的状态
// （它之后可能还有别的效果改了同一个文件）。论文里只有逆序撤回（Thm 16）能
// 保证精确，乱序撤回是扩展能力。
//
// force=false（默认）时，若该效果会覆盖后写的同路径效果，返回
// *effects.ConflictError（API 层翻译 409），不动磁盘、不碰栈——先撤更晚的那条，
// 或显式 force 强制。force=true 跳过检查，用于"我知道后果，就是要撤"。
func (s *Service) RevertAt(key string, seq int64, force bool) (effects.Effect, int, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return effects.Effect{}, 0, err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	e, _, ok, err := s.effects.At(p.ID, seq)
	if err != nil {
		return effects.Effect{}, 0, err
	}
	if !ok {
		return effects.Effect{}, 0, fmt.Errorf("效果栈里没有编号为 %d 的记录", seq)
	}
	if !force {
		es, err := s.effects.Recent(p.ID, 0)
		if err == nil {
			if cfs := effects.Conflicts(es)[seq]; len(cfs) > 0 {
				return effects.Effect{}, 0, &effects.ConflictError{Seq: seq, Path: e.Path, Conflicts: cfs}
			}
		}
	}
	return s.revertLocked(p, e)
}

func (s *Service) revertLocked(p *project.Project, e effects.Effect) (effects.Effect, int, error) {
	if err := applyInverse(p.Dir, e, s.effects); err != nil {
		return e, 0, fmt.Errorf("撤回失败（文件未动）: %w", err)
	}
	if _, ok, err := s.effects.RemoveAt(p.ID, e.Seq); err != nil {
		return e, 0, fmt.Errorf("撤回已生效，但效果栈移除失败: %w", err)
	} else if !ok {
		return e, 0, fmt.Errorf("撤回已生效，但效果栈里没有 #%d", e.Seq)
	}
	if err := s.effects.PushRedo(e); err != nil {
		return e, 0, fmt.Errorf("撤回已生效，但重做栈记录失败: %w", err)
	}
	rest, err := s.effects.Load(p.ID)
	if err != nil {
		return e, 0, nil
	}
	return e, len(rest), nil
}

// Redo 重做最近一次被撤回的效果：对它再次应用正向操作，并按 Seq 插回活动栈。
func (s *Service) Redo(key string) (effects.Effect, int, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return effects.Effect{}, 0, err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	e, ok, err := s.effects.PopRedo(p.ID)
	if err != nil {
		return effects.Effect{}, 0, err
	}
	if !ok {
		return effects.Effect{}, 0, effects.ErrEmptyRedo
	}
	if err := applyForward(p.Dir, e, s.effects); err != nil {
		_ = s.effects.PushRedo(e) // 重做失败把它退回重做栈，别静默丢掉
		return e, 0, err
	}
	if err := s.effects.Insert(p.ID, e); err != nil {
		return e, 0, fmt.Errorf("重做已生效，但插回效果栈失败: %w", err)
	}
	rest, err := s.effects.Load(p.ID)
	if err != nil {
		return e, 0, nil
	}
	return e, len(rest), nil
}

// applyInverse 对 dir 应用效果 e 的逆操作（撤回）。
func applyInverse(dir string, e effects.Effect, el *effects.Log) error {
	backup := el.BackupPath(e.ProjectID, e.Seq, e.Backup)
	switch e.Kind {
	case effects.KindWrite:
		if e.HadTarget {
			return fsutil.CopyIn(dir, e.Path, backup)
		}
		return fsutil.Remove(dir, e.Path)
	case effects.KindDelete:
		return fsutil.CopyIn(dir, e.Path, backup)
	}
	return fmt.Errorf("未知的效果类型 %q", e.Kind)
}

// applyForward 对 dir 应用效果 e 的正向操作（重做）。
func applyForward(dir string, e effects.Effect, el *effects.Log) error {
	switch e.Kind {
	case effects.KindWrite:
		if e.Forward == "" {
			return fmt.Errorf("记录 #%d 没有正向内容（升级前的老记录），无法重做", e.Seq)
		}
		return fsutil.CopyIn(dir, e.Path, el.ForwardPath(e.ProjectID, e.Seq, e.Forward))
	case effects.KindDelete:
		// 正向就是再删一次；文件可能已被别的操作删掉，幂等处理。
		if _, ok := fsutil.Stat(dir, e.Path); !ok {
			return nil
		}
		return fsutil.Delete(dir, e.Path)
	}
	return fmt.Errorf("未知的效果类型 %q", e.Kind)
}

// rollbackEffect 是写路径上"记账失败就回滚"用的：按逆操作把磁盘恢复原样。
func rollbackEffect(dir string, e effects.Effect, el *effects.Log) {
	_ = applyInverse(dir, e, el)
}

// ---- 一次性打包（jrunner 的 build / jib）----

// Build 执行项目的打包任务（package / build / jib），把它当成一次"会结束的运行"：
// 进程退出码 0 就是成功（StateStopped + "进程正常退出"），非 0 就是 failed。
// 日志、运行记录、CLI 的 logs/status 全都复用同一条链路，因此不需要第二套任务模型。
//
// target 为空时优先 jib（与 jrunner 的打包按钮一致：推镜像），其次 package/build。
func (s *Service) Build(key, target string) (*proc.Run, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	cfg, err := pickBuildConfig(p, target)
	if err != nil {
		return nil, err
	}
	return s.mgr.Start(proc.StartSpec{Project: p, Config: cfg})
}

// pickBuildConfig 从项目的启动配置里挑一条 Build 配置。target 可以是配置 id、
// 模块路径（Gradle :a:b / Maven 相对路径），或任务名片段（package/build/jib）。
func pickBuildConfig(p *project.Project, target string) (*project.LaunchConfig, error) {
	want := strings.TrimSpace(target)
	var builds []project.LaunchConfig
	for _, c := range p.Configs {
		if c.Build {
			builds = append(builds, c)
		}
	}
	clone := func(c project.LaunchConfig) *project.LaunchConfig {
		cp := c
		return &cp
	}
	if want != "" {
		for _, c := range builds {
			if c.ID == want || c.Module == want || c.Task == want || strings.Contains(c.ID, want) {
				return clone(c), nil
			}
		}
		return nil, fmt.Errorf("项目 %s 没有匹配 %q 的打包配置（可用：%s）", p.Name, want, buildIDs(builds))
	}
	// 项目级 jib 优先：jrunner 的"打包"本来就是推镜像。
	for _, c := range builds {
		if c.ID == "jib" {
			return clone(c), nil
		}
	}
	for _, c := range builds {
		if strings.HasPrefix(c.ID, "module:") && strings.HasSuffix(c.ID, ":jib") {
			return clone(c), nil
		}
	}
	for _, c := range builds {
		if c.Module == "" {
			return clone(c), nil
		}
	}
	if len(builds) > 0 {
		return clone(builds[0]), nil
	}
	// 没检测到就按类型给一个最常规的：至少让"打包"这个按钮有确定行为。
	switch p.Kind {
	case project.KindMaven:
		return &project.LaunchConfig{ID: "package", Label: "mvn package -DskipTests",
			Task: "package", Args: []string{"-DskipTests"}, Build: true}, nil
	case project.KindGradle:
		return &project.LaunchConfig{ID: "build", Label: "gradlew build", Task: "build", Build: true}, nil
	}
	return nil, fmt.Errorf("项目 %s（%s）没有可执行的打包配置：用 runlite add --cmd 指定构建命令", p.Name, p.Kind)
}

func buildIDs(cs []project.LaunchConfig) string {
	if len(cs) == 0 {
		return "无"
	}
	ids := make([]string, 0, len(cs))
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	return strings.Join(ids, ", ")
}

// ---- 设置（GUI 设置面板）----

// Settings 返回当前 settings.json 的副本。GUI 只读它来填表单，改完再 PUT 回来。
func (s *Service) Settings() *config.Settings {
	s.setMu.Lock()
	defer s.setMu.Unlock()
	cp := *s.set
	cp.JdkPaths = map[string]string{}
	for k, v := range s.set.JdkPaths {
		cp.JdkPaths[k] = v
	}
	return &cp
}

// SaveSettings 落盘并更新内存里的配置。startTimeout/stopGrace/ringSize 这类
// 只在 Manager 构造时读取的项，要重启 daemon 才生效——GUI 会明确告诉用户。
func (s *Service) SaveSettings(in *config.Settings) error {
	if in == nil {
		return errors.New("设置不能为空")
	}
	if in.RingSize <= 0 {
		in.RingSize = 2000
	}
	s.setMu.Lock()
	defer s.setMu.Unlock()
	if err := config.SaveSettings(s.paths.Settings, in); err != nil {
		return err
	}
	s.set = in
	return nil
}
