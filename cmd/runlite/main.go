// Command runlite 是本机项目启停工具。
//
// 结构上 daemon 是唯一事实源：GUI、CLI、MCP 都只是它的 HTTP 客户端，
// 这样 CLI 退出后项目继续跑，三个面看到的永远是同一批状态。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"runlite/internal/api"
	"runlite/internal/config"
	"runlite/internal/daemon"
	"runlite/internal/effects"
	"runlite/internal/env"
	"runlite/internal/fsutil"
	"runlite/internal/mcp"
	"runlite/internal/proc"
	"runlite/internal/service"
)

const usage = `runlite — 只做 Spring Boot 的本地开发编辑器：写代码、跑起来、看日志、做 Git

用法:
  runlite add <目录> [--name n] [--cmd "..."] [--profile p] [--port 8080]
  runlite list
  runlite start <项目> [-c 配置] [-wait] [-- 追加参数]
  runlite build <项目> [-target jib|package|模块] [-wait]
  runlite test <项目> [--filter Class#method]        # 跑测试并解析 JUnit 报告
  runlite debug <项目> attach --port 5005             # JDWP 调试：连上一个开着的调试端口
  runlite debug <项目> break <文件>:<行> | status | resume | step --kind over
  runlite debug <项目> stack | locals [--frame N] | wait | clear | detach
  runlite refresh <项目>
  runlite stop <项目> [-force]
  runlite restart <项目> [-c 配置]
  runlite status [<项目>] [-json]
  runlite logs <项目> [-n 200] [-f] [-grep 正则]
  runlite remove <项目>
  runlite doctor [-refresh] [-json]
  runlite git <项目> status                              # 分支 + 分组改动（同 IDEA 的 Git 窗口）
  runlite git <项目> diff [--path f] [--staged]
  runlite git <项目> add [文件...]                       # 不给路径 = 全部暂存
  runlite git <项目> unstage [文件...]
  runlite git <项目> discard <文件...>
  runlite git <项目> commit -m "信息" [--amend]
  runlite git <项目> push                                # Ctrl+Shift+K
  runlite git <项目> pull [--rebase]                     # Ctrl+T
  runlite git <项目> fetch
  runlite git <项目> log [-n 30]
  runlite git <项目> graph [-n 30]                      # 提交图（IDEA Log 分支线）
  runlite git <项目> stash [--stash push|list|apply|pop|drop]
  runlite git <项目> branch -b <新分支> | --merge <分支> | -d <分支>
  runlite git <项目> branches
  runlite git <项目> checkout <分支>
  runlite ide <项目> [show|endpoints|beans|config|check|symbols <词>|complete <文件> --line N
                   |definition <文件> --line N|references <文件> --line N|hover <文件> --line N
                   |diagnostics <文件>|lsp]
  runlite changelist <项目> [list|new <名>|assign <列表> <文件...>|delete <列表>]
  runlite profiles <项目>
  runlite failure <项目>
  runlite files <项目> [路径] [-d 深度]
  runlite view <项目> <文件路径>
  runlite edit <项目> <文件路径> [-- 编辑器]
  runlite effects <项目> [-n 10] [--path 前缀]
  runlite effects --all [-n 20] [--path 前缀]
  runlite effects export <项目> <归档.zip>
  runlite effects import <归档.zip> --project <目标项目> [--replace]
  runlite revert <项目> [--seq N | --seq N,M,...] [--force]
  runlite redo <项目>
  runlite daemon <start|stop|status|exec>
  runlite version
  runlite mcp

只接受 Spring Boot 工程（Maven / Gradle / 已打好的 Boot 可执行 jar）。
纯 Java、Node/前端工程会被拒绝并说明缺什么——这个工具不为它们服务。

项目可用 id、id 前缀、名称或所在目录指定；名称不唯一时会要求改用 id。
runlite mcp 以 MCP（JSON-RPC over stdio）对外提供同样的动作，供 Agent 接入；
它自己不留状态，所有动作仍然转给 daemon。
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func run(argv []string) error {
	if len(argv) == 0 {
		fmt.Print(usage)
		return nil
	}
	cmd, rest := argv[0], argv[1:]
	switch cmd {
	case "help", "--help", "-h":
		fmt.Print(usage)
	case "add":
		return cmdAdd(rest)
	case "list", "ls":
		return cmdList(rest)
	case "start":
		return cmdStart(rest)
	case "build":
		return cmdBuild(rest)
	case "test":
		return cmdTest(rest)
	case "debug":
		return cmdDebug(rest)
	case "refresh":
		return cmdRefresh(rest)
	case "stop":
		return cmdStop(rest)
	case "restart":
		return cmdRestart(rest)
	case "status":
		return cmdStatus(rest)
	case "logs":
		return cmdLogs(rest)
	case "remove", "rm":
		return cmdRemove(rest)
	case "doctor":
		return cmdDoctor(rest)
	case "git":
		return cmdGit(rest)
	case "ide":
		return cmdIDE(rest)
	case "changelist":
		return cmdChangelist(rest)
	case "profiles":
		return cmdProfiles(rest)
	case "failure":
		return cmdFailure(rest)
	case "files":
		return cmdFiles(rest)
	case "view":
		return cmdView(rest)
	case "edit":
		return cmdEdit(rest)
	case "effects":
		return cmdEffects(rest)
	case "revert":
		return cmdRevert(rest)
	case "redo":
		return cmdRedo(rest)
	case "daemon":
		return cmdDaemon(rest)
	case "version":
		fmt.Println("runlite " + api.Version)
	case "mcp":
		return cmdMCP(rest)
	default:
		return fmt.Errorf("未知命令 %q\n\n%s", cmd, usage)
	}
	return nil
}

// client 拿到可用的 daemon 客户端，必要时自动拉起 daemon。
// 拉起/连接逻辑抽到 internal/daemon，CLI 传自己，GUI 传同目录的 runlite.exe。
func client(autoStart bool) (*api.Client, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return daemon.Client(exe, autoStart, daemon.Spawn)
}

func cmdAdd(argv []string) error {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	name := fs.String("name", "", "项目显示名，默认取构建文件里的 artifactId / 项目名")
	cmdStr := fs.String("cmd", "", "跳过自动检测，直接指定启动命令行（注册为 exec 类型项目）")
	profile := fs.String("profile", "", "spring.profiles.active / NODE_ENV")
	port := fs.Int("port", 0, "覆盖自动探测到的端口")
	jsonOut := fs.Bool("json", false, "JSON 输出")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	dir := fs.Arg(0)
	if dir == "" {
		return errors.New("缺少目录：runlite add <目录>")
	}
	// 必须在客户端展开：daemon 的 cwd 是 ~/.runlite，把 "." 原样发过去会解析到错误目录。
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	view, err := c.Add(service.AddRequest{Dir: abs, Name: *name, Cmd: *cmdStr, Profile: *profile, Port: *port})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(view)
	}
	fmt.Printf("已添加 %s (%s)\n  id:   %s\n  目录: %s\n", view.Name, view.Kind, view.ID, view.Dir)
	for _, cfg := range view.Configs {
		mark := "  "
		if cfg.ID == view.Active {
			mark = "* "
		}
		port := ""
		if cfg.Port > 0 {
			port = fmt.Sprintf("  端口 %d", cfg.Port)
		}
		fmt.Printf("  %s%-18s %s%s\n", mark, cfg.ID, cfg.Label, port)
	}
	for _, n := range view.Notes {
		fmt.Printf("  ! %s\n", n)
	}
	return nil
}

func cmdList(argv []string) error {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "JSON 输出")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	ps, err := c.Projects()
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(ps)
	}
	if len(ps) == 0 {
		fmt.Println("还没有项目。用 runlite add <目录> 添加。")
		return nil
	}
	w := tabWriter()
	defer w.Flush()
	fmt.Fprintln(w, "状态\t项目\t类型\t端口\t运行时长\tid")
	for _, p := range ps {
		state, port, up := "停止", "-", "-"
		if p.Run != nil {
			state = string(p.Run.State)
			// 端口只在"还在跑"的时候印：stopped 行挂着一个 8081 会被读成"服务还在监听"，
			// 而它其实只是上一次记录（本机实测：用户据此以为项目没停掉，又去 stop 一次）。
			if p.Run.Port > 0 && p.Run.State.Active() {
				port = strconv.Itoa(p.Run.Port)
			}
			if p.Run.State.Active() {
				up = humanDur(p.Run.Uptime())
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", state, p.Name, p.Kind, port, up, p.ID)
	}
	return nil
}

func cmdStart(argv []string) error {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	cfgID := fs.String("c", "", "启动配置 id，默认用项目的 active 配置")
	wait := fs.Bool("wait", false, "阻塞到就绪或失败再返回")
	extra := fs.String("args", "", "追加到命令行的参数（空格分隔）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite start <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	req := service.StartRequest{Key: key, Config: *cfgID}
	if strings.TrimSpace(*extra) != "" {
		req.Args = strings.Fields(*extra)
	}
	run, err := c.Start(key, req, *wait)
	if err != nil {
		return err
	}
	fmt.Printf("已启动 %s: pid %d，状态 %s\n", run.Name, run.PID, run.State)
	if run.Port > 0 {
		fmt.Printf("  端口 %d\n", run.Port)
	}
	fmt.Printf("  日志: runlite logs %s\n", run.Name)
	if !*wait {
		fmt.Println("  （未加 -wait：状态可能仍是 starting，用 runlite status 确认）")
	}
	if run.State == proc.StateFailed {
		return errors.New("启动失败: " + run.Reason)
	}
	if run.State == proc.StateStarting && run.Reason != "" {
		// 大应用（jeecg 这类）冷启动确实会超过默认 120s：这不是失败，
		// 进程还在起。结论留给 status，不在这里替它下判决。
		fmt.Printf("  %s\n  继续观察: runlite status %s\n", run.Reason, run.Name)
	}
	return nil
}

// cmdBuild 执行一次性打包（package / build / jib）。它和 start 的区别只有一个：
// 这类配置没有"就绪"，进程退出就是结论——daemon 侧因此不为它跑就绪探测。
func cmdBuild(argv []string) error {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	target := fs.String("target", "", "打包目标：jib / package / build / 模块路径；默认优先 jib")
	wait := fs.Bool("wait", false, "阻塞到打包结束再返回")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite build <项目> [-target jib]")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	run, err := c.Build(key, *target, *wait)
	if err != nil {
		return err
	}
	fmt.Printf("已发起打包 %s（配置 %s）\n", run.Name, run.ConfigID)
	fmt.Printf("  日志: runlite logs %s\n", run.Name)
	if !*wait {
		fmt.Println("  （未加 -wait：打包在后台继续，用 runlite status 查结论）")
		return nil
	}
	switch {
	case run.State == proc.StateFailed:
		return fmt.Errorf("打包失败（退出码 %d）: %s", run.ExitCode, run.Reason)
	case run.State == proc.StateStopped:
		fmt.Printf("  打包完成（退出码 %d，耗时 %s）\n", run.ExitCode, run.Uptime().Round(time.Second))
	}
	return nil
}

// cmdRefresh 让 daemon 重新识别一个已注册项目：老注册表里没有 modules/profiles
// 这些字段（升级前写入的），重新检测后 GUI 的模块列表与 profile 下拉才有内容。
func cmdRefresh(argv []string) error {
	fs := flag.NewFlagSet("refresh", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite refresh <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	p, err := c.Refresh(key)
	if err != nil {
		return err
	}
	fmt.Printf("已重新识别 %s：%s，%d 个模块，%d 条配置，%d 个 profile\n",
		p.Name, p.Kind, len(p.Modules), len(p.Configs), len(p.Profiles))
	if p.RequiredJava > 0 {
		fmt.Printf("  要求 JDK %d+\n", p.RequiredJava)
	}
	for _, m := range p.Modules {
		fmt.Printf("  模块: %s\n", m)
	}
	return nil
}

func cmdStop(argv []string) error {
	fs := flag.NewFlagSet("stop", flag.ExitOnError)
	force := fs.Bool("force", false, "跳过宽限期直接强制结束")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite stop <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	run, err := c.Stop(key, *force)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s", run.Name, run.State)
	if worthShowingExitCode(run) {
		fmt.Printf("（退出码 %d）", run.ExitCode)
	}
	fmt.Println()
	if run.Reason != "" {
		fmt.Println("  " + run.Reason)
	}
	if run.State == proc.StateZombie {
		return errors.New("没有停干净，需要手工处理")
	}
	return nil
}

// worthShowingExitCode 决定 stop 的收尾行要不要带退出码。
// 只有"进程自己结束"时那个数字才有信息量：runlite 主动结束之后，它是本机强制
// 结束的副产物（实测 ping 被打成 1、java 被打成 0xFFFFFFFF），印出来像"程序崩了"；
// NoOp 那次带的是上一轮运行遗留的数字，同样不代表这次操作。
// 日志尾行早就按这个口径写了"已按请求停止"，CLI 这行不该比日志更啰嗦。
func worthShowingExitCode(r *proc.Run) bool {
	return r != nil && r.ExitCode != 0 && !r.NoOp && !r.Stopped
}

func cmdRestart(argv []string) error {
	fs := flag.NewFlagSet("restart", flag.ExitOnError)
	cfgID := fs.String("c", "", "启动配置 id")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite restart <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	if _, err := c.Stop(key, false); err != nil && !isNotRunningErr(err) {
		fmt.Fprintln(os.Stderr, "  停止阶段:", err)
	}
	run, err := c.Start(key, service.StartRequest{Key: key, Config: *cfgID}, false)
	if err != nil {
		return err
	}
	fmt.Printf("已重启 %s: pid %d\n", run.Name, run.PID)
	return nil
}

func cmdStatus(argv []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "JSON 输出")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return cmdList(argv)
	}
	view, err := c.Project(key)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(view)
	}
	fmt.Printf("%s  [%s]\n  目录: %s\n  类型: %s  当前配置: %s\n", view.Name, view.ID, view.Dir, view.Kind, view.Active)
	for _, cfg := range view.Configs {
		fmt.Printf("  - %-18s %s\n", cfg.ID, cfg.Label)
	}
	if view.Run == nil {
		fmt.Println("  状态: 停止")
		return nil
	}
	r := view.Run
	if r.State.Active() {
		fmt.Printf("  状态: %s  pid %d  运行 %s\n", r.State, r.PID, humanDur(r.Uptime()))
	} else {
		fmt.Printf("  状态: %s  pid %d 已于 %s 结束（运行 %s）\n",
			r.State, r.PID, r.EndedAt.Local().Format("15:04:05"), humanDur(r.Uptime()))
	}
	if r.Port > 0 {
		if r.State.Active() {
			fmt.Printf("  端口: %d\n", r.Port)
		} else {
			fmt.Printf("  端口: %d（结束前的记录，不代表现在还在监听）\n", r.Port)
		}
	}
	fmt.Printf("  命令: %s\n", r.Cmd)
	if r.Reason != "" {
		fmt.Printf("  说明: %s\n", r.Reason)
	}
	return nil
}

func cmdLogs(argv []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	n := fs.Int("n", 200, "取最后多少行；-1 表示全部（受内存环形缓冲限制）")
	follow := fs.Bool("f", false, "持续输出新增行")
	grep := fs.String("grep", "", "按正则过滤")
	interval := fs.Duration("i", 500*time.Millisecond, "跟随模式下的轮询间隔")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite logs <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	since := 0
	for {
		resp, err := c.Logs(key, *n, since, *grep)
		if err != nil {
			return err
		}
		for _, ln := range resp.Lines {
			since = ln.Seq
			prefix := ""
			if ln.Err {
				prefix = "[stderr] "
			}
			fmt.Printf("%s%s\n", prefix, ln.Text)
		}
		if !*follow {
			return nil
		}
		if resp.Run != nil && !resp.Run.State.Active() {
			fmt.Printf("— 进程已退出（%s），结束跟随 —\n", resp.Run.State)
			return nil
		}
		time.Sleep(*interval)
	}
}

func cmdRemove(argv []string) error {
	fs := flag.NewFlagSet("remove", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite remove <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	return c.Remove(key)
}

func cmdDoctor(argv []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	refresh := fs.Bool("refresh", false, "重新探测")
	jsonOut := fs.Bool("json", false, "JSON 输出")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	// doctor 不依赖 daemon：没装好 daemon 时也要能诊断环境
	paths := config.For(config.DefaultHome())
	if info, err := config.ReadDaemonInfo(paths.Daemon); err == nil {
		c := api.NewClient(info)
		if err := c.Health(); err == nil {
			rep, err := c.Doctor()
			if err == nil {
				if *jsonOut {
					return printJSON(rep)
				}
				fmt.Print(rep.String())
				return nil
			}
		}
	}
	if *refresh {
		fmt.Println("（daemon 未运行，-refresh 无效果，本次直接探测）")
	}
	set, _ := config.LoadSettings(paths.Settings)
	rep := env.Detect(set.JdkPaths)
	if *jsonOut {
		return printJSON(rep)
	}
	fmt.Print(rep.String())
	return nil
}

// cmdGit 是 IDEA 风格的 Git 门面。子命令与 IDEA 的 Git 菜单一一对应：
//
//	status     分支 + ahead/behind + 分组改动（已暂存 / 未暂存 / 未跟踪）
//	diff       差异（--path 单个文件，--staged 看暂存区）
//	add        暂存（不给路径 = 全部加入，等同 IDEA 的 "Add all"）
//	unstage    从索引中移除
//	discard    回滚工作区改动（IDEA 的 Rollback）
//	commit     提交（-m 信息，--amend 修订上一条）
//	push       Ctrl+Shift+K
//	pull       Ctrl+T（--rebase 变基）
//	fetch      只取远端引用
//	log        提交历史
//	stash      push/apply/pop/drop 四种动作，默认新建
//	branch     新建（-b）/ 删除（-d、--force）/ 合并（--merge）
//	branches   列出本地分支
//	checkout   切分支（--rev 检出提交，--track 检出远端分支）
//	rebase     Branches → Rebase Current onto Selected（--onto 或不带前导 - 的分支名）
//	abort      中止进行中的合并/变基/拣选/回退
//	cherry-pick 拣选提交
//	revert     生成一条反向提交（Revert Commit）
//	reset      Reset Current Branch to Here（--mode soft/mixed/hard）
//	rename-branch 重命名分支
//	tag        标签：列 / 新建 / --delete / --push
//	remote     远端：列 / add <名> <URL> / remove <名>
//	blame      Annotate：逐行追溯
//	show       一次提交的详情与 diff（--path 单文件）
//	file-log   单个文件的历史
//	compare    两个版本之间的 diff（--to / --path）
//	resolve    解决冲突（--side ours|theirs）
func cmdGit(argv []string) error {
	fs := flag.NewFlagSet("git", flag.ExitOnError)
	message := fs.String("m", "", "提交信息（commit）")
	amend := fs.Bool("amend", false, "修订上一条提交（commit）")
	all := fs.Bool("a", false, "对全部文件操作，不给路径时默认如此（add/unstage）")
	path := fs.String("path", "", "单个文件路径（diff）")
	staged := fs.Bool("staged", false, "看暂存区差异（diff）")
	rebase := fs.Bool("rebase", false, "变基式更新（pull）")
	limit := fs.Int("n", 30, "条数（log）")
	force := fs.Bool("force", false, "强制删除分支（branch -d）")
	create := fs.String("b", "", "新建分支名（branch）")
	merge := fs.String("merge", "", "合并该分支进当前分支（branch）")
	stashAction := fs.String("stash", "", "贮藏动作 push/apply/pop/drop（stash）")
	onto := fs.String("onto", "", "变基目标（rebase）")
	resetMode := fs.String("mode", "", "重置模式 soft/mixed/hard（reset）")
	side := fs.String("side", "", "冲突解决方式 ours/theirs（resolve）")
	rev := fs.String("rev", "", "要检出的提交（checkout） / 标签指向的提交（tag）")
	track := fs.Bool("track", false, "检出远端分支时建立本地跟踪分支（checkout）")
	remoteName := fs.String("remote", "", "远端名（tag/remote，默认 origin）")
	tagDelete := fs.Bool("delete", false, "删除标签（tag）")
	tagPush := fs.Bool("push", false, "推送标签（tag）")
	forcePush := fs.Bool("force-push", false, "强制推送 --force-with-lease（push）")
	pushTags := fs.Bool("tags", false, "连带推送标签（push）")
	blocks := fs.String("blocks", "", "resolve-blocks：每个冲突块的选择，逗号分隔（ours/theirs/both/skip）")
	blocksStage := fs.Bool("stage", true, "resolve-blocks：全部解决后自动 git add")
	from := fs.String("from", "", "起始版本（compare）")
	to := fs.String("to", "", "目标版本（compare；省略 = 和 working tree 比）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return errors.New("用法: runlite git <项目> <status|diff|add|unstage|discard|commit|push|pull|fetch|log|stash|branch|branches|checkout|rebase|abort|cherry-pick|revert|reset|rename-branch|tag|remote|blame|show|file-log|compare|resolve>")
	}
	key, sub := rest[0], rest[1]
	paths := rest[2:]
	if *all {
		paths = nil
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	switch sub {
	case "status", "workspace":
		ws, err := c.GitWorkspace(key)
		if err != nil {
			return err
		}
		fmt.Printf("  分支: %s", ws.Branch)
		if ws.Upstream != "" {
			fmt.Printf(" → %s", ws.Upstream)
			if ws.Ahead > 0 || ws.Behind > 0 {
				fmt.Printf("（领先 %d，落后 %d）", ws.Ahead, ws.Behind)
			}
		}
		fmt.Println()
		if len(ws.Changes) == 0 {
			fmt.Println("  工作区干净")
			return nil
		}
		var stagedRows, unstagedRows []string
		for _, ch := range ws.Changes {
			row := fmt.Sprintf("  %-10s %s", ch.Status, ch.Path)
			if ch.Staged {
				stagedRows = append(stagedRows, row)
			} else {
				unstagedRows = append(unstagedRows, row)
			}
		}
		fmt.Printf("\n  已暂存（%d）:\n", len(stagedRows))
		for _, r := range stagedRows {
			fmt.Println(r)
		}
		if len(stagedRows) == 0 {
			fmt.Println("    （空）")
		}
		fmt.Printf("\n  未暂存（%d）:\n", len(unstagedRows))
		for _, r := range unstagedRows {
			fmt.Println(r)
		}
		if len(unstagedRows) == 0 {
			fmt.Println("    （空）")
		}
		if ws.Conflicts > 0 {
			fmt.Printf("\n  冲突 %d 个：先解决再提交\n", ws.Conflicts)
		}
	case "branches":
		branches, err := c.GitBranches(key)
		if err != nil {
			return err
		}
		if len(branches) == 0 {
			fmt.Println("  没有本地分支")
			return nil
		}
		st, _ := c.GitStatus(key)
		current := st.Branch
		for _, b := range branches {
			mark := "  "
			if b == current {
				mark = "* "
			}
			fmt.Printf("  %s%s\n", mark, b)
		}
	case "checkout":
		if *rev != "" {
			if err := c.GitCheckoutRevision(key, *rev); err != nil {
				return err
			}
			fmt.Printf("  已检出 %s（游离 HEAD，IDEA 的 Checkout Revision）\n", *rev)
			return nil
		}
		if len(rest) < 3 {
			return errors.New("用法: runlite git <项目> checkout <分支> [--track] | --rev <提交>")
		}
		branch := rest[2]
		if *track {
			if err := c.GitCheckoutRemote(key, branch); err != nil {
				return err
			}
			fmt.Printf("  已检出远端分支 %s 并建立本地跟踪\n", branch)
			return nil
		}
		if err := c.GitCheckout(key, branch); err != nil {
			return err
		}
		fmt.Printf("  已切换到 %s\n", branch)
		fmt.Println("  提示：切换后重新识别项目，模块/profile 可能不同，用 runlite status 确认")
	case "add", "stage":
		if err := c.GitStage(key, paths); err != nil {
			return err
		}
		fmt.Printf("  已暂存 %s\n", describePaths(paths))
	case "unstage":
		if err := c.GitUnstage(key, paths); err != nil {
			return err
		}
		fmt.Printf("  已取消暂存 %s\n", describePaths(paths))
	case "discard":
		if len(paths) == 0 {
			return errors.New("discard 必须指定路径：runlite git <项目> discard <文件...>")
		}
		if err := c.GitDiscard(key, paths); err != nil {
			return err
		}
		fmt.Printf("  已回滚 %s\n", describePaths(paths))
	case "commit":
		if err := c.GitCommit(key, *message, *amend); err != nil {
			return err
		}
		fmt.Println("  已提交")
	case "push":
		if *forcePush || *pushTags {
			if err := c.GitPushWith(key, *forcePush, *pushTags); err != nil {
				return err
			}
		} else if err := c.GitPush(key); err != nil {
			return err
		}
		fmt.Println("  已推送")
	case "pull", "update":
		strategy := ""
		if *rebase {
			strategy = "rebase"
		}
		if err := c.GitPull(key, strategy); err != nil {
			return err
		}
		fmt.Println("  已更新")
	case "fetch":
		if err := c.GitFetch(key); err != nil {
			return err
		}
		fmt.Println("  已拉取远端引用")
	case "diff":
		diff, err := c.GitDiff(key, *path, *staged)
		if err != nil {
			return err
		}
		if strings.TrimSpace(diff) == "" {
			fmt.Println("  没有差异")
			return nil
		}
		fmt.Print(diff)
	case "log":
		commits, err := c.GitLog(key, *limit)
		if err != nil {
			return err
		}
		if len(commits) == 0 {
			fmt.Println("  还没有提交")
			return nil
		}
		for _, cm := range commits {
			fmt.Printf("  %s  %s  %-12s %s\n", cm.Hash[:8], cm.Date, cm.Author, cm.Subject)
		}
	case "stash":
		action := *stashAction
		switch action {
		case "":
			if err := c.GitStash(key, "push", "", *message); err != nil {
				return err
			}
			fmt.Println("  已贮藏当前改动")
		case "list":
			stashes, err := c.GitStashes(key)
			if err != nil {
				return err
			}
			if len(stashes) == 0 {
				fmt.Println("  没有贮藏")
				return nil
			}
			for _, s := range stashes {
				fmt.Printf("  %-12s %s\n", s.Ref, s.Message)
			}
		case "apply", "pop", "drop":
			ref := ""
			if len(paths) > 0 {
				ref = paths[0]
			}
			if err := c.GitStash(key, action, ref, ""); err != nil {
				return err
			}
			fmt.Printf("  已 %s %s\n", action, firstNonEmpty(ref, "stash@{0}"))
		default:
			return fmt.Errorf("未知 stash 动作 %q（可用 push/apply/pop/drop/list）", action)
		}
	case "branch":
		switch {
		case *create != "":
			if err := c.GitCreateBranch(key, *create, ""); err != nil {
				return err
			}
			fmt.Printf("  已新建并切换到 %s\n", *create)
		case *merge != "":
			if err := c.GitMerge(key, *merge); err != nil {
				return err
			}
			fmt.Printf("  已合并 %s\n", *merge)
		case len(paths) > 0:
			if err := c.GitDeleteBranch(key, paths[0], *force); err != nil {
				return err
			}
			fmt.Printf("  已删除分支 %s\n", paths[0])
		default:
			return errors.New("用法: runlite git <项目> branch -b <新分支> | --merge <分支> | -d <分支>")
		}
	case "rebase":
		target := *onto
		if target == "" && len(paths) > 0 {
			target = paths[0]
		}
		if target == "" {
			return errors.New("用法: runlite git <项目> rebase <目标分支> | --onto <目标>")
		}
		if err := c.GitRebase(key, target); err != nil {
			return err
		}
		fmt.Printf("  已变基到 %s\n", target)
	case "abort":
		op := ""
		if len(paths) > 0 {
			op = paths[0]
		}
		if err := c.GitAbort(key, op); err != nil {
			return err
		}
		fmt.Println("  已中止（merge/rebase/cherry-pick/revert）")
	case "cherry-pick", "pick":
		if len(paths) == 0 {
			return errors.New("用法: runlite git <项目> cherry-pick <提交...>")
		}
		if err := c.GitCherryPick(key, paths); err != nil {
			return err
		}
		fmt.Printf("  已拣选 %s\n", strings.Join(paths, ", "))
	case "revert":
		if len(paths) == 0 {
			return errors.New("用法: runlite git <项目> revert <提交>")
		}
		if err := c.GitRevert(key, paths[0]); err != nil {
			return err
		}
		fmt.Printf("  已回退 %s（生成一条反向提交）\n", paths[0])
	case "reset":
		if len(paths) == 0 {
			return errors.New("用法: runlite git <项目> reset <提交> [--mode soft|mixed|hard]")
		}
		if err := c.GitReset(key, paths[0], *resetMode); err != nil {
			return err
		}
		fmt.Printf("  已重置到 %s（%s）\n", paths[0], firstNonEmpty(*resetMode, "mixed"))
	case "rename-branch":
		var oldName, newName string
		switch len(paths) {
		case 1:
			newName = paths[0]
		case 2:
			oldName, newName = paths[0], paths[1]
		default:
			return errors.New("用法: runlite git <项目> rename-branch [旧分支] <新分支>")
		}
		if err := c.GitRenameBranch(key, oldName, newName); err != nil {
			return err
		}
		fmt.Printf("  已重命名为 %s\n", newName)
	case "tag":
		if len(paths) == 0 {
			tags, err := c.GitTags(key)
			if err != nil {
				return err
			}
			if len(tags) == 0 {
				fmt.Println("  没有标签")
				return nil
			}
			for _, t := range tags {
				fmt.Printf("  %-24s %-8s %s  %s\n", t.Name, t.Hash, t.Date, t.Subject)
			}
			return nil
		}
		name := paths[0]
		switch {
		case *tagDelete:
			if err := c.GitDeleteTag(key, name); err != nil {
				return err
			}
			fmt.Printf("  已删除标签 %s\n", name)
		case *tagPush:
			if err := c.GitPushTag(key, name, *remoteName); err != nil {
				return err
			}
			fmt.Printf("  已推送标签 %s\n", name)
		default:
			if err := c.GitCreateTag(key, name, *message, *rev); err != nil {
				return err
			}
			fmt.Printf("  已创建标签 %s\n", name)
		}
	case "remote":
		if len(paths) == 0 {
			remotes, err := c.GitRemotes(key)
			if err != nil {
				return err
			}
			if len(remotes) == 0 {
				fmt.Println("  没有配置远端")
				return nil
			}
			for _, rm := range remotes {
				fmt.Printf("  %-12s %s\n", rm.Name, rm.URL)
			}
			return nil
		}
		switch paths[0] {
		case "add":
			if len(paths) < 3 {
				return errors.New("用法: runlite git <项目> remote add <名> <URL>")
			}
			if err := c.GitAddRemote(key, paths[1], paths[2]); err != nil {
				return err
			}
			fmt.Printf("  已添加远端 %s\n", paths[1])
		case "remove", "rm":
			if len(paths) < 2 {
				return errors.New("用法: runlite git <项目> remote remove <名>")
			}
			if err := c.GitRemoveRemote(key, paths[1]); err != nil {
				return err
			}
			fmt.Printf("  已删除远端 %s（只动本地配置）\n", paths[1])
		default:
			return fmt.Errorf("未知 remote 动作 %q（可用 add/remove）", paths[0])
		}
	case "blame":
		p := *path
		if p == "" && len(paths) > 0 {
			p = paths[0]
		}
		if p == "" {
			return errors.New("用法: runlite git <项目> blame <文件>")
		}
		res, err := c.GitBlame(key, p)
		if err != nil {
			return err
		}
		for _, ln := range res.Lines {
			fmt.Printf("  %-8s %-12s %s  %s\n", ln.Hash[:min(8, len(ln.Hash))], ln.Author, ln.Date, ln.Text)
		}
	case "show":
		if len(paths) == 0 {
			return errors.New("用法: runlite git <项目> show <提交> [--path <文件>]")
		}
		detail, err := c.GitCommitDetail(key, paths[0])
		if err != nil {
			return err
		}
		fmt.Printf("  %s  %s  %s\n  %s\n", detail.Hash[:min(8, len(detail.Hash))], detail.Date, detail.Author, detail.Subject)
		for _, f := range detail.Files {
			row := "  " + f.Status
			if f.OldPath != "" {
				row += "  " + f.OldPath + " → " + f.Path
			} else {
				row += "  " + f.Path
			}
			fmt.Println(row)
		}
		diff, err := c.GitCommitDiff(key, paths[0], *path)
		if err != nil {
			return err
		}
		if strings.TrimSpace(diff) != "" {
			fmt.Println()
			fmt.Print(diff)
		}
	case "file-log":
		p := *path
		if p == "" && len(paths) > 0 {
			p = paths[0]
		}
		if p == "" {
			return errors.New("用法: runlite git <项目> file-log <文件> [-n 30]")
		}
		commits, err := c.GitFileLog(key, p, *limit)
		if err != nil {
			return err
		}
		if len(commits) == 0 {
			fmt.Println("  没有该文件的提交历史")
			return nil
		}
		for _, cm := range commits {
			fmt.Printf("  %s  %s  %-12s %s\n", cm.Hash[:min(8, len(cm.Hash))], cm.Date, cm.Author, cm.Subject)
		}
	case "compare":
		start := *from
		if start == "" && len(paths) > 0 {
			start = paths[0]
		}
		if start == "" {
			return errors.New("用法: runlite git <项目> compare <起始版本> [--to <目标版本>] [--path <文件>]")
		}
		diff, err := c.GitCompare(key, start, *to, *path)
		if err != nil {
			return err
		}
		if strings.TrimSpace(diff) == "" {
			fmt.Println("  没有差异")
			return nil
		}
		fmt.Print(diff)
	case "graph":
		nodes, err := c.GitGraph(key, *limit)
		if err != nil {
			return err
		}
		if len(nodes) == 0 {
			fmt.Println("  没有提交")
			return nil
		}
		for _, n := range nodes {
			fmt.Printf("  %-10s %s  %s  %-12s %s %s\n", n.Graph,
				n.Hash[:min(8, len(n.Hash))], n.Date, n.Author, n.Subject, n.Refs)
		}
	case "conflicts":
		if len(paths) == 0 {
			return errors.New("用法: runlite git <项目> conflicts <文件>")
		}
		cf, err := c.GitConflicts(key, paths[0])
		if err != nil {
			return err
		}
		if len(cf.Blocks) == 0 {
			fmt.Println("  没有冲突标记")
			return nil
		}
		fmt.Printf("  %d 个冲突块（%s）\n", len(cf.Blocks), cf.Path)
		for _, b := range cf.Blocks {
			fmt.Printf("\n  #%d 第 %d 行  我方=%s 对方=%s\n", b.Index+1, b.Line,
				firstNonEmpty(b.OursLabel, "HEAD"), firstNonEmpty(b.TheirsLabel, "合并分支"))
			printBlock("我方", b.Ours)
			if b.HasBase {
				printBlock("base", b.Base)
			}
			printBlock("对方", b.Theirs)
		}
		fmt.Println("\n  逐块解决: runlite git <项目> resolve-blocks <文件> --blocks ours,theirs,...")
	case "resolve-blocks":
		if len(paths) == 0 || strings.TrimSpace(*blocks) == "" {
			return errors.New("用法: runlite git <项目> resolve-blocks <文件> --blocks ours,theirs,...")
		}
		choices := strings.Split(*blocks, ",")
		cf, err := c.GitResolveBlocks(key, paths[0], choices, *blocksStage)
		if err != nil {
			return err
		}
		if n := len(cf.Blocks); n > 0 {
			fmt.Printf("  已写入；还剩 %d 个冲突块（用 skip 保留的会留在这里）\n", n)
			return nil
		}
		if *blocksStage {
			fmt.Println("  已解决全部冲突并暂存")
			return nil
		}
		fmt.Println("  已解决全部冲突（未暂存，用 git add 手动加入）")
	case "resolve":
		if len(paths) == 0 {
			return errors.New("用法: runlite git <项目> resolve --side ours|theirs <文件...>")
		}
		if err := c.GitResolve(key, paths, *side); err != nil {
			return err
		}
		fmt.Printf("  已按 %s 解决 %s\n", firstNonEmpty(*side, "ours"), strings.Join(paths, ", "))
	default:
		return fmt.Errorf("未知 git 子命令 %q（支持 status/diff/add/unstage/discard/commit/push/pull/fetch/log/stash/branch/branches/checkout/rebase/abort/cherry-pick/revert/reset/rename-branch/tag/remote/blame/show/file-log/compare/graph/conflicts/resolve-blocks/resolve）", sub)
	}
	return nil
}

// describePaths 把路径列表说成一句人话：空列表表示"全部"。
func describePaths(paths []string) string {
	if len(paths) == 0 {
		return "全部改动"
	}
	return strings.Join(paths, ", ")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// cmdProfiles 显示项目可用的 Spring profiles。
func cmdProfiles(argv []string) error {
	fs := flag.NewFlagSet("profiles", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite profiles <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	resp, err := c.Profiles(key)
	if err != nil {
		return err
	}
	if len(resp.Profiles) == 0 {
		fmt.Println("  没有检测到 application-*.yaml，无可用 profiles")
		return nil
	}
	fmt.Printf("  默认: %s\n", resp.DefaultProfile)
	fmt.Println("  可用 profiles:")
	for _, p := range resp.Profiles {
		mark := "  "
		if p == resp.DefaultProfile {
			mark = "* "
		}
		fmt.Printf("  %s%s\n", mark, p)
	}
	fmt.Println("  切换: runlite start <项目> -- 已使用 profile 的可直接改配置里的 profile 字段")
	return nil
}

// cmdFailure 提取最近一次运行失败的根因摘要。
func cmdFailure(argv []string) error {
	fs := flag.NewFlagSet("failure", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite failure <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	reason, err := c.FailureReason(key)
	if err != nil {
		return err
	}
	if reason == "" {
		fmt.Println("  没有失败日志可分析（项目可能没启动过，或启动成功）")
		return nil
	}
	fmt.Println("  失败根因:")
	fmt.Println("  " + reason)
	return nil
}

// cmdFiles 列出项目文件树。
func cmdFiles(argv []string) error {
	fs := flag.NewFlagSet("files", flag.ExitOnError)
	depth := fs.Int("d", 2, "递归深度")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite files <项目> [路径]")
	}
	rel := fs.Arg(1)
	c, err := client(true)
	if err != nil {
		return err
	}
	entries, err := c.ListFiles(key, rel, *depth)
	if err != nil {
		return err
	}
	printTree(entries, 0)
	return nil
}

// cmdView 查看项目里的文件内容。
func cmdView(argv []string) error {
	fs := flag.NewFlagSet("view", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	rel := fs.Arg(1)
	if key == "" || rel == "" {
		return errors.New("缺少项目或文件：runlite view <项目> <文件路径>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	content, err := c.ReadFile(key, rel)
	if err != nil {
		return err
	}
	fmt.Print(content)
	return nil
}

// cmdEdit 编辑项目里的文件。默认用 $EDITOR 或系统默认编辑器打开，
// 保存后写回项目目录。带 -e 指定编辑器。
func cmdEdit(argv []string) error {
	fs := flag.NewFlagSet("edit", flag.ExitOnError)
	editor := fs.String("e", "", "编辑器命令（默认 $EDITOR 或记事本）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	rel := fs.Arg(1)
	if key == "" || rel == "" {
		return errors.New("缺少项目或文件：runlite edit <项目> <文件路径>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	content, err := c.ReadFile(key, rel)
	if err != nil {
		return err
	}
	// 用临时文件打开编辑器
	tmp, err := os.CreateTemp("", "runlite-edit-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()

	ed := *editor
	if ed == "" {
		ed = os.Getenv("EDITOR")
	}
	if ed == "" {
		if os.Getenv("WINDIR") != "" {
			ed = "notepad"
		} else {
			ed = "vi"
		}
	}
	cmd := exec.Command(ed, tmpPath)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("编辑器执行失败: %w", err)
	}
	// 读回修改后的内容
	modified, err := os.ReadFile(tmpPath)
	if err != nil {
		return err
	}
	if err := c.WriteFile(key, rel, string(modified)); err != nil {
		return err
	}
	fmt.Printf("  已保存 %s\n", rel)
	return nil
}

// printTree 递归打印文件树。
func printTree(entries []*fsutil.Entry, depth int) {
	for _, e := range entries {
		indent := strings.Repeat("  ", depth)
		if e.IsDir {
			fmt.Printf("%s%s/\n", indent, e.Name)
			if len(e.Children) > 0 {
				printTree(e.Children, depth+1)
			}
		} else {
			fmt.Printf("%s%s\n", indent, e.Name)
		}
	}
}

// cmdEffects 列出最近的文件效果（可撤回栈），新的在前。
// --path 按路径前缀过滤（如 src/ 只看 src/ 下的效果）；--all 跨项目总览——
// 看所有项目最近改过哪些文件，不再要求先选定一个项目。
// export/import 子命令负责效果栈的跨设备搬运（见 cmdEffectsExport/cmdEffectsImport）。
// 关键字优先匹配：`effects export ...` 走导出子命令，项目名叫 export 的用户
// 需要用 id 或目录指定（daemon 会明确报"未找到项目"而不是猜）。
func cmdEffects(argv []string) error {
	if len(argv) > 0 && (argv[0] == "export" || argv[0] == "import") {
		rest := argv[1:]
		if argv[0] == "export" {
			return cmdEffectsExport(rest)
		}
		return cmdEffectsImport(rest)
	}
	fs := flag.NewFlagSet("effects", flag.ExitOnError)
	n := fs.Int("n", 10, "列出最近多少条")
	path := fs.String("path", "", "路径前缀过滤（如 src/）")
	all := fs.Bool("all", false, "跨项目总览：列出所有项目的最近效果")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	// --all 是跨项目总览，不接受项目名；多余的位置参数要么说明用户
	// 混淆了两种用法，要么是想过滤某个项目——静默忽略会误导。
	// 放在 client(true) 之前：参数写错不该先去连 daemon。
	if *all && fs.NArg() > 0 {
		return fmt.Errorf("--all 是跨项目总览，不接受项目名 %q；看单个项目用 runlite effects <项目>", fs.Arg(0))
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	if *all {
		return effectsOverview(c, *n, *path)
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite effects <项目>；看所有项目用 --all")
	}
	es, err := c.EffectsPath(key, *n, *path)
	if err != nil {
		return err
	}
	filterNote := ""
	if *path != "" {
		filterNote = "（路径前缀 " + *path + "）"
	}
	if len(es.Effects) == 0 {
		fmt.Println("没有可撤回的文件效果" + filterNote + "（GUI/CLI 编辑或删除文件后才会记录）")
	} else {
		fmt.Println("最近的文件效果" + filterNote + "（新的在前）：")
		for _, e := range es.Effects {
			kind := "写"
			if e.Kind == effects.KindDelete {
				kind = "删"
			}
			mode := "新建"
			if e.HadTarget {
				mode = "覆盖"
			}
			warn := ""
			if len(es.Conflicts[e.Seq]) > 0 {
				warn = "  ⚠ 撤它会顶掉后写的同路径（乱序撤回不保证精确）"
			}
			fmt.Printf("  #%d  %s %s  %s（%s）%s\n", e.Seq, kind, e.Path, e.At.Local().Format("01-02 15:04:05"), mode, warn)
		}
	}
	if len(es.Redo) > 0 {
		fmt.Println("可重做" + filterNote + "（最近撤回的在前）：")
		for _, e := range es.Redo {
			fmt.Printf("  #%d  %s %s\n", e.Seq, e.Kind, e.Path)
		}
	}
	fmt.Println("撤回最近一次：runlite revert <项目>；乱序撤回：runlite revert <项目> --seq N")
	return nil
}

// effectsOverview 渲染跨项目效果总览。每条带项目名——总览的全部意义就是
// "哪个项目最近改了什么"，不带项目名的合并列表没有用。
func effectsOverview(c *api.Client, n int, path string) error {
	res, err := c.AllEffects(n, path)
	if err != nil {
		return err
	}
	filterNote := ""
	if path != "" {
		filterNote = "（路径前缀 " + path + "）"
	}
	if len(res.Effects) == 0 {
		fmt.Println("所有项目都没有记录的文件效果" + filterNote)
		return nil
	}
	fmt.Println("所有项目的最近效果" + filterNote + "（新的在前）：")
	for _, e := range res.Effects {
		kind := "写"
		if e.Kind == effects.KindDelete {
			kind = "删"
		}
		fmt.Printf("  [%s] #%d %s %s  %s\n", e.ProjectName, e.Seq, kind, e.Path, e.At.Local().Format("01-02 15:04:05"))
	}
	fmt.Println("撤回：runlite revert <项目> [--seq N]（编号是项目内的，总览里先看列名）")
	return nil
}

// cmdEffectsExport 导出项目效果归档到本地文件。归档含效果栈、重做栈与全部
// 备份载荷（带 sha256 清单），可在另一台设备导入后继续撤回/重做。
func cmdEffectsExport(argv []string) error {
	fs := flag.NewFlagSet("effects export", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	out := fs.Arg(1)
	if key == "" || out == "" {
		return errors.New("用法：runlite effects export <项目> <归档.zip>")
	}
	if !strings.HasSuffix(strings.ToLower(out), ".zip") {
		return fmt.Errorf("归档文件应以 .zip 结尾，实得 %q", out)
	}
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("归档文件已存在，拒绝覆盖：%s", out)
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	data, err := c.ExportEffectsArchive(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, data, 0o600); err != nil {
		return fmt.Errorf("写归档文件: %w", err)
	}
	fmt.Printf("已导出 %s 的效果归档：%s（%d KB）\n", key, out, len(data)/1024)
	fmt.Println("在另一台设备导入：runlite effects import <归档.zip> --project <目标项目>")
	return nil
}

// cmdEffectsImport 从归档导入效果到目标项目。归档里的源项目信息只作展示；
// 效果与备份一律映射到 --project 指定的目标项目（ProjectID 重写）。
// 目标已有效果栈时默认拒绝（Seq 会撞、备份互相覆盖），--replace 显式覆盖。
func cmdEffectsImport(argv []string) error {
	fs := flag.NewFlagSet("effects import", flag.ExitOnError)
	project := fs.String("project", "", "目标项目（id、id 前缀、名字或目录）")
	replace := fs.Bool("replace", false, "目标项目已有效果栈时清空后导入（默认拒绝）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	archive := fs.Arg(0)
	if archive == "" {
		return errors.New("用法：runlite effects import <归档.zip> --project <目标项目> [--replace]")
	}
	if *project == "" {
		return errors.New("缺少 --project：导入必须指定效果要映射到的目标项目")
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		return fmt.Errorf("读归档: %w", err)
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	rep, err := c.ImportEffectsArchive(*project, data, *replace)
	if err != nil {
		var he *api.HTTPError
		if errors.As(err, &he) {
			switch {
			case he.IsCode(api.CodeTargetNotEmpty):
				return fmt.Errorf("%s（确认要覆盖的话加 --replace）", he.Message)
			case he.IsCode(api.CodeArchiveInvalid):
				return fmt.Errorf("归档无效：%s", he.Message)
			}
		}
		return err
	}
	action := "导入"
	if rep.Replaced {
		action = "替换导入"
	}
	fmt.Printf("已%s %d 条效果、%d 条重做记录（备份 %d 个文件，共 %d KB）\n",
		action, rep.EffectCount, rep.RedoCount, rep.FileCount, rep.Bytes/1024)
	if rep.SourceName != "" {
		fmt.Printf("来源项目：%s\n", rep.SourceName)
	}
	fmt.Println("撤回/重做语义不变：runlite revert <项目> [--seq N] / runlite redo <项目>")
	return nil
}

// cmdRevert 撤回文件效果：写的逆是恢复旧内容/删掉新建，删的逆是放回备份；
// 执行成功才出栈，失败时磁盘保持原样。默认 LIFO（撤栈顶），--seq N 乱序撤第 N 条，
// --seq N,M 批量撤多条（按编号从大到小逐条撤，任一条失败即停并报告已撤到哪）。
// --force 跳过冲突检查：乱序撤回会覆盖后写的同路径效果时，默认 409 拒绝并提示
// "先撤 #N"；确认要覆盖再加 --force。
func cmdRevert(argv []string) error {
	fs := flag.NewFlagSet("revert", flag.ExitOnError)
	seq := fs.String("seq", "", "撤回指定编号的效果：N = 乱序撤第 N 条（0 = 最近一次，LIFO）；N,M,... = 批量撤多条")
	force := fs.Bool("force", false, "乱序撤回会覆盖后写的同路径效果时，强制撤回（默认拒绝）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite revert <项目> [--seq N | --seq N,M,...] [--force]")
	}
	c, err := client(true)
	if err != nil {
		return err
	}

	// 批量：--seq 里带逗号就是列表。降序撤（先撤较新的），让逆操作作用在更接近
	// 该效果发生时的状态上，与 TUI 的批量撤回同一条规则。
	if strings.Contains(*seq, ",") {
		return revertBatch(c, key, *seq, *force)
	}

	var seqN int64
	if *seq != "" {
		seqN, err = strconv.ParseInt(*seq, 10, 64)
		if err != nil {
			return fmt.Errorf("--seq 必须是编号或逗号分隔的编号列表，实得 %q", *seq)
		}
	}
	res, err := c.RevertForce(key, seqN, *force)
	if err != nil {
		return revertErrHint(err)
	}
	action := "恢复旧内容"
	if res.Reverted.Kind == effects.KindDelete {
		action = "放回被删内容"
	} else if !res.Reverted.HadTarget {
		action = "删除新建文件"
	}
	fmt.Printf("已撤回 #%d %s（%s）；剩余 %d 条\n", res.Reverted.Seq, res.Reverted.Path, action, res.Remaining)
	if len(res.Redo) > 0 {
		fmt.Printf("可重做 %d 条，最近一条 #%d %s；重做：runlite redo %s\n", len(res.Redo), res.Redo[0].Seq, res.Redo[0].Path, key)
	} else {
		fmt.Println("没有可重做的效果")
	}
	return nil
}

// revertBatch 批量撤回逗号分隔的编号列表。逐条走 /revert（与服务端保持单条原子性），
// 按 Seq 从大到小撤；编号重复或非法直接拒绝，避免撤一半才发现参数写错。
// force 透传给服务端；默认遇到冲突会停下并提示先撤新的。
func revertBatch(c *api.Client, key, spec string, force bool) error {
	seqs, err := parseSeqSpec(spec)
	if err != nil {
		return err
	}
	undone, err := revertAll(c, key, seqs, force)
	if err != nil {
		return err
	}
	fmt.Printf("共撤回 %d 条：%v\n", len(undone), undone)
	if n, err := c.Effects(key, 1); err == nil && n != nil {
		if len(n.Redo) > 0 {
			fmt.Printf("可重做 %d 条；重做：runlite redo %s\n", len(n.Redo), key)
		}
	}
	return nil
}

// parseSeqSpec 解析 "--seq 3,1,2" 这样的编号列表；规则收在 effects.ParseSeqList
// 里与 GUI 共享（每项正整数、不得重复、返回降序），这里只做转发。
func parseSeqSpec(spec string) ([]int64, error) {
	return effects.ParseSeqList(spec)
}

// revertErrHint 把撤回错误翻译成可操作的提示。409 冲突是最需要引导的一类：
// 服务端已经说了"先撤 #N"，CLI 只需补一句"加 --force 可强制"。
//
// 注意错误经过 HTTP 边界后已是 *api.HTTPError，errors.Is(err, effects.ErrEmpty)
// 永远不成立——空栈只能按消息文本判断（daemon 的 writeErr 把 err.Error() 放进
// JSON 的 error 字段）。别在这里假装还能拿到服务端的错误类型。
func revertErrHint(err error) error {
	if isEmptyStackErr(err) {
		return errors.New("没有可撤回的文件效果")
	}
	var he *api.HTTPError
	if errors.As(err, &he) && (he.IsCode(api.CodeConflict) || he.StatusCode == http.StatusConflict) {
		return fmt.Errorf("%s（确认要覆盖的话加 --force）", he.Message)
	}
	return err
}

// isEmptyStackErr 判断 daemon 返回的空**撤回**栈错误。优先用机器可读 code
// （api.CodeEmptyStack）；连旧 daemon、没有 code 字段时，按文案兜底。
// 重做栈空用 api.CodeEmptyRedo / effects.ErrEmptyRedo，由 cmdRedo 单独判断。
func isEmptyStackErr(err error) bool {
	if err == nil {
		return false
	}
	var he *api.HTTPError
	if errors.As(err, &he) && he.IsCode(api.CodeEmptyStack) {
		return true
	}
	if errors.Is(err, effects.ErrEmpty) {
		return true // 本地直连时的兜底
	}
	return strings.Contains(err.Error(), effects.ErrEmpty.Error())
}

// isNotRunningErr 判断"项目本来就没在跑"。stop 在脚本里的语义是"确保停下来"，
// 这类错误不该被打成警告。优先 code，旧 daemon 按文案兜底。
func isNotRunningErr(err error) bool {
	if err == nil {
		return false
	}
	var he *api.HTTPError
	if errors.As(err, &he) && he.IsCode(api.CodeNotRunning) {
		return true
	}
	if errors.Is(err, proc.ErrNotRunning) {
		return true
	}
	return strings.Contains(err.Error(), "没有在运行") || strings.Contains(err.Error(), "还没有运行记录")
}

// revertAll 逐条撤回 seqs，返回实际撤掉的编号（按撤回次序）。任一条失败立即停止
// 并返回带"已撤 N 条"的错误——批量操作必须交代进度，不能让用户猜撤到哪了。
// 撞冲突时额外给出"还剩哪些、怎么 --force 重试"：前 i 条已经真的撤掉了，
// 让用户拿原始列表重试会对着不存在的编号报错。
func revertAll(c *api.Client, key string, seqs []int64, force bool) ([]int64, error) {
	var undone []int64
	for i, n := range seqs {
		res, err := c.RevertForce(key, n, force)
		if err != nil {
			msg := fmt.Sprintf("批量撤回在第 %d 条后停止：%v（已撤 %d 条：%v，还剩 %v）", n, err, len(undone), undone, seqs[i:])
			var he *api.HTTPError
			if errors.As(err, &he) && (he.IsCode(api.CodeConflict) || he.StatusCode == http.StatusConflict) {
				msg += fmt.Sprintf("；确认要覆盖就重试剩下的：runlite revert %s --seq %s --force",
					key, joinInts(seqs[i:]))
			}
			return undone, errors.New(msg)
		}
		action := "恢复旧内容"
		if res.Reverted.Kind == effects.KindDelete {
			action = "放回被删内容"
		} else if !res.Reverted.HadTarget {
			action = "删除新建文件"
		}
		fmt.Printf("已撤回 #%d %s（%s）\n", res.Reverted.Seq, res.Reverted.Path, action)
		undone = append(undone, res.Reverted.Seq)
	}
	return undone, nil
}

// joinInts 把编号列表拼成 "3,1" 形式（CLI 提示里用）。
func joinInts(seqs []int64) string {
	parts := make([]string, len(seqs))
	for i, s := range seqs {
		parts[i] = strconv.FormatInt(s, 10)
	}
	return strings.Join(parts, ",")
}

// cmdRedo 重做最近一次被撤回的效果：对它再次应用正向操作（写 -> 恢复新内容，
// 删 -> 再删一次），并按编号插回效果栈。
func cmdRedo(argv []string) error {
	fs := flag.NewFlagSet("redo", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	key := fs.Arg(0)
	if key == "" {
		return errors.New("缺少项目：runlite redo <项目>")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	res, err := c.Redo(key)
	if err != nil {
		// 优先机器可读 code；旧 daemon 没有 code 时按文案兜底。
		var he *api.HTTPError
		if (errors.As(err, &he) && he.IsCode(api.CodeEmptyRedo)) ||
			strings.Contains(err.Error(), effects.ErrEmptyRedo.Error()) {
			return errors.New(effects.ErrEmptyRedo.Error())
		}
		return err
	}
	fmt.Printf("已重做 #%d %s（%s）；剩余 %d 条\n", res.Redoed.Seq, res.Redoed.Path, redoAction(res.Redoed), res.Remaining)
	return nil
}

func redoAction(e effects.Effect) string {
	if e.Kind == effects.KindDelete {
		return "再次删除"
	}
	return "恢复新内容"
}

func printJSON(v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(raw))
	return nil
}

// parseFlags 允许把选项写在位置参数之后（`runlite add . --cmd "..."`）。
// 标准库 flag 遇到第一个非选项就停止，这里按 FlagSet 自身的定义重排：
// 布尔型不吃后续值，其余的吃掉一个值 —— 元数由定义决定，不靠猜。
func parseFlags(fs *flag.FlagSet, argv []string) error {
	var flags, positional []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			positional = append(positional, argv[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			positional = append(positional, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		if !strings.Contains(name, "=") {
			f := fs.Lookup(name)
			if f != nil && !isBoolFlag(f) && i+1 < len(argv) {
				flags = append(flags, a, argv[i+1])
				i++
				continue
			}
		}
		flags = append(flags, a)
	}
	return fs.Parse(append(flags, positional...))
}

func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

func humanDur(d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm%02ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

// cmdMCP 让 Agent 用 MCP 直接驱动 daemon。协议走 stdin/stdout，
// 提示与故障信息一律走 stderr——stdout 里混进一行中文就够客户端解析失败一次。
func cmdMCP(argv []string) error {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "runlite mcp: 已接上 daemon，等待 JSON-RPC 消息（每行一条）")
	return mcp.Serve(os.Stdin, os.Stdout, c)
}

// printBlock 打印冲突块的一侧，超过 8 行就截断——终端里看的是取舍，不是全量 diff。
func printBlock(label, text string) {
	fmt.Println("    " + label + ":")
	if strings.TrimSpace(text) == "" {
		fmt.Println("      （空）")
		return
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if i >= 8 {
			fmt.Printf("      …（共 %d 行）\n", len(lines))
			return
		}
		fmt.Println("      " + l)
	}
}
