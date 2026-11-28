// Package lsp 是一个够用的 LSP 客户端：按 Content-Length 分帧的 JSON-RPC 2.0，\n// 实现 initialize、文档同步、定义/引用/悬停、诊断、codeAction 与 workspace/applyEdit。\n// codeAction 与 applyEdit 的编辑落地走 internal/effects 以便撤回。\npackage lsp
// 只实现 runlite 需要的那几件事——initialize、文档同步、定义/引用/悬停、诊断。
//
// 它不是通用 LSP 库：没有能力协商矩阵、没有工作区符号索引、没有代码动作。
// 这些都可以后加，但接 jdtls 的第一步只要一条正确的消息通道——半吊子的通用
// 抽象比直接写协议更难维护。
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Position 是 LSP 的 0 基行列。列按 UTF-16 code unit 计，不是 rune。
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity"` // 1 error / 2 warning / 3 info / 4 hint
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

type CodeAction struct {
	Title       string   `json:"title"`
	Kind        string   `json:"kind"`
	Description string   `json:"description,omitempty"`
	Edit        *Edit    `json:"edit,omitempty"`
	OutputName  string   `json:"outputName,omitempty"`
}

type CodeActionEdit struct {
	Changes map[string][]TextEdit `json:"changes,omitempty"`
	DocumentChanges []TextEdit `json:"documentChanges,omitempty"`
}

type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

type Edit struct {
	Kind string `json:"kind"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Client 是消息层。读循环由 NewClient 启动；Close 之后所有在途请求都会带错误返回。
type Client struct {
	w       io.Writer
	closeIn io.Closer // 一般是子进程的 stdin：关掉它，服务端会自己退出

	mu      sync.Mutex
	nextID  int64
	pending map[string]chan *rpcMessage

	done      chan struct{}
	closeOnce sync.Once
	readErr   error

	stMu     sync.Mutex
	diags    map[string][]Diagnostic
	logs     []string
	ready    bool
	readyCh  chan struct{}
	rootURI  string
	rootName string

	// OnNotify 收所有服务端通知（诊断除外，诊断已经按 URI 存了一份）。
	OnNotify func(method string, params json.RawMessage)
}

const logCap = 200

// NewClient 在 r 上读消息、往 w 写消息。closeIn 可以为 nil。
func NewClient(r io.Reader, w io.Writer, closeIn io.Closer) *Client {
	c := &Client{
		w:       w,
		closeIn: closeIn,
		pending: map[string]chan *rpcMessage{},
		done:    make(chan struct{}),
		diags:   map[string][]Diagnostic{},
		readyCh: make(chan struct{}),
	}
	go c.readLoop(bufio.NewReaderSize(r, 64<<10))
	return c
}

func (c *Client) readLoop(r *bufio.Reader) {
	for {
		raw, err := readFrame(r)
		if err != nil {
			c.fail(err)
			return
		}
		var msg rpcMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			c.appendLog("无法解析的服务端消息: " + err.Error())
			continue
		}
		switch {
		case msg.Method == "":
			c.deliver(&msg)
		case len(msg.ID) > 0:
			c.answerServerRequest(&msg)
		default:
			c.handleNotification(&msg)
		}
	}
}

func (c *Client) deliver(msg *rpcMessage) {
	key := string(msg.ID)
	c.mu.Lock()
	ch := c.pending[key]
	delete(c.pending, key)
	c.mu.Unlock()
	if ch != nil {
		ch <- msg
	}
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	if c.readErr == nil {
		c.readErr = err
	}
	c.pending = map[string]chan *rpcMessage{}
	c.mu.Unlock()
	c.closeOnce.Do(func() { close(c.done) })
}

func (c *Client) answerServerRequest(msg *rpcMessage) {
	var result any
	switch msg.Method {
	case "workspace/configuration":
		// 服务端按 items 问“这些节的配置是什么”，长度必须对得上；返回全 null 表示
		// 交回默认值。jdtls 在导入工程时会问，不应答会卡住导入。
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		result = make([]any, len(p.Items))
	case "workspace/workspaceFolders":
		c.stMu.Lock()
		folder := WorkspaceFolder{URI: c.rootURI, Name: c.rootName}
		c.stMu.Unlock()
		result = []WorkspaceFolder{folder}
	default:
		// client/registerCapability、window/workDoneProgress/create 之类，null 即“收到”。
		result = nil
	}
	raw, err := json.Marshal(result)
	if err != nil {
		raw = []byte("null")
	}
	if err := c.write(&rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: raw}); err != nil {
		c.appendLog("回应服务端请求失败: " + err.Error())
	}
}

func (c *Client) handleNotification(msg *rpcMessage) {
	switch msg.Method {
	case "textDocument/publishDiagnostics":
		var p struct {
			URI         string       `json:"uri"`
			Diagnostics []Diagnostic `json:"diagnostics"`
		}
		if err := json.Unmarshal(msg.Params, &p); err == nil {
			c.stMu.Lock()
			c.diags[p.URI] = p.Diagnostics
			c.stMu.Unlock()
		}
	case "language/status":
		// jdtls 用这条通知报告导入进度；ServiceReady 之后才有完整的类型信息。
		var p struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(msg.Params, &p); err == nil {
			if strings.Contains(p.Type, "ServiceReady") || strings.Contains(p.Message, "ServiceReady") ||
				strings.Contains(strings.ToLower(p.Message), "ready") {
				c.markReady()
			}
		}
	case "window/showMessage", "window/logMessage":
		var p struct {
			Type    int    `json:"type"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(msg.Params, &p); err == nil {
			c.appendLog(p.Message)
		}
	case "window/progress", "window/workDoneProgress", "$/progress", "telemetry/event":
		// 进度条与遥测：本版没有界面承载，忽略。
	case "codeAction":
		// codeAction 请求由 Call 方法处理，这里只作兜底记录
		var p struct {
			Actions []CodeAction `json:"actions"`
		}
		_ = json.Unmarshal(msg.Params, &p)
	default:
	}
	if c.OnNotify != nil {
		c.OnNotify(msg.Method, msg.Params)
	}
}

func (c *Client) markReady() {
	c.stMu.Lock()
	if c.ready {
		c.stMu.Unlock()
		return
	}
	c.ready = true
	c.stMu.Unlock()
	select {
	case <-c.readyCh:
	default:
		close(c.readyCh)
	}
}

func (c *Client) appendLog(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	c.stMu.Lock()
	defer c.stMu.Unlock()
	c.logs = append(c.logs, line)
	if len(c.logs) > logCap {
		c.logs = append([]string(nil), c.logs[len(c.logs)-logCap:]...)
	}
}

// Ready 表示服务端已经报告导入完成。
func (c *Client) Ready() bool {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	return c.ready
}

// WaitReady 等到服务端报告就绪、ctx 到期或连接断开。
func (c *Client) WaitReady(ctx context.Context) bool {
	if c.Ready() {
		return true
	}
	select {
	case <-c.readyCh:
		return true
	case <-ctx.Done():
		return false
	case <-c.done:
		return false
	}
}

// Logs 返回服务端最近的 showMessage/logMessage/stderr 文本。
func (c *Client) Logs() []string {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	return append([]string(nil), c.logs...)
}

// Diagnostics 返回某文件最近一次 publishDiagnostics 的结果。
func (c *Client) Diagnostics(uri string) []Diagnostic {
	c.stMu.Lock()
	defer c.stMu.Unlock()
	return append([]Diagnostic(nil), c.diags[uri]...)
}

// rootURI/rootName 是 workspace/workspaceFolders 的答案。
func (c *Client) setRoot(uri, name string) {
	c.stMu.Lock()
	c.rootURI, c.rootName = uri, name
	c.stMu.Unlock()
}

// Done 在连接断开（子进程退出或读写错误）时关闭。
func (c *Client) Done() <-chan struct{} { return c.done }

// Err 返回读循环结束的原因。
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readErr
}

// Call 发一个请求并解析 result。out 为 nil 时只等应答。
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	key := fmt.Sprintf("%d", id)
	ch := make(chan *rpcMessage, 1)
	c.pending[key] = ch
	c.mu.Unlock()

	rawID, _ := json.Marshal(id)
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			c.drop(key)
			return err
		}
		rawParams = b
	}
	if err := c.write(&rpcMessage{JSONRPC: "2.0", ID: rawID, Method: method, Params: rawParams}); err != nil {
		c.drop(key)
		return err
	}

	select {
	case msg := <-ch:
		if msg.Error != nil {
			return fmt.Errorf("%s: %s（%d）", method, msg.Error.Message, msg.Error.Code)
		}
		if out != nil && len(msg.Result) > 0 && string(msg.Result) != "null" {
			if err := json.Unmarshal(msg.Result, out); err != nil {
				return fmt.Errorf("%s: 解析结果失败: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.drop(key)
		return ctx.Err()
	case <-c.done:
		c.drop(key)
		if err := c.Err(); err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("%s: 语言服务已断开: %w", method, err)
		}
		return fmt.Errorf("%s: 语言服务已断开", method)
	}
}

func (c *Client) drop(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}

// Notify 发一条通知。
func (c *Client) Notify(method string, params any) error {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	return c.write(&rpcMessage{JSONRPC: "2.0", Method: method, Params: raw})
}

func (c *Client) write(msg *rpcMessage) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := fmt.Fprintf(c.w, "Content-Length: %d\r\n\r\n", len(raw)); err != nil {
		return err
	}
	_, err = c.w.Write(raw)
	return err
}

// Close 关掉写入端（stdin），并让在途请求返回。
func (c *Client) Close() {
	if c.closeIn != nil {
		_ = c.closeIn.Close()
	}
	c.fail(io.EOF)
}

func rangeToParams(r Range) map[string]any {
	return map[string]any{
		"start": map[string]any{
			"line": r.Start.Line,
			"character": r.Start.Character,
		},
		"end": map[string]any{
			"line": r.End.Line,
			"character": r.End.Character,
		},
	}
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if i := strings.IndexByte(line, ':'); i > 0 {
			name := strings.ToLower(strings.TrimSpace(line[:i]))
			val := strings.TrimSpace(line[i+1:])
			if name == "content-length" {
				if _, err := fmt.Sscanf(val, "%d", &length); err != nil {
					return nil, fmt.Errorf("Content-Length %q 无法解析", val)
				}
			}
		}
	}
	if length < 0 {
		return nil, errors.New("LSP 帧缺少 Content-Length")
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// WorkspaceFolder 是 workspaceFolders 的条目。
type WorkspaceFolder struct {
	URI  string `json:"uri"`
	Name string `json:"name"`
}
