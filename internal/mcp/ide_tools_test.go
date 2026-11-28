package mcp

// Spring/IDE 工具的替身实现与参数搬运测试：这一层只验证协议与转发，真正的解析
// 行为在 internal/ide 里测。

import (
	"strings"
	"testing"

	"runlite/internal/git"
	"runlite/internal/ide"
	"runlite/internal/service"
	"runlite/internal/testrun"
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

func (f *fake) JavaDefinition(key string, req ide.PositionRequest) ([]ide.Location, error) {
	f.ideKey, f.javaReq = key, req
	return []ide.Location{{File: "src/main/java/com/demo/User.java", Line: 7, Kind: "java"}}, nil
}

func (f *fake) JavaHover(key string, req ide.PositionRequest) (*ide.Hover, error) {
	f.ideKey, f.javaReq = key, req
	return &ide.Hover{Text: "class User"}, nil
}

func (f *fake) RunTests(key, filter string) (*service.TestOutcome, error) {
	f.testKey, f.testFilter = key, filter
	return &service.TestOutcome{
		State: "done", Command: "mvn test",
		Report: &testrun.Report{Tests: 2, Passed: true, Cases: []testrun.Case{{Name: "ok", Status: "passed"}}},
	}, nil
}

func TestTestProjectToolForwardsFilter(t *testing.T) {
	f := &fake{}
	resp := call(t, f, "tools/call", map[string]any{"name": "test_project",
		"arguments": map[string]any{"project": "demo", "filter": "UserServiceTest"}})
	if f.testKey != "demo" || f.testFilter != "UserServiceTest" {
		t.Errorf("测试请求没有原样转发: key=%q filter=%q", f.testKey, f.testFilter)
	}
	if out := resultText(t, resp); !strings.Contains(out, "\"passed\": true") {
		t.Errorf("测试结果 = %q", out)
	}
}

func TestJavaToolsForwardArguments(t *testing.T) {
	f := &fake{}
	resp := call(t, f, "tools/call", map[string]any{"name": "java_definition",
		"arguments": map[string]any{"project": "demo", "path": "A.java", "line": float64(3), "column": float64(5)}})
	if f.ideKey != "demo" {
		t.Errorf("key = %q, 期望 demo", f.ideKey)
	}
	if f.javaReq.Path != "A.java" || f.javaReq.Line != 3 || f.javaReq.Column != 5 {
		t.Errorf("定义请求没有原样转发: %+v", f.javaReq)
	}
	if out := resultText(t, resp); !strings.Contains(out, "User.java") {
		t.Errorf("定义结果 = %q, 期望包含 User.java", out)
	}

	resp = call(t, f, "tools/call", map[string]any{"name": "java_hover",
		"arguments": map[string]any{"project": "demo", "path": "A.java", "line": float64(9), "column": float64(0)}})
	if f.javaReq.Line != 9 {
		t.Errorf("悬停请求没有原样转发: %+v", f.javaReq)
	}
	if out := resultText(t, resp); !strings.Contains(out, "class User") {
		t.Errorf("悬停结果 = %q", out)
	}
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
