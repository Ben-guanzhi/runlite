package ide

// 一个够用的 Java 源码扫描器：只关心 IDE 面板要展示的东西——类型、方法、字段、
// 注解及其参数。它不是编译器，也不需要是：注解位置和行号错一行的代价只是跳转
// 差一行，而引入完整 Java 语法树会把零依赖的 CLI 拖进一座山。
//
// 明确不处理（README 的"与 IDEA 的差异"里也写着）：
//   - 跨行注解参数（@RequestMapping(\n value = "/x"\n)）只取首行；
//   - 字符串拼接、常量引用（@GetMapping(PATH_CONST)）无法解析成字面路径；
//   - 泛型方法声明会被当成非方法（head 里带 '<' 直接跳过）。

import (
	"regexp"
	"strings"
)

type javaAnnotation struct {
	Name string
	Args string
	Line int
}

type javaType struct {
	Name        string
	Kind        string
	File        string
	Line        int
	Depth       int
	Package     string
	Annotations []javaAnnotation
}

type javaMethod struct {
	Owner       string
	Name        string
	File        string
	Line        int
	Annotations []javaAnnotation
}

type javaField struct {
	Owner string
	Name  string
	Type  string
	File  string
	Line  int
}

type javaFile struct {
	File    string
	Package string
	Types   []*javaType
	Methods []javaMethod
	Fields  []javaField
	Values  []ConfigKey
}

var (
	reTypeDecl   = regexp.MustCompile(`^(?:(?:public|protected|private|final|abstract|static|sealed|non-sealed|strictfp)\s+)*(class|interface|enum|record)\s+([A-Za-z_$][\w$]*)`)
	reAnnotation = regexp.MustCompile(`^@([A-Za-z_$][\w$.]*)`)
	reIdent      = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
	reValueRef   = regexp.MustCompile(`\$\{([^}:]+)(?::[^}]*)?\}`)
	reReqMethod  = regexp.MustCompile(`RequestMethod\.(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS|TRACE)`)
	rePrefixArg  = regexp.MustCompile(`prefix\s*=\s*"([^"]*)"`)
)

func parseJavaFile(rel, src string) *javaFile {
	f := &javaFile{File: rel}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	depth := 0
	var pending []javaAnnotation
	var stack []*javaType

	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		ln := i + 1
		if strings.HasPrefix(line, "package ") {
			f.Package = strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(line, "package ")), ";")
			continue
		}
		if strings.HasPrefix(line, "@") {
			if a, ok := parseJavaAnnotation(line, ln); ok {
				pending = append(pending, a)
				// @Value 常常挂在字段或方法参数上，没有声明行可挂，直接收集键。
				if a.Name == "Value" {
					for _, mm := range reValueRef.FindAllStringSubmatch(a.Args, -1) {
						if key := strings.TrimSpace(mm[1]); key != "" {
							f.Values = append(f.Values, ConfigKey{Key: key, File: rel, Line: ln, Source: "code"})
						}
					}
				}
			}
			depth += depthDelta(line)
			continue
		}
		if name, kind, ok := typeDecl(line); ok {
			t := &javaType{Name: name, Kind: kind, File: rel, Line: ln, Depth: depth, Annotations: pending, Package: f.Package}
			f.Types = append(f.Types, t)
			stack = append(stack, t)
			pending = nil
			depth += depthDelta(line)
			continue
		}
		if len(stack) > 0 && depth == stack[len(stack)-1].Depth+1 {
			cur := stack[len(stack)-1]
			if name, ok := methodDecl(line); ok {
				f.Methods = append(f.Methods, javaMethod{Owner: cur.Name, Name: name, File: rel, Line: ln, Annotations: pending})
				pending = nil
			} else if name, typ, ok := fieldDecl(line); ok {
				f.Fields = append(f.Fields, javaField{Owner: cur.Name, Name: name, Type: typ, File: rel, Line: ln})
				pending = nil
			}
		}
		depth += depthDelta(line)
		for len(stack) > 0 && depth <= stack[len(stack)-1].Depth {
			stack = stack[:len(stack)-1]
		}
		if strings.HasSuffix(line, ";") {
			pending = nil
		}
	}
	return f
}

func parseJavaAnnotation(line string, ln int) (javaAnnotation, bool) {
	m := reAnnotation.FindStringSubmatch(line)
	if m == nil {
		return javaAnnotation{}, false
	}
	name := m[1]
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	args := ""
	if rest := strings.TrimSpace(line[len(m[0]):]); strings.HasPrefix(rest, "(") {
		if j := strings.LastIndex(rest, ")"); j > 0 {
			args = rest[1:j]
		} else {
			args = rest[1:]
		}
	}
	return javaAnnotation{Name: name, Args: args, Line: ln}, true
}

func typeDecl(line string) (name, kind string, ok bool) {
	m := reTypeDecl.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	return m[2], m[1], true
}

var controlWords = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "catch": true,
	"synchronized": true, "new": true, "return": true, "try": true, "do": true,
	"else": true, "assert": true, "throw": true,
}

func methodDecl(line string) (string, bool) {
	if strings.HasPrefix(line, "return ") || strings.HasPrefix(line, "new ") || strings.HasPrefix(line, "throw ") {
		return "", false
	}
	i := strings.Index(line, "(")
	if i < 0 {
		return "", false
	}
	head := strings.TrimSpace(line[:i])
	if head == "" || strings.Contains(head, "=") {
		return "", false
	}
	// 泛型返回类型（List<String>）里的 '<' 不该把方法判死：取最后一个 '>' 之后的部分。
	if j := strings.LastIndex(head, ">"); j >= 0 {
		head = strings.TrimSpace(head[j+1:])
	}
	ids := reIdent.FindAllString(head, -1)
	if len(ids) == 0 {
		return "", false
	}
	name := ids[len(ids)-1]
	if controlWords[name] {
		return "", false
	}
	return name, true
}

var fieldModifiers = map[string]bool{
	"public": true, "private": true, "protected": true, "static": true,
	"final": true, "transient": true, "volatile": true,
}

func fieldDecl(line string) (name, typ string, ok bool) {
	if !strings.HasSuffix(line, ";") || strings.Contains(line, "(") {
		return "", "", false
	}
	body := strings.TrimSuffix(strings.TrimSpace(line), ";")
	if i := strings.Index(body, "="); i >= 0 {
		body = strings.TrimSpace(body[:i])
	}
	ids := reIdent.FindAllString(body, -1)
	if len(ids) < 2 {
		return "", "", false
	}
	name = ids[len(ids)-1]
	for _, id := range ids[:len(ids)-1] {
		if !fieldModifiers[id] {
			typ = id
			break
		}
	}
	if typ == "" {
		return "", "", false
	}
	return name, typ, true
}

// depthDelta 数一行里的花括号净增量，跳过字符串、字符字面量与 // 注释。
func depthDelta(line string) int {
	d := 0
	inStr, inChar, esc := false, false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inStr {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if inChar {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '\'' {
				inChar = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '/':
			if i+1 < len(line) && line[i+1] == '/' {
				return d
			}
		case '{':
			d++
		case '}':
			d--
		}
	}
	return d
}

// mappingAnnotation 把一个映射注解翻译成 HTTP 方法与路径。RequestMapping 没有
// method 参数时返回 ANY。
func mappingAnnotation(a javaAnnotation) (method, path string, ok bool) {
	switch a.Name {
	case "GetMapping":
		method = "GET"
	case "PostMapping":
		method = "POST"
	case "PutMapping":
		method = "PUT"
	case "DeleteMapping":
		method = "DELETE"
	case "PatchMapping":
		method = "PATCH"
	case "RequestMapping":
		if m := reReqMethod.FindStringSubmatch(a.Args); m != nil {
			method = strings.ToUpper(m[1])
		}
	default:
		return "", "", false
	}
	return method, firstQuoted(a.Args), true
}

func firstQuoted(s string) string {
	start := strings.Index(s, `"`)
	if start < 0 {
		return ""
	}
	rest := s[start+1:]
	if end := strings.Index(rest, `"`); end >= 0 {
		return rest[:end]
	}
	return ""
}

func configPrefix(annos []javaAnnotation) (string, bool) {
	for _, a := range annos {
		if a.Name != "ConfigurationProperties" {
			continue
		}
		if m := rePrefixArg.FindStringSubmatch(a.Args); m != nil {
			return m[1], true
		}
		if p := firstQuoted(a.Args); p != "" {
			return p, true
		}
		return "", true
	}
	return "", false
}

var beanKinds = map[string]bool{
	"Component": true, "Service": true, "Repository": true, "Controller": true,
	"RestController": true, "Configuration": true, "SpringBootApplication": true,
}

func beanKind(annos []javaAnnotation) (string, bool) {
	for _, a := range annos {
		if beanKinds[a.Name] {
			if a.Name == "SpringBootApplication" {
				return "Configuration", true
			}
			return a.Name, true
		}
	}
	return "", false
}

func hasAnno(annos []javaAnnotation, name string) bool {
	for _, a := range annos {
		if a.Name == name {
			return true
		}
	}
	return false
}

func hasAnyAnno(annos []javaAnnotation, names ...string) bool {
	for _, a := range annos {
		for _, n := range names {
			if a.Name == n {
				return true
			}
		}
	}
	return false
}

func annoNames(annos []javaAnnotation) []string {
	if len(annos) == 0 {
		return nil
	}
	out := make([]string, 0, len(annos))
	for _, a := range annos {
		out = append(out, a.Name)
	}
	return out
}
