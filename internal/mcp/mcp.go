// Package mcp 把 runlite 以 MCP（JSON-RPC 2.0 over stdio）面暴露给 Agent。
// 它自己不持有状态：所有动作都转给 daemon 的 HTTP 面，事实源仍然只有一个。
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"runlite/internal/api"
	"runlite/internal/effects"
	"runlite/internal/env"
	"runlite/internal/git"
	"runlite/internal/ide"
	"runlite/internal/proc"
	"runlite/internal/project"
	"runlite/internal/service"
)

// ProtocolVersion 是与主流 Agent 协商时回落的版本；客户端要别的版本时原样回它要的，
// 只在它没给版本号时落到这个值。
const ProtocolVersion = "2024-11-05"

const serverName = "runlite"

// serverVersion mirrors the API's Version constant — one source of truth, so
// bumping the version does not leave the MCP serverInfo behind.
const serverVersion = api.Version

// Backend 是 *api.Client 提供的那组动作；单测用它做替身。
type Backend interface {
	Projects() ([]api.ProjectView, error)
	Project(key string) (api.ProjectView, error)
	Start(key string, req service.StartRequest, wait bool) (*proc.Run, error)
	// Build 跑一次性打包（package / build / jib），返回会结束的那次运行。
	Build(key, target string, wait bool) (*proc.Run, error)
	Stop(key string, force bool) (*proc.Run, error)
	Logs(key string, n, since int, grep string) (*api.LogsResponse, error)
	Add(req service.AddRequest) (api.ProjectView, error)
	Remove(key string) error
	Doctor() (*env.Report, error)
	// Effects 拉效果栈与重做栈；Revert/Redo 与 GUI/CLI/TUI 走同一条 HTTP 面。
	// EffectsPath 是按路径前缀过滤的版本（空路径 = 不过滤）。
	Effects(key string, limit int) (*api.EffectsResponse, error)
	EffectsPath(key string, limit int, path string) (*api.EffectsResponse, error)
	AllEffects(limit int, path string) (*api.AllEffectsResponse, error)
	RevertForce(key string, seq int64, force bool) (*api.RevertResponse, error)
	Redo(key string) (*api.RedoResponse, error)
	// ExportEffectsArchive 取归档字节；ImportEffectsArchive 上传归档。
	// MCP 工具只在本地路径间搬运归档——协议里传二进制既别扭又占上下文。
	ExportEffectsArchive(key string) ([]byte, error)
	ImportEffectsArchive(key string, data []byte, replace bool) (*effects.ImportReport, error)
	// Git：与 IDEA 的 Git 工具窗口同一套动作，Agent 用它读改动、暂存、提交、推送。
	GitWorkspace(key string) (*git.Workspace, error)
	GitStage(key string, paths []string) error
	GitUnstage(key string, paths []string) error
	GitDiscard(key string, paths []string) error
	GitCommit(key, message string, amend bool) error
	GitPush(key string) error
	GitPull(key, strategy string) error
	GitDiff(key, path string, staged bool) (string, error)
	GitLog(key string, n int) ([]git.CommitEntry, error)
	GitStashes(key string) ([]git.StashEntry, error)
	GitStash(key, action, ref, message string) error
	GitCreateBranch(key, name, startPoint string) error
	GitCheckout(key, branch string) error
	GitBranches(key string) ([]string, error)
	// Git 工具窗口其余动作：与 IDEA 的 Branches / Log / Annotate 一一对应。
	GitPushWith(key string, force, tags bool) error
	GitRebase(key, onto string) error
	GitAbort(key, operation string) error
	GitCherryPick(key string, commits []string) error
	GitRevert(key, commit string) error
	GitReset(key, revision, mode string) error
	GitRenameBranch(key, oldName, newName string) error
	GitTags(key string) ([]git.TagEntry, error)
	GitCreateTag(key, name, message, revision string) error
	GitDeleteTag(key, name string) error
	GitPushTag(key, name, remote string) error
	GitRemotes(key string) ([]git.RemoteEntry, error)
	GitAddRemote(key, name, url string) error
	GitRemoveRemote(key, name string) error
	GitBlame(key, path string) (*git.BlameResult, error)
	GitCommitDetail(key, hash string) (*git.CommitDetail, error)
	GitCommitDiff(key, hash, path string) (string, error)
	GitFileLog(key, path string, n int) ([]git.CommitEntry, error)
	GitCompare(key, from, to, path string) (string, error)
	GitResolve(key string, paths []string, side string) error
	GitGraph(key string, limit int) ([]git.GraphNode, error)
	// IDE 层：Spring 语义模型 / 诊断 / 补全。
	IDEModel(key string) (*ide.Model, error)
	IDECheck(key string) ([]ide.Check, error)
	IDEComplete(key string, req ide.CompletionRequest) ([]ide.CompletionItem, error)
	// Java 语义：jdtls 的定义/引用与悬停。
	JavaDefinition(key string, req ide.PositionRequest) ([]ide.Location, error)
	JavaHover(key string, req ide.PositionRequest) (*ide.Hover, error)
	// 测试运行：跑项目自己的 test 任务并解析 JUnit 报告。
	RunTests(key, filter string) (*service.TestOutcome, error)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

const (
	codeParseError  = -32700
	codeInvalidReq  = -32600
	codeNoMethod    = -32601
	codeBadParams   = -32602
	codeInternalErr = -32603
)

// maxLine caps one input line at 4MB. An oversized line is discarded with a
// parse-error reply instead of killing the server: a bufio.Scanner stops at
// the first over-limit line and its ErrTooLong would propagate out of Serve,
// ending the whole MCP process — one fat message took the server down.
const maxLine = 4 << 20

// errLineTooLong marks a line that exceeded maxLine and was discarded.
var errLineTooLong = errors.New("input line too long")

// readLine reads one newline-terminated line, dropping any line longer than
// maxLine. It returns (line, true, nil) for a normal line, (nil, true,
// errLineTooLong) when the current line was too long, and (nil, false, err)
// at end of input (err is io.EOF, or a read failure).
func readLine(br *bufio.Reader) (line []byte, ok bool, err error) {
	var buf []byte
	for {
		chunk, rerr := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		switch rerr {
		case nil:
			return buf, true, nil
		case bufio.ErrBufferFull:
			if len(buf) > maxLine {
				// Discard the remainder of the oversized line, then report it.
				for {
					if _, derr := br.ReadSlice('\n'); derr == nil {
						break
					} else if derr != bufio.ErrBufferFull {
						break // EOF or a real error: end of input
					}
				}
				return nil, true, errLineTooLong
			}
			continue
		case io.EOF:
			if len(buf) > 0 {
				return buf, true, nil // last line without a trailing newline
			}
			return nil, false, io.EOF
		default:
			return nil, false, rerr
		}
	}
}

// Serve 逐行读 stdin、逐行写 stdout，直到输入结束（Agent 关掉管道就是退出信号）。
// stderr 留给人/日志，不参与协议。
func Serve(in io.Reader, out io.Writer, b Backend) error {
	br := bufio.NewReaderSize(in, 64*1024)
	enc := json.NewEncoder(out)
	for {
		line, ok, err := readLine(br)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				// The line was never read, so there is no id to answer: send a
				// bare parse error and keep serving the rest of the stream.
				resp := rpcResponse{JSONRPC: "2.0",
					Error: &rpcError{Code: codeParseError, Message: "输入行超过长度上限，已丢弃"}}
				if err := enc.Encode(resp); err != nil {
					return err
				}
				continue
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if !ok {
			return nil
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		resp, reply := handle(line, b)
		if !reply {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
}

func handle(raw []byte, b Backend) (rpcResponse, bool) {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: codeParseError, Message: "不是合法的 JSON-RPC 消息"}}, true
	}
	hasID := len(req.ID) > 0 && string(req.ID) != "null"
	if req.JSONRPC != "2.0" {
		if !hasID {
			return rpcResponse{}, false
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID,
			Error: &rpcError{Code: codeInvalidReq, Message: `缺 "jsonrpc":"2.0"`}}, true
	}
	// 通知（没有 id）不允许回包，否则客户端会把响应错认成上一条请求的结果。
	if !hasID {
		return rpcResponse{}, false
	}
	switch req.Method {
	case "initialize":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: initialize(req.Params)}, true
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}, true
	case "tools/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": toolList()}}, true
	case "tools/call":
		res, err := callTool(b, req.Params)
		if err != nil {
			var pe *paramError
			if isParam(err, &pe) {
				return rpcResponse{JSONRPC: "2.0", ID: req.ID,
					Error: &rpcError{Code: codeBadParams, Message: err.Error()}}, true
			}
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: errorContent(err)}, true
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res}, true
	default:
		return rpcResponse{JSONRPC: "2.0", ID: req.ID,
			Error: &rpcError{Code: codeNoMethod, Message: "未知方法: " + req.Method}}, true
	}
}

func initialize(params json.RawMessage) map[string]any {
	version := ProtocolVersion
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(params, &p) == nil && p.ProtocolVersion != "" {
		version = p.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": serverName, "version": serverVersion},
	}
}

// paramError 区分"参数不对"（协议层错误）与"项目起不来"（工具结果里的 isError）。
// Agent 靠这两者的差别决定是改参数还是去查日志。
type paramError struct{ msg string }

func (e *paramError) Error() string { return e.msg }

func isParam(err error, target **paramError) bool {
	if pe, ok := err.(*paramError); ok {
		*target = pe
		return true
	}
	return false
}

type tool struct {
	name        string
	description string
	required    []string
	props       map[string][]string
	call        func(b Backend, args map[string]any) (string, error)
}

func obj(v any) string {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(raw)
}

func text(content string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": content}}, "isError": isError}
}

func errorContent(err error) map[string]any {
	return text("失败: "+err.Error(), true)
}

var tools = []tool{
	{
		name:        "list_projects",
		description: "列出本机已注册的项目及其当前状态（正在跑/上次结果）。",
		props:       map[string][]string{},
		call: func(b Backend, _ map[string]any) (string, error) {
			ps, err := b.Projects()
			if err != nil {
				return "", err
			}
			rows := make([]map[string]any, 0, len(ps))
			for _, p := range ps {
				row := map[string]any{"id": p.ID, "name": p.Name, "dir": p.Dir, "kind": p.Kind,
					"active": p.Active, "configs": configIDs(p.Configs)}
				if p.Run != nil {
					row["state"] = string(p.Run.State)
					row["pid"] = p.Run.PID
					row["port"] = p.Run.Port
					row["reason"] = p.Run.Reason
				}
				rows = append(rows, row)
			}
			return obj(rows), nil
		},
	},
	{
		name:        "add_project",
		description: "注册一个目录为可启动项目。给了 cmd 就按 exec 注册，否则自动检测。",
		required:    []string{"dir"},
		props: map[string][]string{
			"dir":     {"string", "项目绝对路径"},
			"name":    {"string", "显示名，默认取构建文件里的名字"},
			"cmd":     {"string", "跳过检测，直接指定启动命令行"},
			"profile": {"string", "spring.profiles.active / NODE_ENV"},
			"port":    {"integer", "覆盖自动探测的端口"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			port, err := intArg(args, "port")
			if err != nil {
				return "", err
			}
			v, err := b.Add(service.AddRequest{
				Dir:     strArg(args, "dir"),
				Name:    strArg(args, "name"),
				Cmd:     strArg(args, "cmd"),
				Profile: strArg(args, "profile"),
				Port:    port,
			})
			if err != nil {
				return "", err
			}
			return obj(v), nil
		},
	},
	{
		name:        "start_project",
		description: "启动项目。默认等到就绪（就绪靠启动日志或端口监听判定），大项目首次启动可能要两三分钟。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"config":  {"string", "启动配置 id，默认用项目的当前配置"},
			"wait":    {"boolean", "false 时立即返回 starting"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			r, err := b.Start(key, service.StartRequest{Key: key, Config: strArg(args, "config")}, boolArg(args, "wait", true))
			if err != nil {
				return "", err
			}
			return obj(runView(r)), nil
		},
	},
	{
		name:        "build_project",
		description: "执行一次性打包：有 jib 插件走 jib（推镜像），否则 package/build。打包不是常驻服务，退出码 0 即成功。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"target":  {"string", "jib / package / build / 模块路径；默认优先 jib"},
			"wait":    {"boolean", "默认 false 立即返回；true 等到打包结束"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			r, err := b.Build(key, strArg(args, "target"), boolArg(args, "wait", false))
			if err != nil {
				return "", err
			}
			return obj(runView(r)), nil
		},
	},
	{
		name:        "stop_project",
		description: "确保项目停下来。项目本来没在跑也算成功，结果里说明是重复操作。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"force":   {"boolean", "默认 true：直接结束进程树（本机没有优雅停下的通道）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			r, err := b.Stop(key, boolArg(args, "force", true))
			if err != nil {
				return "", err
			}
			return obj(runView(r)), nil
		},
	},
	{
		name:        "project_status",
		description: "查一个项目的详情：配置清单、当前或上次运行的状态、pid、端口、日志路径。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			v, err := b.Project(key)
			if err != nil {
				return "", err
			}
			return obj(v), nil
		},
	},
	{
		name:        "read_logs",
		description: "取项目最近日志的尾部，可用正则过滤。排查启动失败先看这个。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"lines":   {"integer", "取最后多少行，默认 200"},
			"grep":    {"string", "按正则过滤"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			n, err := intArg(args, "lines")
			if err != nil {
				return "", err
			}
			if n == 0 {
				n = 200
			}
			res, err := b.Logs(key, n, 0, strArg(args, "grep"))
			if err != nil {
				return "", err
			}
			lines := make([]string, 0, len(res.Lines))
			for _, l := range res.Lines {
				lines = append(lines, l.Text)
			}
			return joinHeader(res.Run, lines), nil
		},
	},
	{
		name:        "remove_project",
		description: "从注册表里移除项目（不会结束正在跑的进程，要先 stop）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			if err := b.Remove(key); err != nil {
				return "", err
			}
			return "已移除 " + key, nil
		},
	},
	{
		name:        "list_all_effects",
		description: "跨项目效果总览：所有项目最近写/删的文件合并在一个列表（新的在前），每条带项目名与项目内编号。适合回答『最近改过哪些文件』；要撤回时先看项目名，再对该项目调 revert_effect。",
		props: map[string][]string{
			"limit": {"integer", "最多列多少条，默认 20"},
			"path":  {"string", "路径前缀过滤（如 src/）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			n, err := intArg(args, "limit")
			if err != nil {
				return "", err
			}
			if n <= 0 {
				n = 20
			}
			es, err := b.AllEffects(n, strArg(args, "path"))
			if err != nil {
				return "", err
			}
			if es == nil || len(es.Effects) == 0 {
				return "所有项目都没有记录的文件效果", nil
			}
			return obj(es), nil
		},
	},
	{
		name:        "export_effects_archive",
		description: "把项目的可撤回文件效果导出成归档 zip 写到本地路径（效果栈 + 重做栈 + 全部备份载荷）。可在另一台设备用 import_effects_archive 导入后继续撤回/重做。",
		required:    []string{"project", "path"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "归档要写到的本地 .zip 路径（目录会自动创建；已存在的文件不覆盖）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			path := strings.TrimSpace(strArg(args, "path"))
			if path == "" {
				return "", &paramError{"缺少 path"}
			}
			if !strings.HasSuffix(strings.ToLower(path), ".zip") {
				return "", &paramError{"归档路径应以 .zip 结尾"}
			}
			data, err := b.ExportEffectsArchive(key)
			if err != nil {
				return "", err
			}
			// 已存在的文件不覆盖：Agent 重试时不该把上一次的归档冲掉。
			if _, err := os.Stat(path); err == nil {
				return "", fmt.Errorf("归档文件已存在，拒绝覆盖：%s", path)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return "", fmt.Errorf("建目录失败：%w", err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				return "", fmt.Errorf("写归档失败：%w", err)
			}
			return fmt.Sprintf("已导出效果归档：%s（%d KB）", path, len(data)/1024), nil
		},
	},
	{
		name:        "import_effects_archive",
		description: "把本地归档 zip 导入到指定项目的效果栈（效果与备份映射到目标项目）。目标项目已有效果时默认拒绝，需要 replace=true 覆盖。",
		required:    []string{"project", "path"},
		props: map[string][]string{
			"project": {"string", "目标项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "要导入的本地 .zip 归档路径"},
			"replace": {"boolean", "目标项目已有效果时清空后导入；默认 false（拒绝）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			path := strings.TrimSpace(strArg(args, "path"))
			if path == "" {
				return "", &paramError{"缺少 path"}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return "", fmt.Errorf("读归档失败：%w", err)
			}
			rep, err := b.ImportEffectsArchive(key, data, boolArg(args, "replace", false))
			if err != nil {
				return "", err
			}
			out := fmt.Sprintf("已导入 %d 条效果、%d 条重做记录（备份 %d 个文件）",
				rep.EffectCount, rep.RedoCount, rep.FileCount)
			if rep.SourceName != "" {
				out += "；来源项目：" + rep.SourceName
			}
			return out, nil
		},
	},
	{
		name:        "doctor",
		description: "报告本机工具链（java/mvn/gradle/node 等）是否可用及版本。",
		props:       map[string][]string{},
		call: func(b Backend, _ map[string]any) (string, error) {
			r, err := b.Doctor()
			if err != nil {
				return "", err
			}
			return obj(r), nil
		},
	},
	// ---- Git：与 IDEA 的 Git 工具窗口同一套动作 ----
	{
		name:        "git_workspace",
		description: "读项目的 Git 工作区：当前分支、upstream、领先/落后提交数，以及分组的已暂存/未暂存/未跟踪/冲突改动。这是 IDEA 的 Local Changes 标签页对应的数据；提交前先看它。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			ws, err := b.GitWorkspace(key)
			if err != nil {
				return "", err
			}
			return obj(ws), nil
		},
	},
	{
		name:        "git_diff",
		description: "取统一的 diff 文本。path 为空看全部改动，staged=true 看暂存区（即 git diff --cached）。改完代码自检时用它确认改了什么。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "单个文件路径（仓库相对）；省略看全部"},
			"staged":  {"boolean", "true 时看暂存区差异"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			diff, err := b.GitDiff(key, strArg(args, "path"), boolArg(args, "staged", false))
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(diff) == "" {
				return "没有差异", nil
			}
			return diff, nil
		},
	},
	{
		name:        "git_stage",
		description: "把文件加入暂存区（IDEA 的 Add to VCS）。paths 为空表示全部加入（git add -A）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"paths":   {"array", "仓库相对路径列表；省略 = 全部"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			if err := b.GitStage(key, strListArg(args, "paths")); err != nil {
				return "", err
			}
			return "已加入暂存区", nil
		},
	},
	{
		name:        "git_unstage",
		description: "把文件移出暂存区（IDEA 的 Unstage）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"paths":   {"array", "仓库相对路径列表；省略 = 全部"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			if err := b.GitUnstage(key, strListArg(args, "paths")); err != nil {
				return "", err
			}
			return "已取消暂存", nil
		},
	},
	{
		name:        "git_commit",
		description: "提交暂存区。message 必填（不会打开编辑器）；amend=true 修订上一条提交。提交前通常要先 git_stage。",
		required:    []string{"project", "message"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"message": {"string", "提交信息"},
			"amend":   {"boolean", "修订上一条提交"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			msg := strArg(args, "message")
			if strings.TrimSpace(msg) == "" {
				return "", &paramError{"缺少 message"}
			}
			if err := b.GitCommit(key, msg, boolArg(args, "amend", false)); err != nil {
				return "", err
			}
			return "已提交", nil
		},
	},
	{
		name:        "git_push",
		description: "推送当前分支。没有 upstream 时自动 git push -u origin HEAD。force=true 用 --force-with-lease 覆盖远端（慎用）；tags=true 连带推送标签。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"force":   {"boolean", "强制推送（--force-with-lease）"},
			"tags":    {"boolean", "连带推送标签"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			force := boolArg(args, "force", false)
			tags := boolArg(args, "tags", false)
			var err error
			if force || tags {
				err = b.GitPushWith(key, force, tags)
			} else {
				err = b.GitPush(key)
			}
			if err != nil {
				return "", err
			}
			return "已推送", nil
		},
	},
	{
		name:        "git_pull",
		description: "更新当前分支（IDEA 的 Update Project）。strategy=rebase 走 git pull --rebase。",
		required:    []string{"project"},
		props: map[string][]string{
			"project":  {"string", "项目 id、id 前缀、名字或所在目录"},
			"strategy": {"string", "merge（默认）或 rebase"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			if err := b.GitPull(key, strArg(args, "strategy")); err != nil {
				return "", err
			}
			return "已更新", nil
		},
	},
	{
		name:        "git_log",
		description: "列最近的提交历史（hash/作者/日期/标题）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"limit":   {"integer", "最多多少条，默认 30"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			n, err := intArg(args, "limit")
			if err != nil {
				return "", err
			}
			if n <= 0 {
				n = 30
			}
			commits, err := b.GitLog(key, n)
			if err != nil {
				return "", err
			}
			if len(commits) == 0 {
				return "还没有提交", nil
			}
			var b2 strings.Builder
			for _, c := range commits {
				fmt.Fprintf(&b2, "%s %s %s %s\n", c.Hash[:8], c.Date, c.Author, c.Subject)
			}
			return b2.String(), nil
		},
	},
	{
		name:        "git_stash",
		description: "贮藏操作。action 省略/push = 贮藏当前改动（含未跟踪）；list = 列贮藏；apply/pop/drop 配合 ref（形如 stash@{0}，默认最新）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"action":  {"string", "push（默认）/ list / apply / pop / drop"},
			"ref":     {"string", "stash@{0} 形式；默认最新一条"},
			"message": {"string", "贮藏说明（action=push 时用）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			action := strArg(args, "action")
			if action == "list" {
				stashes, err := b.GitStashes(key)
				if err != nil {
					return "", err
				}
				if len(stashes) == 0 {
					return "没有贮藏", nil
				}
				return obj(stashes), nil
			}
			if err := b.GitStash(key, action, strArg(args, "ref"), strArg(args, "message")); err != nil {
				return "", err
			}
			if action == "" || action == "push" {
				return "已贮藏当前改动", nil
			}
			return "已 " + action, nil
		},
	},
	{
		name:        "git_branch",
		description: "分支操作：name 非空 = 新建并切换；否则列本地分支。删除分支请用 git_branch_delete。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"name":    {"string", "新建的分支名；省略则只列分支"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			name := strArg(args, "name")
			if strings.TrimSpace(name) == "" {
				branches, err := b.GitBranches(key)
				if err != nil {
					return "", err
				}
				if len(branches) == 0 {
					return "没有本地分支", nil
				}
				return strings.Join(branches, "\n"), nil
			}
			if err := b.GitCreateBranch(key, name, strArg(args, "startPoint")); err != nil {
				return "", err
			}
			return "已新建并切换到 " + name, nil
		},
	},
	{
		name:        "git_checkout",
		description: "切换到已有分支。工作区脏时 git 可能拒绝，原样返回它的报错。",
		required:    []string{"project", "branch"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"branch":  {"string", "要切换到的分支"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			branch := strArg(args, "branch")
			if strings.TrimSpace(branch) == "" {
				return "", &paramError{"缺少 branch"}
			}
			if err := b.GitCheckout(key, branch); err != nil {
				return "", err
			}
			return "已切换到 " + branch, nil
		},
	},
	{
		name:        "git_rebase",
		description: "把当前分支变基到 onto 上（IDEA Branches 的 Rebase Current onto Selected）。冲突时用 git_abort 中止。",
		required:    []string{"project", "onto"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"onto":    {"string", "变基到的分支或提交"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, onto := strArg(args, "project"), strArg(args, "onto")
			if key == "" || onto == "" {
				return "", &paramError{"缺少 project 或 onto"}
			}
			if err := b.GitRebase(key, onto); err != nil {
				return "", err
			}
			return "已变基到 " + onto, nil
		},
	},
	{
		name:        "git_abort",
		description: "中止进行中的合并 / 变基 / 拣选 / 回退（IDEA 的 Abort Merge / Abort Rebase）。operation 省略时按仓库状态自动判断。",
		required:    []string{"project"},
		props: map[string][]string{
			"project":   {"string", "项目 id、id 前缀、名字或所在目录"},
			"operation": {"string", "merge / rebase / cherry-pick / revert；省略 = 自动判断"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			if err := b.GitAbort(key, strArg(args, "operation")); err != nil {
				return "", err
			}
			return "已中止", nil
		},
	},
	{
		name:        "git_cherry_pick",
		description: "把若干提交拣选到当前分支（IDEA Log 的 Cherry-Pick）。commits 按给定顺序应用，冲突时用 git_abort 中止。",
		required:    []string{"project", "commits"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"commits": {"array", "提交 hash 列表，按顺序拣选"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			commits := strListArg(args, "commits")
			if len(commits) == 0 {
				return "", &paramError{"缺少 commits"}
			}
			if err := b.GitCherryPick(key, commits); err != nil {
				return "", err
			}
			return "已拣选 " + strings.Join(commits, ", "), nil
		},
	},
	{
		name:        "git_revert",
		description: "生成一条反向提交撤销指定提交（IDEA Log 的 Revert Commit）。不会改写历史。",
		required:    []string{"project", "commit"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"commit":  {"string", "要回退的提交 hash"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, commit := strArg(args, "project"), strArg(args, "commit")
			if key == "" || commit == "" {
				return "", &paramError{"缺少 project 或 commit"}
			}
			if err := b.GitRevert(key, commit); err != nil {
				return "", err
			}
			return "已回退 " + commit, nil
		},
	},
	{
		name:        "git_reset",
		description: "把当前分支重置到 revision（IDEA Log 的 Reset Current Branch to Here）。mode=soft 只动引用，mixed（默认）连暂存区，hard 连工作区一起丢弃（不可恢复）。",
		required:    []string{"project", "revision"},
		props: map[string][]string{
			"project":  {"string", "项目 id、id 前缀、名字或所在目录"},
			"revision": {"string", "重置到的提交或分支"},
			"mode":     {"string", "soft / mixed / hard，默认 mixed"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, rev := strArg(args, "project"), strArg(args, "revision")
			if key == "" || rev == "" {
				return "", &paramError{"缺少 project 或 revision"}
			}
			if err := b.GitReset(key, rev, strArg(args, "mode")); err != nil {
				return "", err
			}
			return "已重置到 " + rev, nil
		},
	},
	{
		name:        "git_rename_branch",
		description: "重命名本地分支。old 省略时重命名当前分支。",
		required:    []string{"project", "new"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"old":     {"string", "旧分支名；省略 = 当前分支"},
			"new":     {"string", "新分支名"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, newName := strArg(args, "project"), strArg(args, "new")
			if key == "" || newName == "" {
				return "", &paramError{"缺少 project 或 new"}
			}
			if err := b.GitRenameBranch(key, strArg(args, "old"), newName); err != nil {
				return "", err
			}
			return "已重命名为 " + newName, nil
		},
	},
	{
		name:        "git_tag",
		description: "标签：action 省略/list = 列标签；create = 新建（message 非空为附注标签，revision 省略打在 HEAD）；delete = 删除；push = 推送（name 省略推全部）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project":  {"string", "项目 id、id 前缀、名字或所在目录"},
			"action":   {"string", "list / create / delete / push"},
			"name":     {"string", "标签名"},
			"message":  {"string", "附注标签的说明（create）"},
			"revision": {"string", "标签指向的提交（create；默认 HEAD）"},
			"remote":   {"string", "远端名（push；默认 origin）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			action := strArg(args, "action")
			name := strArg(args, "name")
			switch action {
			case "", "list":
				tags, err := b.GitTags(key)
				if err != nil {
					return "", err
				}
				if len(tags) == 0 {
					return "没有标签", nil
				}
				return obj(tags), nil
			case "create":
				if name == "" {
					return "", &paramError{"缺少 name"}
				}
				if err := b.GitCreateTag(key, name, strArg(args, "message"), strArg(args, "revision")); err != nil {
					return "", err
				}
				return "已创建标签 " + name, nil
			case "delete":
				if name == "" {
					return "", &paramError{"缺少 name"}
				}
				if err := b.GitDeleteTag(key, name); err != nil {
					return "", err
				}
				return "已删除标签 " + name, nil
			case "push":
				if err := b.GitPushTag(key, name, strArg(args, "remote")); err != nil {
					return "", err
				}
				if name == "" {
					return "已推送全部标签", nil
				}
				return "已推送标签 " + name, nil
			default:
				return "", &paramError{"未知 action（可用 list/create/delete/push）"}
			}
		},
	},
	{
		name:        "git_remotes",
		description: "远端配置：action 省略/list 列出；add 需要 name 与 url；remove 删除本地配置（不删远端仓库）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"action":  {"string", "list / add / remove"},
			"name":    {"string", "远端名（add/remove）"},
			"url":     {"string", "远端 URL（add）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			switch strArg(args, "action") {
			case "", "list":
				remotes, err := b.GitRemotes(key)
				if err != nil {
					return "", err
				}
				if len(remotes) == 0 {
					return "没有配置远端", nil
				}
				return obj(remotes), nil
			case "add":
				name, remoteURL := strArg(args, "name"), strArg(args, "url")
				if name == "" || remoteURL == "" {
					return "", &paramError{"缺少 name 或 url"}
				}
				if err := b.GitAddRemote(key, name, remoteURL); err != nil {
					return "", err
				}
				return "已添加远端 " + name, nil
			case "remove":
				name := strArg(args, "name")
				if name == "" {
					return "", &paramError{"缺少 name"}
				}
				if err := b.GitRemoveRemote(key, name); err != nil {
					return "", err
				}
				return "已删除远端 " + name, nil
			default:
				return "", &paramError{"未知 action（可用 list/add/remove）"}
			}
		},
	},
	{
		name:        "git_blame",
		description: "逐行追溯一个文件（IDEA 的 Annotate）：每行给出提交、作者、日期与内容。",
		required:    []string{"project", "path"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "仓库相对路径"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, path := strArg(args, "project"), strArg(args, "path")
			if key == "" || path == "" {
				return "", &paramError{"缺少 project 或 path"}
			}
			res, err := b.GitBlame(key, path)
			if err != nil {
				return "", err
			}
			var out strings.Builder
			for _, ln := range res.Lines {
				h := ln.Hash
				if len(h) > 8 {
					h = h[:8]
				}
				fmt.Fprintf(&out, "%s %s %s %s\n", h, ln.Author, ln.Date, ln.Text)
			}
			return out.String(), nil
		},
	},
	{
		name:        "git_commit_details",
		description: "一次提交的详情：作者/日期/标题、改动的文件、以及 diff（path 非空只看该文件）。IDEA Log 里选中提交看到的就是这些。",
		required:    []string{"project", "commit"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"commit":  {"string", "提交 hash"},
			"path":    {"string", "只看单个文件的 diff"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, commit := strArg(args, "project"), strArg(args, "commit")
			if key == "" || commit == "" {
				return "", &paramError{"缺少 project 或 commit"}
			}
			detail, err := b.GitCommitDetail(key, commit)
			if err != nil {
				return "", err
			}
			diff, err := b.GitCommitDiff(key, commit, strArg(args, "path"))
			if err != nil {
				return "", err
			}
			var out strings.Builder
			fmt.Fprintf(&out, "%s %s %s\n%s\n", detail.Hash, detail.Date, detail.Author, detail.Subject)
			for _, f := range detail.Files {
				row := f.Status + " " + f.Path
				if f.OldPath != "" {
					row = f.Status + " " + f.OldPath + " -> " + f.Path
				}
				out.WriteString(row + "\n")
			}
			if strings.TrimSpace(diff) != "" {
				out.WriteString("\n" + diff)
			}
			return out.String(), nil
		},
	},
	{
		name:        "git_file_log",
		description: "单个文件的历史提交（IDEA 的 Show History），跟随重命名。",
		required:    []string{"project", "path"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "仓库相对路径"},
			"limit":   {"integer", "最多多少条，默认 30"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, path := strArg(args, "project"), strArg(args, "path")
			if key == "" || path == "" {
				return "", &paramError{"缺少 project 或 path"}
			}
			n, err := intArg(args, "limit")
			if err != nil {
				return "", err
			}
			if n <= 0 {
				n = 30
			}
			commits, err := b.GitFileLog(key, path, n)
			if err != nil {
				return "", err
			}
			if len(commits) == 0 {
				return "没有该文件的提交历史", nil
			}
			return obj(commits), nil
		},
	},
	{
		name:        "git_compare",
		description: "比较两个版本（IDEA 的 Compare with Revision）。to 省略 = 和 working tree 比；path 限定单个文件。",
		required:    []string{"project", "from"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"from":    {"string", "起始版本（提交/分支/标签）"},
			"to":      {"string", "目标版本；省略 = working tree"},
			"path":    {"string", "只看单个文件"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, from := strArg(args, "project"), strArg(args, "from")
			if key == "" || from == "" {
				return "", &paramError{"缺少 project 或 from"}
			}
			diff, err := b.GitCompare(key, from, strArg(args, "to"), strArg(args, "path"))
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(diff) == "" {
				return "没有差异", nil
			}
			return diff, nil
		},
	},
	{
		name:        "git_resolve",
		description: "解决冲突文件：side=ours 采用当前分支版本，theirs 采用合入分支版本（整文件选择，对应 IDEA 的 Accept Yours / Accept Theirs），然后标记为已解决。",
		required:    []string{"project", "paths", "side"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"paths":   {"array", "冲突文件路径列表"},
			"side":    {"string", "ours 或 theirs"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			paths := strListArg(args, "paths")
			if len(paths) == 0 {
				return "", &paramError{"缺少 paths"}
			}
			if err := b.GitResolve(key, paths, strArg(args, "side")); err != nil {
				return "", err
			}
			return "已按 " + strArg(args, "side") + " 解决 " + strings.Join(paths, ", "), nil
		},
	},
	{
		name:        "spring_model",
		description: "Spring Boot 语义快照：启动类、HTTP 端点、Bean、@ConfigurationProperties、配置键与 starter 依赖（IDEA 的 Endpoints / Beans 面板的等价数据）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			m, err := b.IDEModel(key)
			if err != nil {
				return "", err
			}
			return obj(m), nil
		},
	},
	{
		name:        "spring_check",
		description: "静态诊断：缺启动类、映射重复、映射方法不在控制器里、配置占位符找不到、@ConfigurationProperties 缺 prefix。只报一定会出问题的结构。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			checks, err := b.IDECheck(key)
			if err != nil {
				return "", err
			}
			if len(checks) == 0 {
				return "没有发现问题", nil
			}
			return obj(map[string]any{"checks": checks}), nil
		},
	},
	{
		name:        "spring_complete",
		description: "按文件与光标位置给补全候选：Java 注解/类型、application 配置键、pom starter。content 可传编辑器里未保存的全文。",
		required:    []string{"project", "path"}, // line 是数字，不能走 strArg 的必填校验，工具内自己验
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "仓库相对路径"},
			"line":    {"integer", "1-based 行号（必填）"},
			"column":  {"integer", "0-based 列号（rune），默认 0"},
			"content": {"string", "未保存的文件全文；省略则读磁盘"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, path := strArg(args, "project"), strArg(args, "path")
			if key == "" || path == "" {
				return "", &paramError{"缺少 project 或 path"}
			}
			line, err := intArg(args, "line")
			if err != nil || line <= 0 {
				return "", &paramError{"line 必须是正整数"}
			}
			col, _ := intArg(args, "column")
			items, err := b.IDEComplete(key, ide.CompletionRequest{
				Path: path, Content: strArg(args, "content"), Line: line, Column: col,
			})
			if err != nil {
				return "", err
			}
			if len(items) == 0 {
				return "没有候选", nil
			}
			return obj(map[string]any{"items": items}), nil
		},
	},
	{
		name:        "test_project",
		description: "运行项目测试（Maven `mvn test` / Gradle `gradle test`，可用 filter 只跑 Class 或 Class#method），解析 JUnit XML 报告并返回用例结果。同步等待，测试很长时注意超时。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"filter":  {"string", "可选：Class 或 Class#method"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			out, err := b.RunTests(key, strArg(args, "filter"))
			if err != nil {
				return "", err
			}
			return obj(map[string]any{
				"state": out.State, "command": out.Command, "report": out.Report,
			}), nil
		},
	},
	{
		name:        "java_definition",
		description: "语义级跳转（IDEA 的 Ctrl+B）：把文件和光标位置交给 jdtls，返回定义所在的文件:行。需要本机安装 jdtls；工程首次导入可能等几十秒。",
		required:    []string{"project", "path"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "仓库相对路径"},
			"line":    {"integer", "1-based 行号（必填）"},
			"column":  {"integer", "0-based 列号（rune），默认 0"},
			"content": {"string", "未保存的文件全文；省略则读磁盘"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, path := strArg(args, "project"), strArg(args, "path")
			if key == "" || path == "" {
				return "", &paramError{"缺少 project 或 path"}
			}
			line, err := intArg(args, "line")
			if err != nil || line <= 0 {
				return "", &paramError{"line 必须是正整数"}
			}
			col, _ := intArg(args, "column")
			locs, err := b.JavaDefinition(key, ide.PositionRequest{
				Path: path, Line: line, Column: col, Content: strArg(args, "content"),
			})
			if err != nil {
				return "", err
			}
			if len(locs) == 0 {
				return "没有找到定义（光标可能不在符号上，或工程还在导入）", nil
			}
			return obj(map[string]any{"locations": locs}), nil
		},
	},
	{
		name:        "java_hover",
		description: "光标处的 Java 文档（类型、方法签名、注释），由 jdtls 计算，markdown 或纯文本。",
		required:    []string{"project", "path"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"path":    {"string", "仓库相对路径"},
			"line":    {"integer", "1-based 行号（必填）"},
			"column":  {"integer", "0-based 列号（rune），默认 0"},
			"content": {"string", "未保存的文件全文；省略则读磁盘"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key, path := strArg(args, "project"), strArg(args, "path")
			if key == "" || path == "" {
				return "", &paramError{"缺少 project 或 path"}
			}
			line, err := intArg(args, "line")
			if err != nil || line <= 0 {
				return "", &paramError{"line 必须是正整数"}
			}
			col, _ := intArg(args, "column")
			h, err := b.JavaHover(key, ide.PositionRequest{
				Path: path, Line: line, Column: col, Content: strArg(args, "content"),
			})
			if err != nil {
				return "", err
			}
			if h == nil || strings.TrimSpace(h.Text) == "" {
				return "这里没有可显示的文档", nil
			}
			return h.Text, nil
		},
	},
	{
		name:        "git_graph",
		description: "提交图（IDEA Log 左侧分支线）：每个提交带 lane 与 ASCII 前缀，用来读懂分支与合并结构。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"limit":   {"integer", "最多多少条，默认 30"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			n, err := intArg(args, "limit")
			if err != nil {
				return "", err
			}
			if n <= 0 {
				n = 30
			}
			nodes, err := b.GitGraph(key, n)
			if err != nil {
				return "", err
			}
			if len(nodes) == 0 {
				return "没有提交", nil
			}
			return obj(map[string]any{"commits": nodes}), nil
		},
	},
	{
		name:        "list_effects",
		description: "列出项目的文件效果栈与重做栈（写/删文件的记录，最近在前），附带 conflicts 冲突表：撤掉某条会顶掉哪些后写的同路径。撤回前先用它拿编号并检查冲突。可选 path 参数按路径前缀过滤（如 src/）。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"limit":   {"integer", "各栈最多列多少条，默认 20"},
			"path":    {"string", "路径前缀过滤（如 src/），两个栈都只显示该前缀下的记录"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			n, err := intArg(args, "limit")
			if err != nil {
				return "", err
			}
			if n <= 0 {
				n = 20
			}
			path := strArg(args, "path")
			es, err := b.EffectsPath(key, n, path)
			if err != nil {
				return "", err
			}
			if es == nil || (len(es.Effects) == 0 && len(es.Redo) == 0) {
				return "没有记录的文件效果" + pathSuffix(path), nil
			}
			return obj(es), nil
		},
	},
	{
		name:        "revert_effect",
		description: "撤回文件效果。不带 seq 是 LIFO 撤最近一条（天然无冲突）；带 seq 乱序撤指定条；带 seqs 批量撤多条（按编号从大到小逐条撤）。乱序/批量撤回若会覆盖后写的同路径效果，默认返回冲突提示（需 force=true 才执行）——它只保证该效果的逆被应用，不保证回到它发生前的状态。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
			"seq":     {"integer", "乱序撤回指定编号；0 或省略 = 撤最近一次（LIFO）"},
			"seqs":    {"array", "批量撤回的编号列表（如 [3,1,5]），与 seq 二选一；列表按从大到小逐条撤"},
			"force":   {"boolean", "乱序/批量撤会覆盖后写的同路径时强制撤回；默认 false（返回冲突提示）"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			seq, err := int64Arg(args, "seq")
			if err != nil {
				return "", err
			}
			seqs, err := int64SliceArg(args, "seqs")
			if err != nil {
				return "", err
			}
			force := boolArg(args, "force", false)
			if len(seqs) > 0 {
				return revertEffectsBatch(b, key, seqs, force)
			}
			r, err := b.RevertForce(key, seq, force)
			if err != nil {
				return "", err
			}
			return obj(r), nil
		},
	},
	{
		name:        "redo_effect",
		description: "重做最近一次被撤回的文件效果：写效果用当时留的正向载荷写回新内容，删效果再删一次。",
		required:    []string{"project"},
		props: map[string][]string{
			"project": {"string", "项目 id、id 前缀、名字或所在目录"},
		},
		call: func(b Backend, args map[string]any) (string, error) {
			key := strArg(args, "project")
			if key == "" {
				return "", &paramError{"缺少 project"}
			}
			r, err := b.Redo(key)
			if err != nil {
				return "", err
			}
			return obj(r), nil
		},
	},
}

func joinHeader(r *proc.Run, lines []string) string {
	head := "（没有运行记录）"
	if r != nil {
		head = fmt.Sprintf("%s  state=%s pid=%d port=%d  日志: %s", r.Name, r.State, r.PID, r.Port, r.LogPath)
	}
	if len(lines) == 0 {
		return head + "\n（日志为空）"
	}
	// strings.Builder 一遍过：老写法 out += l+"\n" 每次迭代都全量重拼，
	// read_logs 一次可能拼几十行日志，那个 O(n²) 的分配是白交的。
	var b strings.Builder
	b.Grow(len(head) + len(lines)*32 + len(lines)) // 平均行长 + 换行
	b.WriteString(head)
	b.WriteByte('\n')
	for _, l := range lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

func configIDs(cfgs []project.LaunchConfig) []string {
	out := make([]string, 0, len(cfgs))
	for _, c := range cfgs {
		out = append(out, c.ID)
	}
	return out
}

func runView(r *proc.Run) map[string]any {
	if r == nil {
		return map[string]any{}
	}
	return map[string]any{"project": r.ProjectID, "name": r.Name, "state": string(r.State),
		"pid": r.PID, "port": r.Port, "exitCode": r.ExitCode, "reason": r.Reason,
		"logPath": r.LogPath, "noOp": r.NoOp}
}

// toolList 是静态的（tools 在包级 var 里定义，不会变），预先算好一次：
// 老写法每次 tools/list 都重拼 map 切片，Agent 启动时调一次不算事，但白分配的
// 内存本来可以省。sync.Once 保证只算一次，后续调用直接返回缓存。
var (
	toolListOnce  sync.Once
	toolListCache []map[string]any
)

func toolList() []map[string]any {
	toolListOnce.Do(func() {
		toolListCache = make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			props := map[string]any{}
			for name, d := range t.props {
				props[name] = map[string]any{"type": d[0], "description": d[1]}
			}
			required := t.required
			if required == nil {
				required = []string{}
			}
			toolListCache = append(toolListCache, map[string]any{
				"name":        t.name,
				"description": t.description,
				"inputSchema": map[string]any{"type": "object", "properties": props, "required": required,
					"additionalProperties": false},
			})
		}
		sort.Slice(toolListCache, func(i, j int) bool { return toolListCache[i]["name"].(string) < toolListCache[j]["name"].(string) })
	})
	return toolListCache
}

func callTool(b Backend, params json.RawMessage) (map[string]any, error) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &paramError{"tools/call 参数解析失败: " + err.Error()}
	}
	for _, t := range tools {
		if t.name != p.Name {
			continue
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		for _, req := range t.required {
			if strArg(p.Arguments, req) == "" {
				return nil, &paramError{"缺少必填参数 " + req}
			}
		}
		text, err := t.call(b, p.Arguments)
		if err != nil {
			return nil, err
		}
		return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": false}, nil
	}
	return nil, &paramError{"未知工具: " + p.Name}
}

func strArg(a map[string]any, k string) string {
	if v, ok := a[k]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// strListArg 读字符串数组。Agent 有时把单个路径写成字符串、有时写成数组，
// 两种都接受——git_stage 的 paths 就是这么用的。
func strListArg(a map[string]any, k string) []string {
	v, ok := a[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return x
	default:
		return nil
	}
}

// pathSuffix 给空结果提示补上过滤条件：用户过滤了 src/ 却看到"没有记录"，
// 不知道是没有效果还是没有 src/ 下的效果。
func pathSuffix(path string) string {
	if path == "" {
		return "（GUI/CLI 编辑或删除文件后才会有）"
	}
	return "（路径前缀 " + path + " 下）"
}

func boolArg(a map[string]any, k string, def bool) bool {
	v, ok := a[k]
	if !ok {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}

// intArg 接受 JSON 数字（float64）与字符串两种写法：Agent 常把数字写成字符串。
func intArg(a map[string]any, k string) (int, error) {
	v, ok := a[k]
	if !ok {
		return 0, nil
	}
	switch x := v.(type) {
	case float64:
		return int(x), nil
	case string:
		n, err := strconv.Atoi(x)
		if err != nil {
			return 0, &paramError{k + " 不是整数"}
		}
		return n, nil
	default:
		return 0, &paramError{k + " 类型不对"}
	}
}

// int64Arg 同 intArg，但保留 int64：效果编号是服务端的 int64，截到 int 在 32 位
// 平台会把大编号截坏。
func int64Arg(a map[string]any, k string) (int64, error) {
	v, ok := a[k]
	if !ok || v == nil {
		return 0, nil
	}
	switch x := v.(type) {
	case float64:
		return int64(x), nil
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			return 0, &paramError{k + " 不是整数"}
		}
		return n, nil
	default:
		return 0, &paramError{k + " 类型不对"}
	}
}

// int64SliceArg 解析编号数组（[3,1,5]）。元素可以是数字或数字字符串；空、负数、
// 重复在发请求之前就拒绝——Agent 传坏参数必须立刻知道，而不是撤到一半才发现。
// 返回按从大到小排好的列表，与 effects.ParseSeqList 同一条降序规则。
func int64SliceArg(a map[string]any, k string) ([]int64, error) {
	v, ok := a[k]
	if !ok || v == nil {
		return nil, nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, &paramError{k + " 必须是编号数组（如 [3,1,5]）"}
	}
	if len(arr) == 0 {
		return nil, nil
	}
	seen := map[int64]bool{}
	seqs := make([]int64, 0, len(arr))
	for i, item := range arr {
		var n int64
		switch x := item.(type) {
		case float64:
			n = int64(x)
		case string:
			parsed, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
			if err != nil {
				return nil, &paramError{fmt.Sprintf("%s[%d] 不是整数: %q", k, i, x)}
			}
			n = parsed
		default:
			return nil, &paramError{fmt.Sprintf("%s[%d] 必须是数字或数字字符串", k, i)}
		}
		if n <= 0 {
			return nil, &paramError{fmt.Sprintf("%s[%d] 必须是正整数（0 是单条 LIFO 的语义，批量里无意义）", k, i)}
		}
		if seen[n] {
			return nil, &paramError{fmt.Sprintf("%s 里 #%d 重复", k, n)}
		}
		seen[n] = true
		seqs = append(seqs, n)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] > seqs[j] })
	return seqs, nil
}

// revertEffectsBatch 批量撤回：逐条走单条撤回（服务端保持每条原子），从大到小撤；
// 任一条失败立即停止，返回带"已撤 N 条"的部分结果而不是把进度吞掉。批量没有
// 单条的事务性——这是刻意的：撤到一半失败时，已撤的部分是真实的磁盘状态，
// Agent 需要知道这个进度来判断下一步（重做/继续撤/放弃）。
// 撞冲突（409）时同样停下并在 stoppedAt 里说明"需 force"，不静默跳过。
func revertEffectsBatch(b Backend, key string, seqs []int64, force bool) (string, error) {
	type batchResult struct {
		Undone    []int64        `json:"undone"`
		RedoCount int            `json:"redoCount,omitempty"`
		Stopped   map[string]any `json:"stoppedAt,omitempty"`
	}
	out := batchResult{Undone: []int64{}}
	for i, n := range seqs {
		r, err := b.RevertForce(key, n, force)
		if err != nil {
			stop := map[string]any{"seq": n, "error": err.Error(), "reverted": len(out.Undone)}
			var he *api.HTTPError
			if errors.As(err, &he) && (he.IsCode(api.CodeConflict) || he.StatusCode == http.StatusConflict) {
				stop["needForce"] = true
				// 前 i 条已经真的撤掉了：告诉 Agent 剩下的编号，让它拿这些加
				// force 重试，而不是重跑整批撞"不存在的效果"。
				stop["remaining"] = seqs[i:]
			}
			out.Stopped = stop
			return obj(out), nil
		}
		out.Undone = append(out.Undone, r.Reverted.Seq)
		out.RedoCount = len(r.Redo)
	}
	return obj(out), nil
}
