package detect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runlite/internal/project"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func findConfig(p *project.Project, id string) *project.LaunchConfig {
	for i := range p.Configs {
		if p.Configs[i].ID == id {
			return &p.Configs[i]
		}
	}
	return nil
}

// 多模块 Maven：每个可启动子模块要有一条自己的 -pl 配置（jrunner 的模块行），
// jib 插件要能生出一次性构建配置，根 pom 的 maven.compiler.source 要变成 RequiredJava。
func TestDetectMavenModulesJibAndRequiredJava(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "pom.xml"), `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>g</groupId><artifactId>root</artifactId><version>1</version>
  <packaging>pom</packaging>
  <properties><maven.compiler.source>17</maven.compiler.source></properties>
  <modules><module>app</module><module>app2</module><module>lib</module></modules>
  <build><plugins><plugin>
    <groupId>com.google.cloud.tools.jib</groupId><artifactId>jib-maven-plugin</artifactId>
  </plugin></plugins></build>
</project>`)

	bootPom := `<project>
  <modelVersion>4.0.0</modelVersion>
  <artifactId>%s</artifactId>
  <build><plugins><plugin>
    <groupId>org.springframework.boot</groupId><artifactId>spring-boot-maven-plugin</artifactId>
  </plugin></plugins></build>
</project>`
	writeFile(t, filepath.Join(dir, "app", "pom.xml"), strings.ReplaceAll(bootPom, "%s", "app"))
	writeFile(t, filepath.Join(dir, "app2", "pom.xml"), strings.ReplaceAll(bootPom, "%s", "app2"))
	writeFile(t, filepath.Join(dir, "lib", "pom.xml"), `<project>
  <modelVersion>4.0.0</modelVersion><artifactId>lib</artifactId>
</project>`)
	writeFile(t, filepath.Join(dir, "app", "src", "main", "java", "com", "example", "App.java"),
		"package com.example;\n\n@SpringBootApplication\npublic class App {}\n")
	writeFile(t, filepath.Join(dir, "app", "src", "main", "resources", "application.yml"),
		"server:\n  port: 8081\nspring:\n  profiles:\n    active: dev\n")
	writeFile(t, filepath.Join(dir, "app", "src", "main", "resources", "application-prod.yml"),
		"server:\n  port: 8082\n")

	res, err := Detect(dir)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	p := res.Project
	if got := strings.Join(p.Modules, ","); got != "app,app2,lib" {
		t.Fatalf("子模块列表 = %q，想要 app,app2,lib", got)
	}
	if p.RequiredJava != 17 {
		t.Fatalf("RequiredJava = %d，想要 17", p.RequiredJava)
	}
	if cfg := findConfig(p, "jib"); cfg == nil || !cfg.Build || cfg.Task != "jib:build" {
		t.Fatalf("根 pom 有 jib 插件时应生成一次性 jib 配置，实得 %+v", p.Configs)
	}
	cfg := findConfig(p, "module:app2")
	if cfg == nil {
		t.Fatalf("app2 是可启动子模块，应有自己的启动配置；实得 %+v", configIDs(p))
	}
	if cfg.Module != "app2" || cfg.Task != "spring-boot:run" || len(cfg.Args) != 2 || cfg.Args[0] != "-pl" {
		t.Fatalf("模块配置应为 mvn -pl app2 spring-boot:run，实得 %+v", cfg)
	}
	if cfg.Build {
		t.Fatal("启动配置不能被标成一次性构建")
	}
	if findConfig(p, "module:app") != nil {
		// 默认的 spring-boot-run 已经带 -pl app，不需要再重复一条。
		t.Fatalf("默认配置已覆盖启动模块 app，不该重复生成：%+v", configIDs(p))
	}
	if findConfig(p, "module:lib") != nil {
		t.Fatalf("lib 没有 Spring Boot 标记，不该有启动配置：%+v", configIDs(p))
	}
}

// Gradle：settings.gradle 的 include 变成模块列表；jib 插件生成打包配置；
// languageVersion 变成 RequiredJava。
func TestDetectGradleModulesAndJib(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "settings.gradle"), "rootProject.name = 'demo'\ninclude 'app'\ninclude 'lib'\n")
	writeFile(t, filepath.Join(dir, "build.gradle"), `plugins {
    id 'org.springframework.boot' version '3.2.0'
    id 'com.google.cloud.tools.jib' version '3.4.0'
}
java {
    toolchain { languageVersion.set(JavaLanguageVersion.of(21)) }
}
`)
	writeFile(t, filepath.Join(dir, "app", "build.gradle"), "")
	writeFile(t, filepath.Join(dir, "lib", "build.gradle"), "")

	res, err := Detect(dir)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	p := res.Project
	if got := strings.Join(p.Modules, ","); got != "app,lib" {
		t.Fatalf("子模块列表 = %q，想要 app,lib", got)
	}
	if p.RequiredJava != 21 {
		t.Fatalf("RequiredJava = %d，想要 21", p.RequiredJava)
	}
	if cfg := findConfig(p, "jib"); cfg == nil || !cfg.Build || cfg.Task != "jib" {
		t.Fatalf("应生成一次性 jib 配置，实得 %+v", configIDs(p))
	}
	cfg := findConfig(p, "module:app")
	if cfg == nil || cfg.Task != ":app:bootRun" {
		t.Fatalf("模块启动配置应为 :app:bootRun，实得 %+v", configIDs(p))
	}
	if jcfg := findConfig(p, "module:app:jib"); jcfg == nil || !jcfg.Build {
		t.Fatalf("模块打包配置缺失，实得 %+v", configIDs(p))
	}
	// 模块配置必须在默认配置之后，默认（active）不能被模块配置顶掉。
	if p.Active != "bootRun" {
		t.Fatalf("默认配置被改成 %q，想要 bootRun；configs=%+v", p.Active, configIDs(p))
	}
}

func configIDs(p *project.Project) []string {
	out := make([]string, 0, len(p.Configs))
	for _, c := range p.Configs {
		out = append(out, c.ID)
	}
	return out
}
