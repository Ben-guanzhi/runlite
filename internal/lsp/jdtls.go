package lsp

// jdtls 是 Eclipse JDT 的语言服务器（Java）。这一层只做三件事：
// 找到可执行文件、按项目拉起一个进程、把 LSP 请求翻译成简单的 Go 值。
// 项目导入、Maven 依赖解析、类型索引都由 jdtls 自己完成——runlite 不重复实现。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ErrNotFound 表示本机没有 jdtls。客户端应该如实显示“未安装”，而不是静默降级。
var ErrNotFound = errors.New("没有找到 jdtls：请安装 eclipse.jdt.ls，或用 RUNLITE_JDTLS / settings.json 的 toolPaths.jdtls 指定路径")

// Find 按显式路径 → 环境变量 → 设置里的 toolPaths → PATH 的顺序找 jdtls。
func Find(explicit string, toolPaths map[string]string) string {
	for _, p := range []string{explicit, os.Getenv("RUNLITE_JDTLS"), toolPaths["jdtls"]} {
		if p = strings.TrimSpace(p); p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	if p, err := exec.LookPath("jdtls"); err == nil {
		return p
	}
	// Windows 上发行包通常给的是 jdtls.bat，LookPath 认得 PATHEXT，但显式补一遍更稳。
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("jdtls.bat"); err == nil {
			return p
		}
	}
	return ""
}

// Config 描述一次启动。
type Config struct {
	Exec      string            // 显式可执行文件；空则自动查找
	ToolPaths map[string]string // settings.json 的 toolPaths
	Root      string            // 工程根目录（LSP rootUri）
	Name      string            // 工程名，仅用于 workspaceFolders
	DataDir   string            // jdtls -data 的工作区目录（索引缓存）
	ExtraArgs []string
	Timeout   time.Duration // initialize 超时，默认 90s
}

// Session 是一个运行中的语言服务。
type Session struct {
	c       *Client
	cmd     *exec.Cmd
	root    string
	dataDir string
	exec    string
	started time.Time

	mu       sync.Mutex
	opened   map[string]string // uri -> 最近一次同步的全文
	versions map[string]int
	stderr   *ringBuf
}

// Start 拉起 jdtls 并完成 initialize 握手。ctx 只约束握手，不约束进程生命周期。
func Start(ctx context.Context, cfg Config) (*Session, error) {
	exe := Find(cfg.Exec, cfg.ToolPaths)
	if exe == "" {
		return nil, ErrNotFound
	}
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 90 * time.Second
	}
	if cfg.DataDir != "" {
		if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
			return nil, err
		}
	}

	args := []string{}
	if cfg.DataDir != "" {
		args = append(args, "-data", cfg.DataDir)
	}
	args = append(args, cfg.ExtraArgs...)

	var cmd *exec.Cmd
	lower := strings.ToLower(exe)
	if runtime.GOOS == "windows" && (strings.HasSuffix(lower, ".bat") || strings.HasSuffix(lower, ".cmd")) {
		// .bat 不是可执行文件，必须经 cmd /c 启动；参数里的空格由 exec 负责转义。
		cmd = exec.Command("cmd", append([]string{"/c", exe}, args...)...)
	} else {
		cmd = exec.Command(exe, args...)
	}
	cmd.Dir = root

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 jdtls 失败：%w", err)
	}

	errBuf := &ringBuf{max: 32 << 10}
	go func() {
		s := bufio.NewScanner(stderrPipe)
		s.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for s.Scan() {
			errBuf.add(s.Text())
		}
	}()

	s := &Session{
		c:        NewClient(stdout, stdin, stdin),
		cmd:      cmd,
		root:     root,
		dataDir:  cfg.DataDir,
		exec:     exe,
		started:  time.Now(),
		opened:   map[string]string{},
		versions: map[string]int{},
		stderr:   errBuf,
	}
	s.c.setRoot(PathToURI(root), firstNonEmpty(cfg.Name, filepath.Base(root)))

	initCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	if err := s.initialize(initCtx); err != nil {
		_ = s.Close()
		if detail := s.diagnosticsText(); detail != "" {
			return nil, fmt.Errorf("%w（jdtls 输出：%s）", err, detail)
		}
		return nil, err
	}
	return s, nil
}

func (s *Session) initialize(ctx context.Context) error {
	rootURI := PathToURI(s.root)
	params := map[string]any{
		"processId": os.Getpid(),
		"clientInfo": map[string]any{
			"name":    "runlite",
			"version": "1",
		},
		"rootUri":      rootURI,
		"rootPath":     s.root, // 老服务端仍读这个字段
		"capabilities": clientCapabilities(),
		"workspaceFolders": []WorkspaceFolder{{
			URI:  rootURI,
			Name: firstNonEmpty("", filepath.Base(s.root)),
		}},
		// jdtls 的 extendedClientCapabilities 不必全开：关掉 classFileContents 与
		// 代码动作解析，能少让服务端发一堆我们用不到的请求。
		"initializationOptions": map[string]any{
			"extendedClientCapabilities": map[string]any{
				"classFileContentsSupport":     false,
				"overrideMethodsPromptSupport": false,
				"progressReportProvider":       false,
			},
		},
	}
	var result struct {
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if err := s.c.Call(ctx, "initialize", params, &result); err != nil {
		return fmt.Errorf("jdtls initialize 失败：%w", err)
	}
	if err := s.c.Notify("initialized", map[string]any{}); err != nil {
		return err
	}
	return nil
}

// clientCapabilities 声明 runlite 真正会处理的文档同步、定义、引用、悬停、诊断。
func clientCapabilities() map[string]any {
	return map[string]any{
		"workspace": map[string]any{
			"workspaceFolders": true,
			"configuration":    true,
			"applyEdit":        false,
		},
		"textDocument": map[string]any{
			"synchronization": map[string]any{
				"dynamicRegistration": false,
				"didSave":             false,
				"willSave":            false,
			},
			"definition": map[string]any{"linkSupport": true},
			"references": map[string]any{},
			"hover": map[string]any{
				"contentFormat": []string{"markdown", "plaintext"},
			},
			"publishDiagnostics": map[string]any{
				"relatedInformation": false,
				"versionSupport":     false,
			},
		},
		"window": map[string]any{"workDoneProgress": false},
	}
}

// Definition 返回位置上的定义。content 为空时由调用方先读盘；这里不读文件，
// 保持“文件内容从哪来”由上层决定。
func (s *Session) Definition(ctx context.Context, path, content string, line, character int) ([]Location, error) {
	return s.locations(ctx, "textDocument/definition", path, content, line, character)
}

// References 返回引用（含声明本身，和 IDEA 的 Find Usages 口径接近）。
func (s *Session) References(ctx context.Context, path, content string, line, character int) ([]Location, error) {
	return s.locations(ctx, "textDocument/references", path, content, line, character)
}

func (s *Session) locations(ctx context.Context, method, path, content string, line, character int) ([]Location, error) {
	if err := s.sync(ctx, path, content); err != nil {
		return nil, err
	}
	params := map[string]any{
		"textDocument": map[string]any{"uri": PathToURI(path)},
		"position":     Position{Line: line, Character: character},
	}
	if method == "textDocument/references" {
		params["context"] = map[string]any{"includeDeclaration": true}
	}
	var raw json.RawMessage
	if err := s.c.Call(ctx, method, params, &raw); err != nil {
		return nil, err
	}
	return parseLocations(raw)
}

// Hover 返回悬停文本（markdown 优先）。
func (s *Session) Hover(ctx context.Context, path, content string, line, character int) (string, error) {
	if err := s.sync(ctx, path, content); err != nil {
		return "", err
	}
	params := map[string]any{
		"textDocument": map[string]any{"uri": PathToURI(path)},
		"position":     Position{Line: line, Character: character},
	}
	var raw json.RawMessage
	if err := s.c.Call(ctx, "textDocument/hover", params, &raw); err != nil {
		return "", err
	}
	return hoverText(raw), nil
}

// Diagnostics 返回服务端最近一次为该文件推送的诊断（不主动请求）。
func (s *Session) Diagnostics(path string) []Diagnostic {
	return s.c.Diagnostics(PathToURI(path))
}

// CompletionItem 是压平后的补全候选：客户端只需要标签、插入文本与种类。
type CompletionItem struct {
	Label  string
	Detail string
	Insert string
	Kind   int
}

// Completion 返回光标处的补全候选。jdtls 对未导入完成的工程可能回空列表，
// 这不算错误：调用方应当回落到静态候选。
func (s *Session) Completion(ctx context.Context, path, content string, line, character int) ([]CompletionItem, error) {
	if err := s.sync(ctx, path, content); err != nil {
		return nil, err
	}
	params := map[string]any{
		"textDocument": map[string]any{"uri": PathToURI(path)},
		"position":     Position{Line: line, Character: character},
		"context":      map[string]any{"triggerKind": 1},
	}
	var raw json.RawMessage
	if err := s.c.Call(ctx, "textDocument/completion", params, &raw); err != nil {
		return nil, err
	}
	return parseCompletion(raw), nil
}

// parseCompletion 兼容 CompletionList{items} 与裸数组，优先 textEdit.newText。
func parseCompletion(raw json.RawMessage) []CompletionItem {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	body := raw
	if strings.HasPrefix(trimmed, "{") {
		var list struct {
			Items json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &list); err != nil || len(list.Items) == 0 {
			return nil
		}
		body = list.Items
	}
	var items []struct {
		Label            string `json:"label"`
		Detail           string `json:"detail"`
		InsertText       string `json:"insertText"`
		InsertTextFormat int    `json:"insertTextFormat"`
		Kind             int    `json:"kind"`
		TextEdit         *struct {
			NewText string `json:"newText"`
		} `json:"textEdit"`
	}
	if err := json.Unmarshal(body, &items); err != nil {
		return nil
	}
	out := make([]CompletionItem, 0, len(items))
	for _, it := range items {
		insert := it.InsertText
		if it.TextEdit != nil && it.TextEdit.NewText != "" {
			insert = it.TextEdit.NewText
		}
		if insert == "" {
			insert = it.Label
		}
		if it.InsertTextFormat == 2 {
			insert = stripSnippet(insert)
		}
		out = append(out, CompletionItem{
			Label:  it.Label,
			Detail: it.Detail,
			Insert: insert,
			Kind:   it.Kind,
		})
		if len(out) >= 200 {
			break
		}
	}
	return out
}

// stripSnippet 去掉 LSP snippet 的占位语法：${1:name} → name，${1} 与 $1 → 空。
// runlite 的编辑器不做 snippet 会话，插进去的必须是干净的文本。
func stripSnippet(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i++
				b.WriteByte(s[i])
			}
		case '$':
			if i+1 < len(s) && s[i+1] == '{' {
				end := strings.IndexByte(s[i+2:], '}')
				if end < 0 {
					// 没有闭合的 '}'：按普通字符处理，不能吞掉 '$'。
					b.WriteByte(s[i])
					continue
				}
				inner := s[i+2 : i+2+end]
				if c := strings.IndexByte(inner, ':'); c >= 0 {
					b.WriteString(inner[c+1:])
				} else if c := strings.IndexByte(inner, '|'); c >= 0 {
					// ${1|a,b|}: 选项列表，插入第一个选项。
					choices := inner[c+1:]
					if e := strings.IndexByte(choices, '|'); e >= 0 {
						choices = choices[:e]
					}
					if first := strings.SplitN(choices, ",", 2)[0]; first != "" {
						b.WriteString(first)
					}
				}
				i += 2 + end
				continue
			}
			j := i + 1
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if j > i+1 {
				i = j - 1
				continue
			}
			b.WriteByte(s[i])
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// sync 保证服务端看到的是最新内容：第一次 didOpen，之后内容变化才 didChange。
func (s *Session) sync(ctx context.Context, path, content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("缺少文件内容：%s", path)
	}
	uri := PathToURI(path)
	s.mu.Lock()
	prev, seen := s.opened[uri]
	if seen && prev == content {
		s.mu.Unlock()
		return nil
	}
	s.versions[uri]++
	version := s.versions[uri]
	s.opened[uri] = content
	s.mu.Unlock()

	if !seen {
		return s.c.Notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": "java",
				"version":    version,
				"text":       content,
			},
		})
	}
	return s.c.Notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": version},
		"contentChanges": []map[string]any{{"text": content}},
	})
}

// Close 先礼貌地 shutdown/exit，超时再杀进程。
func (s *Session) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = s.c.Call(ctx, "shutdown", nil, nil)
	cancel()
	_ = s.c.Notify("exit", nil)
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case err := <-done:
		s.c.Close()
		return err
	case <-time.After(2 * time.Second):
	}
	_ = s.cmd.Process.Kill()
	s.c.Close()
	<-done
	return nil
}

// Running 表示进程还没有退出。
func (s *Session) Running() bool {
	select {
	case <-s.c.Done():
		return false
	default:
		return true
	}
}

// Ready 表示 jdtls 已完成工程导入。
func (s *Session) Ready() bool { return s.c.Ready() }

// WaitReady 在就绪、ctx 到期或进程退出时返回，不会无限等一个卡住的导入。
func (s *Session) WaitReady(ctx context.Context) bool { return s.c.WaitReady(ctx) }

// Root/Exec/DataDir/Started 是状态展示用的只读信息。
func (s *Session) Root() string    { return s.root }
func (s *Session) Exec() string    { return s.exec }
func (s *Session) DataDir() string { return s.dataDir }

func (s *Session) Logs() []string {
	out := s.c.Logs()
	if tail := s.diagnosticsText(); tail != "" {
		out = append(out, strings.Split(tail, "\n")...)
	}
	return out
}

func (s *Session) diagnosticsText() string { return s.stderr.tail(2000) }

// parseLocations 兼容 Location / Location[] / LocationLink[]，以及 null。
func parseLocations(raw json.RawMessage) ([]Location, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
	} else {
		items = []json.RawMessage{raw}
	}
	out := make([]Location, 0, len(items))
	for _, item := range items {
		var m struct {
			URI                  string `json:"uri"`
			Range                Range  `json:"range"`
			TargetURI            string `json:"targetUri"`
			TargetSelectionRange Range  `json:"targetSelectionRange"`
			TargetRange          Range  `json:"targetRange"`
		}
		if err := json.Unmarshal(item, &m); err != nil {
			continue
		}
		if m.URI != "" {
			out = append(out, Location{URI: m.URI, Range: m.Range})
			continue
		}
		if m.TargetURI != "" {
			r := m.TargetSelectionRange
			if r.Start.Line == 0 && r.End.Line == 0 && m.TargetRange.End.Line != 0 {
				r = m.TargetRange
			}
			out = append(out, Location{URI: m.TargetURI, Range: r})
		}
	}
	return out, nil
}

// hoverText 把 Hover.contents 的三种形态压平成一段文本。
func hoverText(raw json.RawMessage) string {
	var m struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || len(m.Contents) == 0 {
		return ""
	}
	return markupText(m.Contents)
}

func markupText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	case '{':
		var m struct {
			Kind  string `json:"kind"`
			Value string `json:"value"`
		}
		if json.Unmarshal(raw, &m) == nil {
			return m.Value
		}
		return ""
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return ""
		}
		parts := make([]string, 0, len(items))
		for _, item := range items {
			if s := markupText(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

// ringBuf 保存限量的 stderr 尾部，供“启动失败”时报告原因。
type ringBuf struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	lines []string
}

func (r *ringBuf) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	if len(r.lines) > 400 {
		r.lines = append([]string(nil), r.lines[len(r.lines)-400:]...)
	}
	r.buf = append(r.buf, line...)
	r.buf = append(r.buf, '\n')
	if len(r.buf) > r.max {
		r.buf = append([]byte(nil), r.buf[len(r.buf)-r.max:]...)
	}
}

func (r *ringBuf) tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := strings.TrimSpace(string(r.buf))
	if len(s) > n {
		s = s[len(s)-n:]
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
