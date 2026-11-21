// Package detect 把一个目录识别为「可启动的 Spring Boot 项目」，并生成默认启动配置。
//
// 只认 Spring Boot：这是本编辑器唯一支持的开发形态。判据是三条之一——
// Maven 的 spring-boot-starter-parent / spring-boot-maven-plugin、
// Gradle 的 org.springframework.boot 插件、或源码里的 @SpringBootApplication
// （多模块 reactor 里父 pom 常常只在远端，本地只能靠启动类认出来）。
//
// 纯 Java 工程（没有 Spring Boot 插件与启动类）、Node/前端工程一律拒绝，并在
// 错误里说清缺什么——比"添加成功但启动永远失败"诚实。
package detect

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"runlite/internal/project"
)

// Result 是检测输出；Project 字段不含 ID/AddedAt，由调用方补齐。
type Result struct {
	Project    *project.Project
	SubModules []string // 子模块列表（Gradle/Maven）
}

type buildInfo struct {
	kind           project.Kind
	name           string
	configs        []project.LaunchConfig
	notes          []string
	hasJava        bool
	hasPkgJS       bool
	profiles       []string
	defaultProfile string
	subModules     []string // 子模块（Gradle/Maven）
	gradleVersion  string   // Gradle wrapper 版本
	requiredJava   int      // 工程声明的 JDK 主版本（0 = 未声明）
}

// ErrNotSpringBoot 是「目录存在但不是 Spring Boot 工程」的统称，便于调用方
// （CLI/GUI/MCP）用同一句话回应用户，而不是各自拼文案。
var ErrNotSpringBoot = fmt.Errorf("不是 Spring Boot 工程")

// Detect 按 Spring Boot 工程识别目录：Maven > Gradle > 可执行 Boot jar。
//
// 非 Spring Boot 的目录返回包着 ErrNotSpringBoot 的错误，错误文本里点名缺什么。
func Detect(dir string) (*Result, error) {
	dir, err := project.NormalizeDir(dir)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s 不是目录", dir)
	}

	var info *buildInfo
	switch {
	case has(dir, "pom.xml"):
		info, err = fromMaven(dir)
	case findGradleBuild(dir) != "":
		info, err = fromGradle(dir, findGradleBuild(dir))
	default:
		// 没有构建文件时只接受「已经打好的 Boot jar」——这是运行既有产物，
		// 仍然属于 Spring Boot 开发闭环的一部分（比如从同事那里拿到的发行包）。
		if j := findJar(dir); j != "" {
			info, err = fromJar(dir, j)
		} else if has(dir, "package.json") {
			return nil, fmt.Errorf("%w：%s 是 Node/前端工程（有 package.json 但没有 pom.xml/build.gradle）", ErrNotSpringBoot, dir)
		} else {
			return nil, fmt.Errorf("%w：%s 里没有 pom.xml、build.gradle(.kts) 或可执行的 *.jar", ErrNotSpringBoot, dir)
		}
	}
	if err != nil {
		return nil, err
	}
	if info.hasJava && info.hasPkgJS {
		info.notes = append(info.notes, "同目录存在 package.json，按 Spring Boot 后端处理（前端请用各自的工具链）")
	}
	if len(info.configs) == 0 {
		return nil, fmt.Errorf("%w：目录 %s 识别为 %s，但没能推导出启动命令", ErrNotSpringBoot, dir, info.kind)
	}
	for i := range info.configs {
		if info.configs[i].ID == "" {
			info.configs[i].ID = string(info.kind) + "-" + strconv.Itoa(i+1)
		}
		if info.configs[i].Label == "" {
			info.configs[i].Label = info.configs[i].ID
		}
	}
	name := info.name
	if name == "" {
		name = filepath.Base(dir)
	}
	active := pickActiveConfig(info.configs)
	return &Result{
		Project: &project.Project{
			Name:           name,
			Dir:            filepath.ToSlash(dir),
			Kind:           info.kind,
			Configs:        info.configs,
			Active:         active,
			Notes:          info.notes,
			Profiles:       info.profiles,
			DefaultProfile: info.defaultProfile,
			Modules:        info.subModules,
			RequiredJava:   info.requiredJava,
		},
		SubModules: info.subModules,
	}, nil
}

// pickActiveConfig 从检测出的配置里挑默认（active）那一个。
//
// 默认是第一个配置；但对 Windows 上这个规模的 Spring Boot 项目，spring-boot:run 的
// 命令行会超过 Windows 的 CreateProcess 上限（本机 lgsy-app 的 classpath 有几百个 jar，
// 报 error=206，且是确定性失败），反而是检测到的 java-jar 配置（target/dist/**/app.jar
// 带着 lib/，能直接跑）才能用。所以当存在可运行的装配 jar 时，把 java-jar 提升为默认。
func pickActiveConfig(configs []project.LaunchConfig) string {
	if len(configs) == 0 {
		return ""
	}
	for _, c := range configs {
		t := strings.TrimSpace(c.Task)
		if strings.HasPrefix(t, "-jar ") {
			jar := strings.TrimSpace(strings.TrimPrefix(t, "-jar"))
			if jar != "" && hasLibSibling(jar) {
				return c.ID
			}
		}
	}
	return configs[0].ID
}

func has(dir, file string) bool {
	st, err := os.Stat(filepath.Join(dir, file))
	return err == nil && !st.IsDir()
}

// item 是一个候选 jar 及其修改时间，供 jarsIn/assemblyJars 等按新旧排序。
type item struct {
	path string
	mod  int64
}

func fromMaven(dir string) (*buildInfo, error) {
	pom, err := parsePom(filepath.Join(dir, "pom.xml"))
	if err != nil {
		return nil, err
	}
	info := &buildInfo{kind: project.KindMaven, name: pom.artifactId, hasJava: true, subModules: pom.modules, requiredJava: requiredJavaOf(dir)}
	info.hasPkgJS = has(dir, "package.json")
	// 多模块 reactor：根 pom 只负责聚合，启动类在子模块里。只看根 pom 会把这种项目
	// 识别成"没有可跑配置"（本机实测 lgsy-app 就是这样，start 只会去 mvn package）。
	bootRel := ""
	bootDir := dir
	if !pom.springBoot {
		if rel, ok := findBootModule(dir, "", 0); ok {
			bootRel, bootDir = rel, filepath.Join(dir, filepath.FromSlash(rel))
		}
	}
	// 这个编辑器只做 Spring Boot：既没有 boot 插件/parent，模块里也没有
	// @SpringBootApplication 的纯 Java 工程直接拒绝，说清缺什么。
	if !pom.springBoot && bootRel == "" {
		return nil, fmt.Errorf("%w：%s 的 pom.xml 未声明 spring-boot-starter-parent / spring-boot-maven-plugin，"+
			"模块里也没找到 @SpringBootApplication 启动类", ErrNotSpringBoot, dir)
	}
	info.profiles = detectProfiles(bootDir)
	info.defaultProfile = detectDefaultProfile(bootDir)
	port := mavenServerPort(bootDir, "")
	cfg := project.LaunchConfig{
		ID: "spring-boot-run", Label: "mvn spring-boot:run", Task: "spring-boot:run", Port: port,
	}
	// 单 JVM 是默认：应用跑进 Maven 这个 JVM，不 fork 第二个——内存省一个应用 JVM 的堆，
	// 进程树变成一个，kill 一次停整个服务，Windows 上也不再有 classpath 过长（error 206）。
	single := true
	cfg.SingleJVM = &single
	if bootRel != "" {
		cfg.Args = []string{"-pl", bootRel}
		cfg.Label = "mvn -pl " + bootRel + " spring-boot:run"
		info.notes = append(info.notes, "启动模块在 "+bootRel+"：-pl 只启动它，依赖模块取本地仓库（改了依赖请先 mvn install -DskipTests）")
	}
	info.configs = append(info.configs, cfg)
	// direct-main：Maven 只负责解析 classpath 和编译，应用用单个 java JVM 直接跑 main，
	// 不再包一层 Maven JVM、也不再 fork 应用 JVM——这是 IDEA 的启动方式，省一个 JVM 的堆。
	// 首次启动要编译一次（mvn process-classes），改了依赖后要重跑。
	if main := findMainClass(bootDir); main != "" {
		dcfg := project.LaunchConfig{
			ID: "direct-main", Label: "java " + main, Task: "direct-main", Port: port, MainClass: main,
		}
		if bootRel != "" {
			dcfg.Args = []string{"-pl", bootRel}
		}
		info.configs = append(info.configs, dcfg)
		info.notes = append(info.notes, "direct-main：单 JVM 直跑 "+main+"（Maven 解析 classpath，应用不进 Maven 也不额外 fork JVM）")
	}
	info.configs = append(info.configs, project.LaunchConfig{
		ID: "package", Label: "mvn package -DskipTests", Task: "package", Args: []string{"-DskipTests"}, Port: port,
		Build: true,
	})
	if jar := firstBuiltJar(bootDir); jar != "" {
		info.configs = append(info.configs, project.LaunchConfig{
			ID: "java-jar", Label: "java -jar " + filepath.ToSlash(jar), Task: "-jar " + filepath.ToSlash(jar), Port: port,
		})
		info.notes = append(info.notes, "检测到已构建产物，可用 java -jar 配置跳过每次编译")
	}
	// jrunner 的"打包"走 jib：镜像由工程自己的 build.gradle/pom 决定，runlite 只负责
	// 把 jib:build 跑起来并让日志说话。没有 jib 插件就不造这个按钮的有效目标。
	if jibInBuildFile(filepath.Join(dir, "pom.xml")) {
		info.configs = append(info.configs, project.LaunchConfig{
			ID: "jib", Label: "mvn jib:build", Task: "jib:build", Build: true,
		})
		info.notes = append(info.notes, "检测到 jib-maven-plugin：打包按钮会执行 jib:build 推送镜像")
	}
	// 每个可启动的子模块各给一条配置（jrunner 的模块行一键启动）：
	// 根模块已有上面的默认配置，这里只补别的模块。
	seenModule := map[string]bool{}
	for _, rel := range pom.modules {
		rel = strings.TrimSpace(filepath.ToSlash(rel))
		if rel == "" || rel == "." || rel == bootRel || seenModule[rel] {
			continue
		}
		seenModule[rel] = true
		modDir := filepath.Join(dir, filepath.FromSlash(rel))
		if st, err := os.Stat(modDir); err != nil || !st.IsDir() || !moduleBoot(modDir) {
			continue
		}
		info.configs = append(info.configs, project.LaunchConfig{
			ID: "module:" + rel, Module: rel, Label: "mvn -pl " + rel + " spring-boot:run",
			Task: "spring-boot:run", Args: []string{"-pl", rel}, Port: mavenServerPort(modDir, ""),
		})
		if jibInBuildFile(filepath.Join(modDir, "pom.xml")) {
			info.configs = append(info.configs, project.LaunchConfig{
				ID: "module:" + rel + ":jib", Module: rel, Label: "mvn -pl " + rel + " jib:build",
				Task: "jib:build", Args: []string{"-pl", rel}, Build: true,
			})
		}
	}
	return info, nil
}

// findBootModule 顺着根 pom 的 <modules> 找出真正可启动的那个模块，返回它相对根目录
// 的斜杠路径。判据用两条：模块 pom 里出现 spring-boot 插件/parent，或模块源码里有
// @SpringBootApplication。第二条是必须的——本机 lgsy-app 的 boot 插件全在远端父 pom
// （dcode-parent）里，本地每个 pom 都搜不到那个字符串，只认插件就等于判定"整个项目不可启动"。
// 限深是为了不去扫 target/ 里解出来的 pom，也不在超大 monorepo 里全量遍历。
func findBootModule(dir, rel string, depth int) (string, bool) {
	if depth > 3 {
		return "", false
	}
	p, err := parsePom(filepath.Join(dir, "pom.xml"))
	if err != nil {
		return "", false
	}
	if depth > 0 && p.packaging != "pom" && (p.springBoot || hasSpringBootApplication(dir)) {
		return rel, true
	}
	for _, m := range p.modules {
		clean := filepath.ToSlash(filepath.Join(rel, m))
		if clean == rel {
			continue
		}
		switch path.Base(clean) {
		case "target", "node_modules", ".":
			continue
		}
		if r, ok := findBootModule(filepath.Join(dir, filepath.FromSlash(m)), clean, depth+1); ok {
			return r, true
		}
	}
	return "", false
}

// hasSpringBootApplication 在模块自己的 src/main/java 里找启动类；隐藏目录（本机有
// .kilo/worktrees 里的同名副本）不进，免得把别人的工作树当成启动模块。
func hasSpringBootApplication(dir string) bool {
	return findMainClass(dir) != ""
}

// findMainClass 在 src/main/java 里找带 @SpringBootApplication 的启动类，返回全限定名
// （包名.类名）。direct-main 配置靠它直接跑 main；包名从 package 声明取，类名用文件名。
func findMainClass(dir string) string {
	root := filepath.Join(dir, "src", "main", "java")
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return ""
	}
	found := ""
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if found != "" || !strings.HasSuffix(d.Name(), ".java") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(raw), "@SpringBootApplication") {
			return nil
		}
		if fqn := javaClassName(p, raw); fqn != "" {
			found = fqn
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// javaClassName 从源文件还原全限定类名：package 声明 + 文件名（去掉 .java）。
func javaClassName(srcPath string, raw []byte) string {
	pkg := ""
	if m := reJavaPackage.FindSubmatch(raw); m != nil {
		pkg = string(m[1])
	}
	base := strings.TrimSuffix(filepath.Base(srcPath), ".java")
	if pkg != "" {
		return pkg + "." + base
	}
	return base
}

func findGradleBuild(dir string) string {
	for _, f := range []string{"build.gradle.kts", "build.gradle"} {
		if has(dir, f) {
			return f
		}
	}
	return ""
}

// detectGradleWrapper 检测 Gradle wrapper 配置，返回 wrapper.properties 路径和 Gradle 版本号。
func detectGradleWrapper(dir string) (path, version string) {
	wrapperProps := filepath.Join(dir, "gradle", "wrapper", "gradle-wrapper.properties")
	if !has(dir, "gradle/wrapper/gradle-wrapper.properties") && !has(dir, "gradlew.bat") && !has(dir, "gradlew") {
		return "", ""
	}
	raw, err := os.ReadFile(wrapperProps)
	if err != nil {
		return "", ""
	}
	text := strings.ReplaceAll(string(raw), "\r", "")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "distribution=") {
			dist := strings.TrimPrefix(line, "distribution=")
			// 处理 url=https://... 或 zipUrl=https://...
			dist = strings.TrimSuffix(dist, "/")
			if idx := strings.Index(dist, "release"); idx >= 0 {
				parts := strings.Split(dist[idx:], "/")
				if len(parts) > 1 {
					dist = parts[1]
				}
			}
			// 从 URL 中提取版本号（如 8.5/bin/grandle-8.5.zip -> 8.5）
			version = strings.TrimSuffix(dist, ".zip")
			if strings.Contains(version, "/") {
				parts := strings.Split(version, "/")
				version = parts[len(parts)-1]
			}
			version = strings.TrimPrefix(version, "gradle-")
		} else if strings.HasPrefix(line, "distributionPath=") {
			path = strings.TrimPrefix(line, "distributionPath=")
		}
	}
	return path, version
}

func fromGradle(dir, buildFile string) (*buildInfo, error) {
	info := &buildInfo{kind: project.KindGradle, name: gradleRootName(dir), hasJava: true, requiredJava: requiredJavaOf(dir)}
	_, info.gradleVersion = detectGradleWrapper(dir)
	if info.gradleVersion != "" {
		info.notes = append(info.notes, fmt.Sprintf("Gradle version %s (from wrapper)", info.gradleVersion))
	}

	// 读取 settings.gradle 提取子模块列表
	info.subModules = gradleSubModules(dir)

	info.hasPkgJS = has(dir, "package.json")
	info.profiles = detectProfiles(dir)
	info.defaultProfile = detectDefaultProfile(dir)
	body, _ := os.ReadFile(filepath.Join(dir, buildFile))
	isBoot := strings.Contains(string(body), "org.springframework.boot") || strings.Contains(string(body), "spring-boot")
	wrapper := has(dir, "gradlew.bat") || has(dir, "gradlew")
	port := mavenServerPort(dir, "")
	// 只支持 Spring Boot：Gradle 工程没有 boot 插件、子模块里也没有启动类时拒绝。
	if !isBoot && !hasBootSubModule(info.subModules, dir) {
		return nil, fmt.Errorf("%w：%s 的 %s 未应用 org.springframework.boot 插件，"+
			"子模块里也没找到 @SpringBootApplication 启动类", ErrNotSpringBoot, dir, buildFile)
	}
	if isBoot {
		info.configs = append(info.configs, project.LaunchConfig{
			ID: "bootRun", Label: "gradlew bootRun", Task: "bootRun", Port: port,
		})
	}
	if !wrapper {
		info.notes = append(info.notes, "未发现 gradlew，将使用系统 PATH 中的 gradle（版本可能与工程要求不一致）")
	}
	// jrunner 的"打包"：有 jib 插件就走 jib，没有就显式给一个 build 配置（一次性任务）。
	if jibInBuildFile(filepath.Join(dir, buildFile)) {
		info.configs = append(info.configs, project.LaunchConfig{
			ID: "jib", Label: "gradlew jib", Task: "jib", Build: true,
		})
		info.notes = append(info.notes, "检测到 jib 插件：打包按钮会执行 jib 推送镜像")
	}
	// 子模块一行一份 run/打包配置（Gradle 任务路径 :a:b:bootRun / :a:b:jib）。
	for _, rel := range info.subModules {
		rel = strings.Trim(strings.TrimSpace(filepath.ToSlash(rel)), "/")
		if rel == "" || rel == "." {
			continue
		}
		modDir := filepath.Join(dir, filepath.FromSlash(rel))
		if st, err := os.Stat(modDir); err != nil || !st.IsDir() {
			continue
		}
		if !isBoot && !moduleBoot(modDir) {
			continue
		}
		taskRel := ":" + strings.ReplaceAll(rel, "/", ":")
		info.configs = append(info.configs, project.LaunchConfig{
			ID: "module:" + rel, Module: rel, Label: "gradlew " + taskRel + ":bootRun", Task: taskRel + ":bootRun",
		})
		if jibInBuildFile(filepath.Join(modDir, buildFile)) || jibInBuildFile(filepath.Join(dir, buildFile)) {
			info.configs = append(info.configs, project.LaunchConfig{
				ID: "module:" + rel + ":jib", Module: rel, Label: "gradlew " + taskRel + ":jib", Task: taskRel + ":jib", Build: true,
			})
		}
	}
	return info, nil
}

// gradleSubModules 从 settings.gradle(.kts) 中提取子模块列表
func gradleSubModules(dir string) []string {
	settings := filepath.Join(dir, "settings.gradle.kts")
	if st, err := os.Stat(settings); err != nil || st.IsDir() {
		settings = filepath.Join(dir, "settings.gradle")
	}
	raw, err := os.ReadFile(settings)
	if err != nil {
		return nil
	}
	text := strings.ReplaceAll(string(raw), "\r", "")
	var modules []string

	// 匹配 include("module-name") 或 include(":module-name") 或 include(file("..."))
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		// 去掉注释
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}

		// 匹配 include(":xxx") 或 include("xxx")
		if matches := reInclude.FindStringSubmatch(line); matches != nil {
			mod := strings.TrimPrefix(matches[2], ":")
			mod = strings.Trim(mod, "\"'")
			if mod != "" {
				modules = append(modules, mod)
			}
		}
	}

	// 也试试从 build.gradle 找 subprojects {}
	buildGrd := filepath.Join(dir, "build.gradle.kts")
	if has(dir, "build.gradle.kts") {
		buildGrd = filepath.Join(dir, "build.gradle")
	}
	raw, err = os.ReadFile(buildGrd)
	if err == nil {
		text := strings.ReplaceAll(string(raw), "\r", "")
		inSubprojects := false
		for _, line := range strings.Split(text, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "subprojects ") {
				inSubprojects = true
				continue
			}
			if inSubprojects {
				indent := len(line) - len(strings.TrimLeft(line, " \t"))
				if trimmed != "" && indent == 0 {
					inSubprojects = false
					continue
				}
				// 匹配 "module" 或 'module'
				if m := reQuotedModule.FindStringSubmatch(trimmed); m != nil {
					modules = append(modules, m[1])
				}
			}
		}
	}

	return uniqueStrings(modules)
}

// 两种写法都要认：Kotlin DSL 的 include(":a") 和 Groovy 的 include ':a'。
// jrunner 的 parseGradleIncludes 也是这两条路都走（它的语句判定允许不入括号）。
var reInclude = regexp.MustCompile(`include\s*\(?\s*["'](:?)([^"')]+)["']`)
var reQuotedModule = regexp.MustCompile(`["']([A-Za-z0-9_-]+)["']`)

// uniqueStrings 返回去重后的字符串列表（保持原有顺序）
func uniqueStrings(src []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, s := range src {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ---- 模块级特征（jrunner Models.swift 里 makeModule 的 Go 对应物）----

// moduleBoot 判断一个子模块是否值得给它一条 bootRun 配置：本模块构建文件声明了
// Spring Boot 插件/parent，或源码里有 @SpringBootApplication。只看这一层，不递归。
func moduleBoot(dir string) bool {
	if hasSpringBootApplication(dir) {
		return true
	}
	for _, n := range []string{"build.gradle", "build.gradle.kts", "pom.xml"} {
		raw, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		s := string(raw)
		if strings.Contains(s, "org.springframework.boot") ||
			strings.Contains(s, "spring-boot-maven-plugin") ||
			strings.Contains(s, "spring-boot-starter-parent") {
			return true
		}
	}
	return false
}

var reJibBlock = regexp.MustCompile(`(?i)\bjib\s*\{`)
var reJibID = regexp.MustCompile(`(?i)\bid\s*\(?\s*["']jib["']`)

// jibInBuildFile 在构建文件里找 jib 插件声明（Gradle: id 'jib' / jib { ... }；
// Maven: jib-maven-plugin）。找到才给"打包"一条有意义的 jib 目标。
func jibInBuildFile(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	s := string(raw)
	return strings.Contains(s, "com.google.cloud.tools.jib") ||
		strings.Contains(s, "jib-maven-plugin") ||
		reJibBlock.MatchString(s) ||
		reJibID.MatchString(s)
}

var reRequiredJava = []*regexp.Regexp{
	regexp.MustCompile(`languageVersion\.set\(JavaLanguageVersion\.of\((\d+)\)\)`),
	regexp.MustCompile(`sourceCompatibility\s*=\s*JavaVersion\.VERSION_(\d+)`),
	regexp.MustCompile(`targetCompatibility\s*=\s*JavaVersion\.VERSION_(\d+)`),
	regexp.MustCompile(`<maven\.compiler\.source>\s*(\d+)`),
	regexp.MustCompile(`<java\.version>\s*(\d+)`),
}

// requiredJavaOf 读出工程声明的 JDK 主版本，0 表示没声明。
func requiredJavaOf(dir string) int {
	for _, n := range []string{"build.gradle.kts", "build.gradle", "pom.xml"} {
		raw, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		for _, re := range reRequiredJava {
			if m := re.FindSubmatch(raw); m != nil {
				if v, err := strconv.Atoi(string(m[1])); err == nil && v > 0 {
					return v
				}
			}
		}
	}
	return 0
}

func fromJar(dir, jarPath string) (*buildInfo, error) {
	rel := filepath.ToSlash(strings.TrimPrefix(filepath.ToSlash(jarPath), filepath.ToSlash(dir)+"/"))
	return &buildInfo{
		kind: project.KindJar,
		name: strings.TrimSuffix(filepath.Base(jarPath), ".jar"),
		configs: []project.LaunchConfig{{
			ID: "java-jar", Label: "java -jar " + rel, Task: "-jar " + rel,
			Port: jarServerPort(dir),
		}},
		notes: []string{"直接用已打好的 Spring Boot 可执行 jar 运行；要改代码请指向源码工程"},
	}, nil
}

// findJar 找一个确实能跑的 Spring Boot 可执行 jar。只看文件名不算数：
// 随便一个依赖 jar 也长得像 *.jar，必须读 MANIFEST 确认是 Boot 的 repackage 产物。
func findJar(dir string) string {
	candidates := []string{filepath.Join(dir, "build", "libs"), filepath.Join(dir, "target"), dir}
	for _, c := range candidates {
		for _, j := range jarsIn(c) {
			if isSpringBootJar(j) {
				return j
			}
		}
	}
	return ""
}

// firstBuiltJar 挑一个"可以直接 java -jar 跑"的 jar。
//
// 优先看装配目录（target/dist 这类）：jeecg-boot 的发布结构是 target/dist/<name>/app.jar
// 带着同级的 lib/ 和 resources/，manifest 里的 Class-Path 就是指着它们，这种 jar 用
// java -jar 就能起来。而 target/ 下那个裸 app.jar 的 manifest 也写着相对路径的
// Class-Path，旁边却没有 lib/，java -jar 会直接 ClassNotFoundError——本机 lgsy-app
// 就是这么错出来的，顺带也绕开了 spring-boot:run 在 Windows 上命令行太长（error 206）的坑。
func firstBuiltJar(dir string) string {
	// 装配目录优先级最高：jar 所在目录带着 lib/ 才算"真能跑"。
	for _, assembled := range assemblyJars(dir) {
		if hasLibSibling(assembled) {
			return assembled
		}
	}
	if jars := jarsIn(filepath.Join(dir, "target")); len(jars) > 0 {
		return jars[0]
	}
	if jars := jarsIn(filepath.Join(dir, "build", "libs")); len(jars) > 0 {
		return jars[0]
	}
	return ""
}

// assemblyJars 返回 target/dist 与 build/dist 下的所有 jar（按修改时间倒序）。
func assemblyJars(dir string) []string {
	var out []item
	for _, base := range []string{"target", "build"} {
		dist := filepath.Join(dir, base, "dist")
		entries, err := os.ReadDir(dist)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			out = append(out, collectJars(filepath.Join(dist, e.Name()))...)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mod > out[j].mod })
	res := make([]string, 0, len(out))
	for _, f := range out {
		res = append(res, f.path)
	}
	return res
}

// hasLibSibling 判断 jar 的同级目录里有没有 lib/——有，说明这是装配好的可运行产物。
func hasLibSibling(jar string) bool {
	st, err := os.Stat(filepath.Join(filepath.Dir(jar), "lib"))
	return err == nil && st.IsDir()
}

// collectJars 是 jarsIn 的内核：列出 dir 下可执行 jar 的 item 列表。
func collectJars(dir string) []item {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var found []item
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(n), ".jar") {
			continue
		}
		lower := strings.ToLower(n)
		if strings.HasSuffix(lower, "-sources.jar") || strings.HasSuffix(lower, "-javadoc.jar") ||
			strings.HasSuffix(lower, "-plain.jar") || strings.Contains(lower, ".original") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		found = append(found, item{filepath.Join(dir, n), info.ModTime().UnixNano()})
	}
	return found
}

// jarsIn 返回按修改时间倒序的可执行 jar（排除 sources/javadoc/war 等派生物）。
func jarsIn(dir string) []string {
	found := collectJars(dir)
	sort.Slice(found, func(i, j int) bool { return found[i].mod > found[j].mod })
	out := make([]string, 0, len(found))
	for _, f := range found {
		out = append(out, f.path)
	}
	return out
}

// hasBootSubModule 判断 Gradle 工程里有没有哪个子模块是可启动的 Boot 模块。
// 多模块工程常把 boot 插件只写在可运行的那个子模块上，根 build.gradle 里搜不到。
func hasBootSubModule(modules []string, root string) bool {
	for _, rel := range modules {
		rel = strings.Trim(strings.TrimSpace(filepath.ToSlash(rel)), "/:")
		if rel == "" || rel == "." {
			continue
		}
		if moduleBoot(filepath.Join(root, filepath.FromSlash(rel))) {
			return true
		}
	}
	return false
}

// ---- module-info：判断"打好的 jar 是不是一个 Spring Boot 可执行 jar" ----

// isSpringBootJar 读 jar 里的 META-INF/MANIFEST.MF，看有没有 Spring Boot 的启动类与
// 启动器。Spring Boot 的 repackage 会把 Main-Class 设成 JarLauncher、
// Start-Class 设成用户自己的 @SpringBootApplication 类。
func isSpringBootJar(jarPath string) bool {
	r, err := zip.OpenReader(jarPath)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, f := range r.File {
		if !strings.EqualFold(f.Name, "META-INF/MANIFEST.MF") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return false
		}
		raw, err := io.ReadAll(io.LimitReader(rc, 64<<10))
		rc.Close()
		if err != nil {
			return false
		}
		text := string(raw)
		return strings.Contains(text, "org.springframework.boot.loader") ||
			strings.Contains(text, "Start-Class:") ||
			strings.Contains(text, "Spring-Boot-Version:")
	}
	return false
}

// ---- Spring Profile 提取 ----

var reProfileFile = regexp.MustCompile(`^application-([A-Za-z0-9_-]+)\.(?:ya?ml|properties)$`)

// detectProfiles 扫描 src/main/resources 下所有 application-*.{yaml,yml,properties}，
// 返回可用 profile 列表（dev 排最前，方便选择）。这是 jrunner detectProfiles 的 Go 移植。
func detectProfiles(dir string) []string {
	res := filepath.Join(dir, "src", "main", "resources")
	entries, err := os.ReadDir(res)
	if err != nil {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := reProfileFile.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		profile := m[1]
		if _, ok := seen[profile]; ok {
			continue
		}
		seen[profile] = struct{}{}
		out = append(out, profile)
	}
	// dev 优先，其余按字母序
	sort.Slice(out, func(i, j int) bool {
		if out[i] == "dev" {
			return true
		}
		if out[j] == "dev" {
			return false
		}
		return out[i] < out[j]
	})
	return out
}

// detectDefaultProfile 读 application.yaml 的 spring.profiles.active，
// 处理 ${ENV:default} 语法和注释。是 jrunner detectDefaultProfile 的 Go 移植。
func detectDefaultProfile(dir string) string {
	res := filepath.Join(dir, "src", "main", "resources")
	var raw []byte
	for _, name := range []string{"application.yml", "application.yaml"} {
		if b, err := os.ReadFile(filepath.Join(res, name)); err == nil {
			raw = b
			break
		}
	}
	if raw == nil {
		return ""
	}
	text := strings.ReplaceAll(string(raw), "\r", "")
	// 去掉注释行
	var lines []string
	for _, ln := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue
		}
		lines = append(lines, ln)
	}
	// 找 spring.profiles.active
	inSpring := false
	inProfiles := false
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "spring:") {
			inSpring = true
			inProfiles = false
			continue
		}
		if inSpring {
			indent := len(ln) - len(strings.TrimLeft(ln, " \t"))
			if trimmed != "" && indent == 0 {
				inSpring = false
				continue
			}
			if strings.HasPrefix(trimmed, "profiles:") {
				inProfiles = true
				continue
			}
			if inProfiles {
				if indent == 0 {
					inProfiles = false
					continue
				}
				// 匹配 active: value（支持 ${ENV:default} 语法）
				if !strings.HasPrefix(trimmed, "active:") {
					continue
				}
				val := strings.TrimSpace(strings.TrimPrefix(trimmed, "active:"))
				val = strings.Trim(val, "'\"")
				// 处理 ${ENV:default} 语法：去掉 ${ 和结尾的 }，再取冒号后的默认值
				if strings.HasPrefix(val, "${") {
					val = strings.TrimSuffix(strings.TrimPrefix(val, "${"), "}")
				}
				if idx := strings.Index(val, ":"); idx >= 0 {
					val = val[idx+1:]
				}
				// 处理逗号分隔的多个 profile
				parts := strings.Split(val, ",")
				if len(parts) > 0 {
					return strings.TrimSpace(parts[0])
				}
				return val
			}
		}
	}
	return ""
}

// ---- 端口与名称读取（不引入 YAML 依赖，按行扫描） ----

var rePort = regexp.MustCompile(`(?i)(?:--port|--server\.port|-p)[\s=]+(\d{2,5})`)
var reYamlPort = regexp.MustCompile(`^[ \t]+port:\s*['"]?(\d{2,5})`)
var reYamlServer = regexp.MustCompile(`^\s*server:\s*$`)
var rePropsPort = regexp.MustCompile(`(?m)^\s*server\.port\s*[=:]\s*(\d{1,5})`)

// javaClassName / gradleRootName 都跑在 Detect 的项目遍历里，一次 add 可能触发
// 很多次；把正则提到包级避免每次调用都重编译一次。
var reJavaPackage = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)\s*;`)
var reGradleRoot = regexp.MustCompile(`rootProject\.name\s*=\s*["']([^"']+)["']`)

// mavenServerPort 读取 src/main/resources 下的 application[.yml|yaml|properties]。
// profile 非空时优先读 application-<profile>.*（后者覆盖前者）。
func mavenServerPort(dir, profile string) int {
	res := filepath.Join(dir, "src", "main", "resources")
	names := []string{"application.yml", "application.yaml", "application.properties"}
	if profile == "" {
		// jeecg 这类工程把 server.port 放在 application-dev.yml，基础文件里只有
		// spring.profiles.active。不顺着它读，添加项目时报不出端口，用户只能手工 -port。
		profile = springActiveProfile(filepath.Join(res, "application.yml"))
	}
	if profile != "" {
		names = append([]string{
			"application-" + profile + ".yml",
			"application-" + profile + ".yaml",
			"application-" + profile + ".properties",
		}, names...)
	}
	for _, n := range names {
		if p := portInFile(filepath.Join(res, n)); p > 0 {
			return p
		}
	}
	return 0
}

var reActiveProfile = regexp.MustCompile(`(?m)^[ \t]*active:\s*['"]?([A-Za-z0-9_,\-.]+)`)

// springActiveProfile 取 spring.profiles.active 的第一个 profile 名。
func springActiveProfile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	m := reActiveProfile.FindStringSubmatch(strings.ReplaceAll(string(raw), "\r", ""))
	if m == nil {
		return ""
	}
	return strings.Split(m[1], ",")[0]
}

func jarServerPort(dir string) int { return mavenServerPort(dir, "") }

func portInFile(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return portFromText(string(raw))
}

// portFromText 依次尝试：YAML 的 server: / port: 嵌套 → properties 的 server.port= →
// 命令行里的 --port/-p。顺序不能反：宽松正则会误抓 mail.port、grpc.port 这类同名字段。
func portFromText(s string) int {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	inServer := false
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if inServer {
			indent := len(ln) - len(strings.TrimLeft(ln, " \t"))
			if trimmed != "" && indent == 0 {
				inServer = false
			} else if m := reYamlPort.FindStringSubmatch(ln); m != nil {
				return normalizePort(m[1])
			}
		}
		if reYamlServer.MatchString(ln) {
			inServer = true
		}
	}
	if m := rePropsPort.FindStringSubmatch(s); m != nil {
		return normalizePort(m[1])
	}
	if m := rePort.FindStringSubmatch(s); m != nil {
		return normalizePort(m[1])
	}
	return 0
}

func normalizePort(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n >= 65536 {
		return 0
	}
	return n
}

func gradleRootName(dir string) string {
	for _, n := range []string{"settings.gradle.kts", "settings.gradle"} {
		raw, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		if m := reGradleRoot.FindSubmatch(raw); m != nil {
			return string(m[1])
		}
	}
	return ""
}

// ---- pom.xml ----

type pom struct {
	artifactId string
	packaging  string
	modules    []string
	springBoot bool
}

type xmlNode struct {
	XMLName  xml.Name
	Content  string     `xml:",chardata"`
	Children []*xmlNode `xml:",any"`
}

func parsePom(path string) (*pom, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var root xmlNode
	if err := xml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("pom.xml 解析失败: %w", err)
	}
	out := &pom{}
	if root.XMLName.Local != "project" {
		return nil, fmt.Errorf("%s 根节点不是 <project>", path)
	}
	for _, c := range root.Children {
		if c.XMLName.Local == "artifactId" && out.artifactId == "" {
			out.artifactId = strings.TrimSpace(c.Content)
		}
		if c.XMLName.Local == "packaging" {
			out.packaging = strings.TrimSpace(c.Content)
		}
		if c.XMLName.Local == "modules" {
			for _, m := range c.Children {
				if m.XMLName.Local == "module" {
					if name := strings.TrimSpace(m.Content); name != "" {
						out.modules = append(out.modules, name)
					}
				}
			}
		}
	}
	// spring-boot-starter-parent 或 spring-boot-maven-plugin 任一命中即认为是可运行 Spring Boot 工程
	if strings.Contains(string(raw), "spring-boot-maven-plugin") || strings.Contains(string(raw), "spring-boot-starter-parent") {
		out.springBoot = true
	}
	if out.artifactId == "" {
		out.artifactId = filepath.Base(filepath.Dir(path))
	}
	return out, nil
}
