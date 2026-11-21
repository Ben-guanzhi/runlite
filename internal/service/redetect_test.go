package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runlite/internal/config"
)

func writeFixture(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func mavenFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFixture(t, dir, "pom.xml", `<project><modelVersion>4.0.0</modelVersion>
  <groupId>g</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging>
  <properties><maven.compiler.source>17</maven.compiler.source></properties>
  <modules><module>app</module></modules>
</project>`)
	writeFixture(t, dir, "app/pom.xml", `<project><modelVersion>4.0.0</modelVersion><artifactId>app</artifactId>
  <build><plugins><plugin><groupId>org.springframework.boot</groupId>
  <artifactId>spring-boot-maven-plugin</artifactId></plugin></plugins></build></project>`)
	writeFixture(t, dir, "app/src/main/java/com/example/App.java",
		"package com.example;\n@SpringBootApplication\npublic class App {}\n")
	writeFixture(t, dir, "app/src/main/resources/application.yml",
		"server:\n  port: 8081\nspring:\n  profiles:\n    active: dev\n")
	writeFixture(t, dir, "app/src/main/resources/application-prod.yml", "server:\n  port: 8082\n")
	writeFixture(t, dir, "app/src/main/resources/application-dev.yml", "server:\n  port: 8083\n")
	return dir
}

// 升级前写进 projects.json 的项目没有 modules/profiles/RequiredJava；重新检测要
// 把它们补上，但不能覆盖用户改过的名字、端口和 profile。
func TestReDetectMergesUserOverrides(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(AddRequest{Dir: mavenFixture(t)})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	// 模拟老注册表记录：没有新字段，但用户改过名字/端口/profile。
	p.Modules = nil
	p.Profiles = nil
	p.RequiredJava = 0
	p.Name = "my-name"
	cfg, err := p.ActiveConfig()
	if err != nil {
		t.Fatalf("active config: %v", err)
	}
	activeID := cfg.ID
	cfg.Port = 9999
	cfg.Profile = "prod"
	if err := svc.reg.Put(p); err != nil {
		t.Fatalf("put: %v", err)
	}

	np, err := svc.ReDetect(p.ID)
	if err != nil {
		t.Fatalf("ReDetect: %v", err)
	}
	if np.ID != p.ID || np.Name != "my-name" {
		t.Fatalf("id/名字被改了：id=%s name=%s", np.ID, np.Name)
	}
	if len(np.Modules) != 1 || np.Modules[0] != "app" {
		t.Fatalf("模块列表没补回来：%+v", np.Modules)
	}
	if np.RequiredJava != 17 {
		t.Fatalf("RequiredJava = %d，想要 17", np.RequiredJava)
	}
	if len(np.Profiles) != 2 || np.Profiles[0] != "dev" {
		t.Fatalf("profiles = %+v，想要 dev 在前", np.Profiles)
	}
	if np.Active != activeID {
		t.Fatalf("选中的配置被改成 %q，想保持 %q", np.Active, activeID)
	}
	ncfg, err := np.Config(activeID)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if ncfg.Port != 9999 || ncfg.Profile != "prod" {
		t.Fatalf("用户覆盖被丢了：port=%d profile=%q", ncfg.Port, ncfg.Profile)
	}
}

func TestReDetectRefusesWhileRunning(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := svc.Start(StartRequest{Key: p.ID}); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _, _ = svc.Stop(p.ID, true) })
	if _, err := svc.ReDetect(p.ID); err == nil {
		t.Fatal("运行中重新检测应被拒绝（配置不能被替换）")
	} else if !strings.Contains(err.Error(), "正在运行") {
		t.Fatalf("错误里该说明原因，实得 %v", err)
	}
}

func TestReDetectRefusesExecProjects(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 5 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := svc.ReDetect(p.ID); err == nil {
		t.Fatal("exec 项目没有可重新检测的内容，应该报错而不是覆盖用户命令")
	} else if !strings.Contains(err.Error(), "exec") {
		t.Fatalf("错误里该说明原因，实得 %v", err)
	}
}
