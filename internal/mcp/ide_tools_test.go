package mcp

// Spring/IDE 工具的替身实现与参数搬运测试：这一层只验证协议与转发，真正的解析
// 行为在 internal/ide 里测。

import (
	"strings"
	"testing"

	"runlite/internal/git"
	"runlite/internal/ide"
)

func (f *fake) GitGraph(key string, limit int) ([]git.GraphNode, error) {
	f.gitKey = key
	return []git.GraphNode{{Hash: "abc12345", Graph: "* |", Lane: 1, Subject: "merge feature"}}, nil
}

func (f *fake) IDEModel(key string) (*ide.Model, error) {
	f.ideKey = key
	return &ide.Model{
		Dir:       "/tmp/demo",
		MainClass: "com.demo.DemoApplication",
		Endpoints: []ide.Endpoint{{Method: "GET", Path: "/api/users", Handler: "UserController.list", File: "src/main/java/com/demo/UserController.java", Line: 12, Controller: true}},
		Beans:     []ide.Bean{{Name: "userService", Kind: "Service", File: "UserService.java", Line: 6}},
		Files:     3,
	}, nil
}

func (f *fake) IDECheck(key string) ([]ide.Check, error) {
	f.ideKey = key
	return []ide.Check{{Severity: "warning", Code: "unresolved-placeholder", Message: "占位符 ${app.x} 没有定义", File: "application.yml", Line: 4}}, nil
}

func (f *fake) IDEComplete(key string, req ide.CompletionRequest) ([]ide.CompletionItem, error) {
	f.ideKey, f.ideReq = key, req
	return []ide.CompletionItem{{Label: "RestController", Insert: "RestController", Kind: "annotation"}}, nil
}

func TestSpringToolsForwardArguments(t *testing.T) {
	f := &fake{}
	resp := call(t, f, "tools/call", map[string]any{"name": "spring_model",
		"arguments": map[string]any{"project": "demo"}})
	if f.ideKey != "demo" {
		t.Errorf("key = %q, 期望 demo", f.ideKey)
	}
	text := resultText(t, resp)
	if !strings.Contains(text, "/api/users") || !strings.Contains(text, "com.demo.DemoApplication") {
		t.Errorf("结果应包含端点与启动类: %s", text)
	}

	resp = call(t, f, "tools/call", map[string]any{"name": "spring_complete",
		"arguments": map[string]any{"project": "demo", "path": "A.java", "line": float64(7), "column": float64(4), "content": "    @Rest"}})
	if f.ideReq.Path != "A.java" || f.ideReq.Line != 7 || f.ideReq.Column != 4 || f.ideReq.Content != "    @Rest" {
		t.Errorf("补全请求没有原样转发: %+v", f.ideReq)
	}
	if !strings.Contains(resultText(t, resp), "RestController") {
		t.Errorf("补全结果缺少候选: %s", resultText(t, resp))
	}

	resp = call(t, f, "tools/call", map[string]any{"name": "git_graph",
		"arguments": map[string]any{"project": "demo"}})
	if !strings.Contains(resultText(t, resp), "merge feature") {
		t.Errorf("提交图结果不对: %s", resultText(t, resp))
	}
}
