package ide

// 静态补全：没有语言服务器，补的是 Spring Boot 专有的东西——注解、工程里的类型、
// application 配置键、pom 里的 starter。上下文只按"光标所在行 + 当前文件类型"判断，
// 结果是否可信由 Kind/Detail 说明，客户端不该把它当成类型检查。

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

type CompletionRequest struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"` // 编辑器里的未保存内容；空则读磁盘
	Line    int    `json:"line"`              // 1-based
	Column  int    `json:"column"`            // 0-based，按 rune 计
}

type CompletionItem struct {
	Label  string `json:"label"`
	Insert string `json:"insert,omitempty"`
	Detail string `json:"detail,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

// Complete 是 Engine 的入口：必要时读文件、取 Model，再把请求交给纯函数。
func (e *Engine) Complete(dir string, req CompletionRequest) ([]CompletionItem, error) {
	rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(req.Path)), "/")
	if rel == "" {
		return nil, fmt.Errorf("缺少文件路径")
	}
	if req.Content == "" {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if !inside(dir, full) {
			return nil, fmt.Errorf("路径 %q 不在工程内", req.Path)
		}
		req.Content = readText(full, 2<<20)
		if req.Content == "" {
			return nil, fmt.Errorf("读不到 %s（或文件过大）", rel)
		}
	}
	m, err := e.Model(dir)
	if err != nil {
		return nil, err
	}
	req.Path = rel
	return m.Complete(req), nil
}

func inside(dir, full string) bool {
	rel, err := filepath.Rel(dir, full)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Complete 按文件类型分派。返回的 Insert 是"替换光标前那个词"要用的文本：
// 配置键只给最后一段（父路径已经在行里），Java 只给标识符本身（'@' 不动）。
func (m *Model) Complete(req CompletionRequest) []CompletionItem {
	lines := strings.Split(strings.ReplaceAll(req.Content, "\r\n", "\n"), "\n")
	idx := req.Line - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(lines) {
		idx = len(lines) - 1
	}
	line := []rune(lines[idx])
	col := req.Column
	if col < 0 {
		col = 0
	}
	if col > len(line) {
		col = len(line)
	}
	before := string(line[:col])

	switch strings.ToLower(filepath.Ext(req.Path)) {
	case ".java":
		return m.completeJava(before)
	case ".yml", ".yaml", ".properties":
		return m.completeConfig(before, strings.HasSuffix(strings.ToLower(req.Path), ".properties"))
	case ".xml":
		return completePom(before)
	}
	return nil
}

func (m *Model) completeJava(before string) []CompletionItem {
	trimmed := strings.TrimSpace(before)
	if strings.HasPrefix(trimmed, "@") {
		if strings.ContainsAny(trimmed, "(\"") {
			return nil // 已经在注解参数里，静态补全不猜
		}
		prefix := strings.ToLower(strings.TrimPrefix(trimmed, "@"))
		var out []CompletionItem
		for _, a := range annotationCatalog {
			if !strings.HasPrefix(strings.ToLower(a.Name), prefix) {
				continue
			}
			out = append(out, CompletionItem{Label: a.Name, Insert: a.Name, Detail: a.Desc, Kind: "annotation"})
		}
		return capItems(out, 40)
	}
	word := trailingIdent(before)
	if len(word) < 2 {
		return nil
	}
	lower := strings.ToLower(word)
	seen := map[string]bool{}
	var out []CompletionItem
	for _, t := range m.Types {
		if seen[t.Name] || !strings.HasPrefix(strings.ToLower(t.Name), lower) {
			continue
		}
		seen[t.Name] = true
		kind := "type"
		if hasString(t.Annotations, "RestController") || hasString(t.Annotations, "Controller") {
			kind = "controller"
		} else if hasString(t.Annotations, "SpringBootApplication") {
			kind = "application"
		}
		out = append(out, CompletionItem{Label: t.Name, Insert: t.Name, Detail: t.File + ":" + itoa(t.Line), Kind: kind})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return capItems(out, 40)
}

func (m *Model) completeConfig(before string, isProps bool) []CompletionItem {
	trimmed := strings.TrimSpace(before)
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
		return nil
	}
	sep := strings.Index(trimmed, ":")
	if isProps {
		if i := strings.Index(trimmed, "="); i >= 0 && (sep < 0 || i < sep) {
			sep = i
		}
	}
	if sep >= 0 {
		return nil // 值上下文：静态补全不猜
	}
	word := strings.TrimSpace(trimmed)
	word = strings.TrimLeft(word, "- ")
	leafPrefix := word
	if i := strings.LastIndex(word, "."); i >= 0 {
		leafPrefix = word[i+1:]
	}
	parent := strings.TrimSuffix(word, leafPrefix)

	type cand struct{ key, desc string }
	var cands []cand
	seen := map[string]bool{}
	add := func(k, desc string) {
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		cands = append(cands, cand{k, desc})
	}
	for _, b := range builtinKeys {
		add(b.Key, b.Desc)
	}
	for _, ck := range m.ConfigKeys {
		add(ck.Key, "项目配置 · "+ck.File)
	}

	labels := map[string]bool{}
	var out []CompletionItem
	for _, c := range cands {
		if !strings.HasPrefix(c.key, parent) {
			continue
		}
		rest := strings.TrimPrefix(c.key, parent)
		if rest == "" || !strings.HasPrefix(strings.ToLower(rest), strings.ToLower(leafPrefix)) {
			continue
		}
		label := rest
		if i := strings.Index(label, "."); i > 0 {
			label = label[:i]
		}
		if labels[label] {
			continue
		}
		labels[label] = true
		out = append(out, CompletionItem{Label: label, Insert: label, Detail: c.key + " — " + c.desc, Kind: "config"})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Detail < out[j].Detail })
	return capItems(out, 40)
}

func completePom(before string) []CompletionItem {
	trimmed := strings.TrimSpace(before)
	if !strings.Contains(trimmed, "artifactId") && !strings.Contains(trimmed, "groupId") {
		return nil
	}
	word := trailingIdent(trimmed)
	lower := strings.ToLower(word)
	var out []CompletionItem
	for _, a := range starterArtifacts {
		if !strings.HasPrefix(strings.ToLower(a), lower) {
			continue
		}
		out = append(out, CompletionItem{Label: a, Insert: a, Detail: "Spring Boot starter", Kind: "dependency"})
	}
	return out
}

func trailingIdent(s string) string {
	isWord := func(r rune) bool {
		return r == '_' || r == '$' || r == '-' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
	}
	runes := []rune(s)
	i := len(runes)
	for i > 0 && isWord(runes[i-1]) {
		i--
	}
	return string(runes[i:])
}

func capItems(in []CompletionItem, n int) []CompletionItem {
	if len(in) > n {
		return in[:n]
	}
	return in
}

func hasString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

type keyDoc struct{ Key, Desc string }

// builtinKeys 是 Spring Boot 最常改的配置键，按官方 common-application-properties
// 挑的。没有引入完整 metadata（那要读 jar），够补全即可。
var builtinKeys = []keyDoc{
	{"server.port", "HTTP 端口（0 = 随机）"},
	{"server.servlet.context-path", "应用上下文路径"},
	{"server.error.include-message", "错误响应是否包含 message"},
	{"server.shutdown", "graceful / immediate"},
	{"server.compression.enabled", "开启响应压缩"},
	{"spring.application.name", "应用名（注册中心 / 日志 / 指标）"},
	{"spring.profiles.active", "激活的 profile，逗号分隔"},
	{"spring.profiles.include", "额外包含的 profile"},
	{"spring.main.banner-mode", "off / console / log"},
	{"spring.threads.virtual.enabled", "使用虚拟线程（Boot 3.2+）"},
	{"spring.datasource.url", "JDBC URL"},
	{"spring.datasource.username", "数据库用户名"},
	{"spring.datasource.password", "数据库密码"},
	{"spring.datasource.driver-class-name", "JDBC 驱动类"},
	{"spring.datasource.hikari.maximum-pool-size", "Hikari 最大连接数"},
	{"spring.jpa.hibernate.ddl-auto", "none / validate / update / create-drop"},
	{"spring.jpa.show-sql", "打印 SQL"},
	{"spring.jpa.open-in-view", "是否开启 OSIV"},
	{"spring.mvc.static-path-pattern", "静态资源路径模式"},
	{"spring.mvc.problemdetails.enabled", "启用 RFC 7807 错误体"},
	{"spring.jackson.time-zone", "Jackson 时区"},
	{"spring.jackson.date-format", "Jackson 日期格式"},
	{"spring.servlet.multipart.max-file-size", "单文件上传上限"},
	{"spring.servlet.multipart.max-request-size", "单次请求上传上限"},
	{"spring.security.user.name", "默认用户名"},
	{"spring.security.user.password", "默认密码"},
	{"spring.cache.type", "缓存实现（caffeine / redis / simple）"},
	{"spring.redis.host", "Redis 主机"},
	{"spring.redis.port", "Redis 端口"},
	{"spring.kafka.bootstrap-servers", "Kafka broker 列表"},
	{"spring.rabbitmq.host", "RabbitMQ 主机"},
	{"spring.mail.host", "SMTP 主机"},
	{"management.endpoints.web.exposure.include", "暴露的 actuator 端点"},
	{"management.server.port", "actuator 独立端口"},
	{"management.endpoint.health.show-details", "健康检查细节"},
	{"logging.level.root", "根日志级别"},
	{"logging.level.org.springframework.web", "Spring MVC 日志级别"},
	{"logging.pattern.console", "控制台日志格式"},
	{"logging.file.name", "日志文件路径"},
}

type annoDoc struct{ Name, Desc string }

var annotationCatalog = []annoDoc{
	{"SpringBootApplication", "启动类：配置 + 自动配置 + 组件扫描"},
	{"RestController", "REST 控制器（@Controller + @ResponseBody）"},
	{"Controller", "MVC 控制器"},
	{"RequestMapping", "类级或方法级路径映射"},
	{"GetMapping", "GET 映射"},
	{"PostMapping", "POST 映射"},
	{"PutMapping", "PUT 映射"},
	{"DeleteMapping", "DELETE 映射"},
	{"PatchMapping", "PATCH 映射"},
	{"PathVariable", "从路径模板取参数"},
	{"RequestParam", "从查询串取参数"},
	{"RequestBody", "请求体反序列化"},
	{"RequestHeader", "请求头参数"},
	{"ResponseStatus", "指定响应状态码"},
	{"ResponseBody", "方法返回值直接写响应体"},
	{"Service", "业务层组件"},
	{"Repository", "数据访问组件"},
	{"Component", "通用组件"},
	{"Configuration", "配置类"},
	{"Bean", "配置类里的 Bean 工厂方法"},
	{"Autowired", "按类型注入"},
	{"Qualifier", "按名字限定注入"},
	{"Value", "注入配置值，支持 ${key:default}"},
	{"ConfigurationProperties", "把前缀下的配置绑定到类字段"},
	{"EnableConfigurationProperties", "启用配置属性类"},
	{"ConditionalOnProperty", "按配置条件装配"},
	{"ConditionalOnMissingBean", "缺 Bean 时装配"},
	{"Transactional", "声明式事务"},
	{"Async", "异步执行"},
	{"Scheduled", "定时任务"},
	{"EventListener", "事件监听"},
	{"ExceptionHandler", "控制器异常处理"},
	{"ControllerAdvice", "全局控制器增强"},
	{"CrossOrigin", "跨域配置"},
	{"Valid", "触发 Bean Validation"},
	{"Validated", "类级校验"},
	{"Entity", "JPA 实体"},
	{"Table", "JPA 表映射"},
	{"Id", "JPA 主键"},
	{"GeneratedValue", "JPA 主键生成策略"},
	{"Column", "JPA 列映射"},
	{"ManyToOne", "JPA 多对一"},
	{"OneToMany", "JPA 一对多"},
	{"Query", "Spring Data 查询"},
	{"SpringBootTest", "集成测试上下文"},
	{"WebMvcTest", "只装配 MVC 层的切片测试"},
	{"DataJpaTest", "只装配 JPA 层的切片测试"},
	{"MockBean", "替换容器里的 Bean"},
	{"TestConfiguration", "测试专用配置"},
}

var starterArtifacts = []string{
	"spring-boot-starter-web",
	"spring-boot-starter-webflux",
	"spring-boot-starter-data-jpa",
	"spring-boot-starter-data-redis",
	"spring-boot-starter-data-mongodb",
	"spring-boot-starter-security",
	"spring-boot-starter-oauth2-resource-server",
	"spring-boot-starter-validation",
	"spring-boot-starter-actuator",
	"spring-boot-starter-test",
	"spring-boot-starter-thymeleaf",
	"spring-boot-starter-cache",
	"spring-boot-starter-mail",
	"spring-boot-starter-batch",
	"spring-boot-starter-quartz",
	"spring-boot-starter-amqp",
	"spring-boot-starter-kafka",
	"spring-boot-starter-activemq",
	"spring-boot-starter-websocket",
	"spring-boot-starter-graphql",
}
