package ide

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture 造一个够真实的 Spring Boot 工程：启动类、控制器、服务、配置属性类、
// application.yml、pom。
func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "pom.xml", `<project>
  <groupId>com.demo</groupId>
  <artifactId>demo</artifactId>
  <dependencies>
    <dependency><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-web</artifactId></dependency>
    <dependency><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-validation</artifactId></dependency>
  </dependencies>
</project>`)
	write(t, dir, "src/main/java/com/demo/DemoApplication.java", `package com.demo;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;

@SpringBootApplication
public class DemoApplication {
    public static void main(String[] args) {
        SpringApplication.run(DemoApplication.class, args);
    }
}
`)
	write(t, dir, "src/main/java/com/demo/web/UserController.java", `package com.demo.web;

import java.util.List;

@RestController
@RequestMapping("/api/users")
public class UserController {
    private final UserService service;

    @GetMapping
    public List<String> list() {
        return service.all();
    }

    @GetMapping("/{id}")
    public String one(@PathVariable Long id) {
        return "u";
    }

    @PostMapping(value = "/{id}/rename", produces = "text/plain")
    public String rename(@PathVariable Long id, @RequestParam String name) {
        return name;
    }
}
`)
	write(t, dir, "src/main/java/com/demo/web/RemoteClient.java", `package com.demo.web;

@RequestMapping("/remote")
public interface RemoteClient {
    @GetMapping("/ping")
    String ping();
}
`)
	write(t, dir, "src/main/java/com/demo/web/UserService.java", `package com.demo.web;

import java.util.List;

@Service
public class UserService {
    public List<String> all() {
        return List.of("a");
    }
}
`)
	write(t, dir, "src/main/java/com/demo/MailProperties.java", `package com.demo;

import org.springframework.boot.context.properties.ConfigurationProperties;

@ConfigurationProperties(prefix = "app.mail")
public class MailProperties {
    private String host;
    private int port;
}
`)
	write(t, dir, "src/main/resources/application.yml", `server:
  port: 8090
spring:
  application:
    name: demo
  datasource:
    url: jdbc:postgresql://localhost/demo
app:
  mail:
    host: smtp.demo.local
  message: ${app.missing:hello}
  greeting: ${DEMO_URL:http://localhost}
# 注释里的 server.port 不该被收集
`)
	return dir
}

func TestModelParsesSpringStructure(t *testing.T) {
	dir := fixture(t)
	m, err := NewEngine().Model(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.MainClass != "com.demo.DemoApplication" {
		t.Errorf("MainClass = %q", m.MainClass)
	}
	wantPaths := []string{"/api/users", "/api/users/{id}", "/api/users/{id}/rename", "/remote/ping"}
	var got []string
	for _, ep := range m.Endpoints {
		got = append(got, ep.Method+" "+ep.Path)
	}
	for _, w := range wantPaths {
		found := false
		for _, g := range got {
			if g == w || g == "GET "+w || g == "POST "+w {
				found = true
			}
		}
		if !found {
			t.Errorf("缺少端点 %s，实得 %v", w, got)
		}
	}
	var rename *Endpoint
	for i := range m.Endpoints {
		if strings.HasSuffix(m.Endpoints[i].Path, "/rename") {
			rename = &m.Endpoints[i]
		}
	}
	if rename == nil || rename.Method != "POST" || rename.Handler != "UserController.rename" || rename.Line == 0 {
		t.Errorf("rename 端点解析错误: %+v", rename)
	}
	if len(m.Beans) < 3 {
		t.Errorf("Bean = %+v, 期望至少 3 个", m.Beans)
	}
	var mail *ConfigProp
	for i := range m.ConfigProps {
		if m.ConfigProps[i].Class == "MailProperties" {
			mail = &m.ConfigProps[i]
		}
	}
	if mail == nil || mail.Prefix != "app.mail" {
		t.Fatalf("ConfigProps = %+v", m.ConfigProps)
	}
	if strings.Join(mail.Keys, ",") != "app.mail.host,app.mail.port" {
		t.Errorf("配置属性键 = %v", mail.Keys)
	}
	keys := map[string]bool{}
	for _, k := range m.ConfigKeys {
		keys[k.Key] = true
	}
	for _, want := range []string{"server.port", "spring.application.name", "spring.datasource.url", "app.mail.host"} {
		if !keys[want] {
			t.Errorf("配置键缺少 %s（实得 %v）", want, keys)
		}
	}
	if len(m.Dependencies) != 2 {
		t.Errorf("Dependencies = %v", m.Dependencies)
	}
}

func TestCompleteContexts(t *testing.T) {
	dir := fixture(t)
	e := NewEngine()

	t.Run("yaml key", func(t *testing.T) {
		items, err := e.Complete(dir, CompletionRequest{
			Path: "src/main/resources/application.yml", Content: "server.po", Line: 1, Column: 9,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 0 || items[0].Label != "port" {
			t.Errorf("补全 = %+v, 期望 port", items)
		}
	})
	t.Run("yaml value is not completed", func(t *testing.T) {
		items, _ := e.Complete(dir, CompletionRequest{
			Path: "src/main/resources/application.yml", Content: "server:\n  port: 80", Line: 2, Column: 12,
		})
		if len(items) != 0 {
			t.Errorf("值上下文不该补全，实得 %+v", items)
		}
	})
	t.Run("java annotation", func(t *testing.T) {
		items, err := e.Complete(dir, CompletionRequest{
			Path: "src/main/java/com/demo/web/UserController.java", Content: "    @Rest", Line: 1, Column: 9,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 || items[0].Label != "RestController" {
			t.Errorf("补全 = %+v", items)
		}
	})
	t.Run("java type", func(t *testing.T) {
		items, _ := e.Complete(dir, CompletionRequest{
			Path: "src/main/java/com/demo/web/UserController.java", Content: "    UserService s = null;", Line: 1, Column: 15,
		})
		if len(items) == 0 || items[0].Label != "UserService" {
			t.Errorf("补全 = %+v", items)
		}
	})
}

func TestChecksReportRealProblems(t *testing.T) {
	dir := fixture(t)
	write(t, dir, "src/main/java/com/demo/web/DuplicateController.java", `package com.demo.web;

@RestController
@RequestMapping("/api/users")
public class DuplicateController {
    @GetMapping
    public String list() {
        return "dup";
    }
}
`)
	checks, err := NewEngine().Check(dir)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, c := range checks {
		codes[c.Code] = true
	}
	for _, want := range []string{"duplicate-endpoint", "mapping-without-controller", "unresolved-placeholder"} {
		if !codes[want] {
			t.Errorf("缺少诊断 %s，实得 %+v", want, checks)
		}
	}
	// 大写的 ${DEMO_URL:...} 按环境变量处理，不该报。
	for _, c := range checks {
		if strings.Contains(c.Message, "DEMO_URL") {
			t.Errorf("大写占位符被误报: %+v", c)
		}
	}
}

func TestSymbolsAndDefinition(t *testing.T) {
	m, err := NewEngine().Model(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	locs := m.Symbols("usercontroller")
	if len(locs) == 0 {
		t.Fatal("没找到 UserController")
	}
	if locs[0].File == "" || locs[0].Line == 0 {
		t.Errorf("位置不完整: %+v", locs[0])
	}
	if got := m.Symbols("/api/users/{id}"); len(got) == 0 {
		t.Error("按端点路径找不到声明")
	}
}

func TestChangelistActions(t *testing.T) {
	dir := t.TempDir()
	store := NewChangelistStore(dir)
	lists, err := store.Load("proj")
	if err != nil || len(lists) != 1 || lists[0].Name != DefaultChangelist {
		t.Fatalf("初始 = %+v, %v", lists, err)
	}
	lists, err = ApplyChangelist(lists, "create", "支付改动", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	lists, err = ApplyChangelist(lists, "assign", "支付改动", []string{"src/a.java", "/src/b.java"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save("proj", lists); err != nil {
		t.Fatal(err)
	}
	lists, err = store.Load("proj")
	if err != nil {
		t.Fatal(err)
	}
	var pay *Changelist
	for i := range lists {
		if lists[i].Name == "支付改动" {
			pay = &lists[i]
		}
	}
	if pay == nil || strings.Join(pay.Paths, ",") != "src/a.java,src/b.java" {
		t.Fatalf("assign 后 = %+v", lists)
	}
	lists, err = ApplyChangelist(lists, "assign", DefaultChangelist, []string{"src/a.java"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, cl := range lists {
		for _, p := range cl.Paths {
			if p == "src/a.java" && cl.Name != DefaultChangelist {
				t.Errorf("文件同时出现在两个列表: %+v", lists)
			}
		}
	}
	lists, err = ApplyChangelist(lists, "delete", "支付改动", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, cl := range lists {
		if cl.Name == "支付改动" {
			t.Error("列表没有被删掉")
		}
		if cl.Name == DefaultChangelist && len(cl.Paths) == 0 {
			t.Error("删除列表时路径应回到默认列表")
		}
	}
}
