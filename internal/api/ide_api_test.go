package api

import (
	"os"
	"path/filepath"
	"testing"

	"runlite/internal/config"
	"runlite/internal/service"
)

// springTestProject 注册一个真的 Spring Boot 目录（Maven + 启动类 + 控制器 +
// application.yml），最后返回 (服务, 项目ID)。IDE 端点要的是"服务 → 扫描器 →
// HTTP 契约"整条链，所以不 mock Model。
func springTestProject(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("pom.xml", `<project>
  <parent>
    <groupId>org.springframework.boot</groupId>
    <artifactId>spring-boot-starter-parent</artifactId>
    <version>3.3.0</version>
  </parent>
  <artifactId>demo</artifactId>
  <dependencies>
    <dependency><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-web</artifactId></dependency>
  </dependencies>
</project>`)
	write("src/main/java/com/demo/DemoApplication.java", `package com.demo;

@SpringBootApplication
public class DemoApplication {
    public static void main(String[] args) {
    }
}
`)
	write("src/main/java/com/demo/HelloController.java", `package com.demo;

@RestController
@RequestMapping("/api")
public class HelloController {
    @GetMapping("/hello")
    public String hello() {
        return "hi";
    }
}
`)
	write("src/main/resources/application.yml", "server:\n  port: 18099\n")

	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: dir})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	return New(svc, "test-token"), p.ID
}

func TestIDEAndChangelistEndpoints(t *testing.T) {
	s, id := springTestProject(t)

	rr, out := doReq(t, s, "GET", "/api/projects/"+id+"/ide/model", "")
	if rr.Code != 200 {
		t.Fatalf("model 状态 = %d, body = %s", rr.Code, rr.Body.String())
	}
	if out["mainClass"] != "com.demo.DemoApplication" {
		t.Errorf("mainClass = %v", out["mainClass"])
	}
	eps, _ := out["endpoints"].([]any)
	if len(eps) != 1 {
		t.Fatalf("endpoints = %v", out["endpoints"])
	}
	ep := eps[0].(map[string]any)
	if ep["method"] != "GET" || ep["path"] != "/api/hello" {
		t.Errorf("endpoint = %v", ep)
	}

	rr, out = doReq(t, s, "GET", "/api/projects/"+id+"/ide/check", "")
	if rr.Code != 200 {
		t.Fatalf("check 状态 = %d: %s", rr.Code, rr.Body.String())
	}
	if _, ok := out["checks"].([]any); !ok {
		t.Errorf("checks = %v", out["checks"])
	}

	rr, out = doReq(t, s, "POST", "/api/projects/"+id+"/ide/complete",
		`{"path":"src/main/resources/application.yml","content":"server.po","line":1,"column":9}`)
	if rr.Code != 200 {
		t.Fatalf("complete 状态 = %d: %s", rr.Code, rr.Body.String())
	}
	items, _ := out["items"].([]any)
	if len(items) == 0 || items[0].(map[string]any)["label"] != "port" {
		t.Errorf("补全 = %v", out["items"])
	}

	rr, out = doReq(t, s, "GET", "/api/projects/"+id+"/ide/symbols?q=hello", "")
	if rr.Code != 200 {
		t.Fatalf("symbols 状态 = %d: %s", rr.Code, rr.Body.String())
	}
	syms, _ := out["symbols"].([]any)
	if len(syms) == 0 {
		t.Errorf("symbols = %v", out["symbols"])
	}

	rr, out = doReq(t, s, "POST", "/api/projects/"+id+"/changelists",
		`{"action":"create","name":"支付改动"}`)
	if rr.Code != 200 {
		t.Fatalf("changelist create 状态 = %d: %s", rr.Code, rr.Body.String())
	}
	rr, out = doReq(t, s, "POST", "/api/projects/"+id+"/changelists",
		`{"action":"assign","name":"支付改动","paths":["src/main/java/com/demo/HelloController.java"]}`)
	if rr.Code != 200 {
		t.Fatalf("changelist assign 状态 = %d: %s", rr.Code, rr.Body.String())
	}
	lists, _ := out["changelists"].([]any)
	found := false
	for _, raw := range lists {
		cl := raw.(map[string]any)
		if cl["name"] == "支付改动" {
			found = true
			if paths, _ := cl["paths"].([]any); len(paths) != 1 {
				t.Errorf("paths = %v", cl["paths"])
			}
		}
	}
	if !found {
		t.Errorf("没有支付改动列表: %v", lists)
	}
}
