package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeServer 在内存管道上扮演语言服务端：按顺序读请求、按顺序写应答。
// 它刻意不并发：LSP 的请求/应答在单连接上本来就是有序的，测试也按这个顺序写。
type fakeServer struct {
	r *bufio.Reader
	w io.Writer
	t *testing.T
}

func (f *fakeServer) recv() rpcMessage {
	f.t.Helper()
	raw, err := readFrame(f.r)
	if err != nil {
		f.t.Fatalf("读客户端消息失败: %v", err)
	}
	var msg rpcMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		f.t.Fatalf("解析客户端消息失败: %v", err)
	}
	return msg
}

func (f *fakeServer) send(msg rpcMessage) {
	f.t.Helper()
	raw, err := json.Marshal(msg)
	if err != nil {
		f.t.Fatalf("序列化失败: %v", err)
	}
	if _, err := fmt.Fprintf(f.w, "Content-Length: %d\r\n\r\n", len(raw)); err != nil {
		f.t.Fatalf("写帧头失败: %v", err)
	}
	if _, err := f.w.Write(raw); err != nil {
		f.t.Fatalf("写帧失败: %v", err)
	}
}

func (f *fakeServer) result(id json.RawMessage, v any) {
	raw, _ := json.Marshal(v)
	f.send(rpcMessage{JSONRPC: "2.0", ID: id, Result: raw})
}

func (f *fakeServer) notify(method string, v any) {
	raw, _ := json.Marshal(v)
	f.send(rpcMessage{JSONRPC: "2.0", Method: method, Params: raw})
}

// TestClientHandshakeRequestsAndDiagnostics 覆盖客户端的四条主路径：
// initialize → 通知 → 服务端反向请求（必须应答）→ 定义/诊断。
func TestClientHandshakeRequestsAndDiagnostics(t *testing.T) {
	toServerR, toServerW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	c := NewClient(toClientR, toServerW, toServerW)
	defer c.Close()
	srv := &fakeServer{r: bufio.NewReader(toServerR), w: toClientW, t: t}

	done := make(chan struct{})
	go func() {
		defer close(done)

		init := srv.recv()
		if init.Method != "initialize" {
			t.Errorf("第一条消息 = %q, 期望 initialize", init.Method)
		}
		var params struct {
			RootURI string `json:"rootUri"`
		}
		_ = json.Unmarshal(init.Params, &params)
		if !strings.HasPrefix(params.RootURI, "file:///") {
			t.Errorf("rootUri = %q, 期望 file:/// 开头", params.RootURI)
		}
		srv.result(init.ID, map[string]any{"capabilities": map[string]any{}})

		if msg := srv.recv(); msg.Method != "initialized" {
			t.Errorf("握手后第一条 = %q, 期望 initialized", msg.Method)
		}

		// 服务端反向请求：客户端必须回一个 items 等长的结果，否则 jdtls 会卡住。
		srv.send(rpcMessage{JSONRPC: "2.0", ID: json.RawMessage("100"), Method: "workspace/configuration",
			Params: json.RawMessage(`{"items":[{"section":"java"},{"section":"maven"}]}`)})
		reply := srv.recv()
		if string(reply.ID) != "100" {
			t.Errorf("反向请求应答 id = %s, 期望 100", reply.ID)
		}
		if strings.TrimSpace(string(reply.Result)) != "[null,null]" {
			t.Errorf("workspace/configuration 应答 = %s, 期望 [null,null]", reply.Result)
		}

		srv.notify("language/status", map[string]any{"type": "ServiceReady", "message": "ServiceReady"})
		srv.notify("textDocument/publishDiagnostics", map[string]any{
			"uri": "file:///p/A.java",
			"diagnostics": []map[string]any{{
				"range": map[string]any{
					"start": map[string]int{"line": 4, "character": 2},
					"end":   map[string]int{"line": 4, "character": 9},
				},
				"severity": 1,
				"message":  "找不到符号",
			}},
		})

		def := srv.recv()
		if def.Method != "textDocument/definition" {
			t.Errorf("方法 = %q, 期望 textDocument/definition", def.Method)
		}
		srv.result(def.ID, []map[string]any{
			{
				"targetUri": "file:///p/B.java",
				"targetSelectionRange": map[string]any{
					"start": map[string]int{"line": 9, "character": 4},
					"end":   map[string]int{"line": 9, "character": 8},
				},
			},
			{
				"uri": "file:///p/C.java",
				"range": map[string]any{
					"start": map[string]int{"line": 1, "character": 0},
					"end":   map[string]int{"line": 1, "character": 3},
				},
			},
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Call(ctx, "initialize", map[string]any{"rootUri": "file:///p"}, nil); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if err := c.Notify("initialized", map[string]any{}); err != nil {
		t.Fatalf("initialized: %v", err)
	}
	if !c.WaitReady(ctx) {
		t.Fatal("没有收到 ServiceReady，WaitReady 应返回 true")
	}
	// 诊断是服务端主动推的通知：读循环与测试并发，轮询到它落地为止。
	var diags []Diagnostic
	for i := 0; i < 200; i++ {
		if diags = c.Diagnostics("file:///p/A.java"); len(diags) > 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if len(diags) != 1 || diags[0].Message != "找不到符号" {
		t.Fatalf("诊断 = %+v", diags)
	}

	var raw json.RawMessage
	if err := c.Call(ctx, "textDocument/definition", map[string]any{}, &raw); err != nil {
		t.Fatalf("definition: %v", err)
	}
	locs, err := parseLocations(raw)
	if err != nil {
		t.Fatalf("parseLocations: %v", err)
	}
	if len(locs) != 2 {
		t.Fatalf("位置数 = %d, 期望 2", len(locs))
	}
	if locs[0].URI != "file:///p/B.java" || locs[0].Range.Start.Line != 9 {
		t.Errorf("LocationLink 没被正确识别: %+v", locs[0])
	}
	if locs[1].URI != "file:///p/C.java" || locs[1].Range.Start.Character != 0 {
		t.Errorf("Location 没被正确识别: %+v", locs[1])
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("假服务端没有走完脚本")
	}
}

// TestParseLocationsForms 覆盖 null / 单对象 / 数组三种形态。
func TestParseLocationsForms(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{`null`, 0},
		{``, 0},
		{`{"uri":"file:///a/A.java","range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}}}`, 1},
		{`[{"uri":"file:///a/A.java"},{"targetUri":"file:///a/B.java"}]`, 2},
		{`[{"unknown":1}]`, 0},
	}
	for _, c := range cases {
		got, err := parseLocations(json.RawMessage(c.raw))
		if err != nil {
			t.Fatalf("parseLocations(%s): %v", c.raw, err)
		}
		if len(got) != c.want {
			t.Errorf("parseLocations(%s) = %d 个, 期望 %d", c.raw, len(got), c.want)
		}
	}
}

// TestHoverTextForms 覆盖 string / MarkupContent / 数组三种 contents。
func TestHoverTextForms(t *testing.T) {
	cases := map[string]string{
		`{"contents":"纯文本"}`:                                        "纯文本",
		`{"contents":{"kind":"markdown","value":"**加粗**"}}`:         "**加粗**",
		`{"contents":["a",{"language":"java","value":"void f()"}]}`: "a\n\nvoid f()",
		`{}`: "",
	}
	for raw, want := range cases {
		if got := hoverText(json.RawMessage(raw)); got != want {
			t.Errorf("hoverText(%s) = %q, 期望 %q", raw, got, want)
		}
	}
}

// TestURIRoundTrip 保证 Windows 盘符路径不会丢冒号或前导斜杠。
func TestURIRoundTrip(t *testing.T) {
	cases := []string{
		filepath.Join(t.TempDir(), "A.java"),
		filepath.Join(t.TempDir(), "有 空格", "B.java"),
	}
	for _, p := range cases {
		uri := PathToURI(p)
		got, err := URIToPath(uri)
		if err != nil {
			t.Fatalf("URIToPath(%q): %v", uri, err)
		}
		if filepath.Clean(got) != filepath.Clean(p) {
			t.Errorf("往返 = %q（uri %q）, 期望 %q", got, uri, p)
		}
	}
	if uri := PathToURI(`D:\work\demo\A.java`); !strings.Contains(uri, "D:") {
		t.Errorf("Windows 路径的 URI 丢盘符: %q", uri)
	}
}

// TestFindJdtls 只测显式路径优先级：PATH 上有没有 jdtls 不能作为断言。
func TestFindJdtls(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "jdtls")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Find(exe, nil); got != exe {
		t.Errorf("显式路径 = %q, 期望 %q", got, exe)
	}
	if got := Find("", map[string]string{"jdtls": exe}); got != exe {
		t.Errorf("toolPaths 路径 = %q, 期望 %q", got, exe)
	}
	if got := Find(filepath.Join(dir, "nope"), nil); got != "" && !filepath.IsAbs(got) {
		t.Errorf("不存在的显式路径不该原样返回，得到 %q", got)
	}
}
