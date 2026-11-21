package ide

// 仓库扫描：收集 Spring Boot 相关文件、解析 application 配置、从 pom/gradle 取
// starter 依赖，最后拼出 Model。只看 src/main/java 与 application*，不读 target/
// build/node_modules——IDE 面板要的是源码事实，不是构建产物。

import (
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var skipDirs = map[string]bool{
	".git": true, ".idea": true, ".gradle": true, ".mvn": true, "target": true,
	"build": true, "out": true, "bin": true, "dist": true, "node_modules": true,
	".runlite": true,
}

const maxScanFiles = 20000

func collectFiles(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != dir && (skipDirs[name] || (strings.HasPrefix(name, ".") && name != ".")) {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if wantFile(rel) {
			out = append(out, rel)
			if len(out) >= maxScanFiles {
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func wantFile(rel string) bool {
	base := path.Base(rel)
	ext := strings.ToLower(path.Ext(base))
	switch {
	case ext == ".java":
		return strings.Contains(rel, "src/main/java/")
	case ext == ".yml" || ext == ".yaml" || ext == ".properties":
		return strings.HasPrefix(base, "application")
	case base == "pom.xml" || base == "build.gradle" || base == "build.gradle.kts":
		return true
	}
	return false
}

func signature(dir string, files []string) string {
	h := fnv.New64a()
	for _, rel := range files {
		st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		fmt.Fprintf(h, "%s|%d|%d\n", rel, st.Size(), st.ModTime().UnixNano())
	}
	return strconv.FormatUint(h.Sum64(), 16)
}

func readText(full string, limit int64) string {
	st, err := os.Stat(full)
	if err != nil || st.IsDir() || st.Size() > limit {
		return ""
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return ""
	}
	return string(raw)
}

// Build 从已经收集好的文件清单构造 Model。
func Build(dir string, files []string) *Model {
	m := &Model{Dir: filepath.ToSlash(dir), Files: len(files)}
	deps := map[string]bool{}
	var javaFiles []*javaFile

	for _, rel := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		base := path.Base(rel)
		switch {
		case strings.HasSuffix(rel, ".java"):
			if f := parseJavaFile(rel, readText(full, 2<<20)); f != nil && len(f.Types) > 0 {
				javaFiles = append(javaFiles, f)
			}
		case strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml") || strings.HasSuffix(rel, ".properties"):
			m.ConfigKeys = append(m.ConfigKeys, parseConfigFile(rel, readText(full, 1<<20))...)
		case base == "pom.xml" || base == "build.gradle" || base == "build.gradle.kts":
			for _, d := range parseDependencies(readText(full, 1<<20)) {
				deps[d] = true
			}
		}
	}

	for _, f := range javaFiles {
		for _, t := range f.Types {
			m.Types = append(m.Types, Type{
				Name: t.Name, Kind: t.Kind, Package: t.Package, File: t.File, Line: t.Line,
				Annotations: annoNames(t.Annotations),
			})
			if hasAnno(t.Annotations, "SpringBootApplication") && m.MainClass == "" {
				m.MainClass = joinClass(t.Package, t.Name)
				m.Package = t.Package
			}
			if kind, ok := beanKind(t.Annotations); ok {
				m.Beans = append(m.Beans, Bean{Name: decap(t.Name), Kind: kind, File: t.File, Line: t.Line})
			}
			if prefix, ok := configPrefix(t.Annotations); ok {
				cp := ConfigProp{Class: t.Name, Prefix: prefix, File: t.File, Line: t.Line}
				for _, fld := range f.Fields {
					if fld.Owner != t.Name || fld.Name == "" {
						continue
					}
					key := strings.TrimSuffix(prefix, ".") + "." + kebab(fld.Name)
					cp.Keys = append(cp.Keys, key)
					m.ConfigKeys = append(m.ConfigKeys, ConfigKey{Key: key, File: fld.File, Line: fld.Line, Source: "configprop"})
				}
				m.ConfigProps = append(m.ConfigProps, cp)
			}
		}
		for _, mt := range f.Methods {
			if hasAnno(mt.Annotations, "Bean") {
				m.Beans = append(m.Beans, Bean{Name: decap(mt.Name), Kind: "Bean", File: mt.File, Line: mt.Line})
			}
		}
		m.ConfigKeys = append(m.ConfigKeys, f.Values...)
	}

	// 端点要类级 @RequestMapping 的前缀，所以按文件建一次类型索引。
	for _, f := range javaFiles {
		byName := map[string]*javaType{}
		for _, t := range f.Types {
			byName[t.Name] = t
		}
		for _, mt := range f.Methods {
			method, sub, mapped := "", "", false
			for _, a := range mt.Annotations {
				if mm, pp, ok := mappingAnnotation(a); ok {
					method, sub, mapped = mm, pp, true
					break
				}
			}
			if !mapped {
				continue
			}
			prefix, controller := "", false
			if t := byName[mt.Owner]; t != nil {
				controller = hasAnyAnno(t.Annotations, "Controller", "RestController")
				for _, a := range t.Annotations {
					if a.Name == "RequestMapping" {
						_, prefix, _ = mappingAnnotation(a)
						break
					}
				}
			}
			if method == "" {
				method = "ANY"
			}
			handler := mt.Name
			if mt.Owner != "" {
				handler = mt.Owner + "." + mt.Name
			}
			m.Endpoints = append(m.Endpoints, Endpoint{
				Method: method, Path: joinPath(prefix, sub), Handler: handler,
				Class: mt.Owner, File: mt.File, Line: mt.Line, Controller: controller,
			})
		}
	}

	for d := range deps {
		m.Dependencies = append(m.Dependencies, d)
	}

	m.ConfigKeys = dedupeKeys(m.ConfigKeys)
	sort.SliceStable(m.Types, func(i, j int) bool {
		if m.Types[i].Name != m.Types[j].Name {
			return m.Types[i].Name < m.Types[j].Name
		}
		return m.Types[i].File < m.Types[j].File
	})
	sort.SliceStable(m.Beans, func(i, j int) bool {
		if m.Beans[i].Name != m.Beans[j].Name {
			return m.Beans[i].Name < m.Beans[j].Name
		}
		return m.Beans[i].Line < m.Beans[j].Line
	})
	sort.SliceStable(m.Endpoints, func(i, j int) bool {
		if m.Endpoints[i].Path != m.Endpoints[j].Path {
			return m.Endpoints[i].Path < m.Endpoints[j].Path
		}
		if m.Endpoints[i].Method != m.Endpoints[j].Method {
			return m.Endpoints[i].Method < m.Endpoints[j].Method
		}
		return m.Endpoints[i].Line < m.Endpoints[j].Line
	})
	sort.SliceStable(m.ConfigProps, func(i, j int) bool { return m.ConfigProps[i].Prefix < m.ConfigProps[j].Prefix })
	sort.SliceStable(m.ConfigKeys, func(i, j int) bool {
		if m.ConfigKeys[i].Key != m.ConfigKeys[j].Key {
			return m.ConfigKeys[i].Key < m.ConfigKeys[j].Key
		}
		if m.ConfigKeys[i].File != m.ConfigKeys[j].File {
			return m.ConfigKeys[i].File < m.ConfigKeys[j].File
		}
		return m.ConfigKeys[i].Line < m.ConfigKeys[j].Line
	})
	sort.Strings(m.Dependencies)
	return m
}

func dedupeKeys(in []ConfigKey) []ConfigKey {
	seen := map[string]bool{}
	out := in[:0]
	for _, k := range in {
		sig := k.Source + "|" + k.Key + "|" + k.File + "|" + strconv.Itoa(k.Line)
		if seen[sig] {
			continue
		}
		seen[sig] = true
		out = append(out, k)
	}
	return out
}

func joinClass(pkg, name string) string {
	if pkg == "" {
		return name
	}
	return pkg + "." + name
}

func decap(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if len(r) > 1 && r[1] >= 'A' && r[1] <= 'Z' {
		return strings.ToLower(string(r[:2])) + string(r[2:])
	}
	return strings.ToLower(string(r[0])) + string(r[1:])
}

// kebab 做 Spring 的 relaxed binding：maxPoolSize -> max-pool-size。
func kebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func joinPath(prefix, sub string) string {
	if prefix == "" && sub == "" {
		return "/"
	}
	if prefix != "" && !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	if sub != "" && !strings.HasPrefix(sub, "/") {
		sub = "/" + sub
	}
	joined := strings.TrimSuffix(prefix, "/") + sub
	joined = strings.ReplaceAll(joined, "//", "/")
	if joined == "" {
		return "/"
	}
	return joined
}

func parseConfigFile(rel, src string) []ConfigKey {
	if strings.HasSuffix(strings.ToLower(rel), ".properties") {
		return parseProperties(rel, src)
	}
	return parseYAML(rel, src)
}

type ymlFrame struct {
	indent int
	key    string
}

func parseYAML(rel, src string) []ConfigKey {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var out []ConfigKey
	var stack []ymlFrame
	for i, raw := range lines {
		line := stripYAMLComment(raw)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if trimmed == "---" {
			stack = stack[:0]
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		colon := strings.Index(trimmed, ":")
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		if key == "" || strings.ContainsAny(key, " ") {
			continue
		}
		key = unquoteScalar(key)
		val := strings.TrimSpace(trimmed[colon+1:])
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		parts := make([]string, 0, len(stack)+1)
		for _, fr := range stack {
			parts = append(parts, fr.key)
		}
		parts = append(parts, key)
		out = append(out, ConfigKey{Key: strings.Join(parts, "."), Value: unquoteScalar(val), File: rel, Line: i + 1, Source: "config"})
		if val == "" || strings.HasPrefix(val, "|") || strings.HasPrefix(val, ">") {
			stack = append(stack, ymlFrame{indent: indent, key: key})
		}
	}
	return out
}

func stripYAMLComment(line string) string {
	inStr, inSingle := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '"' && !inSingle:
			inStr = !inStr
		case c == '\'' && !inStr:
			inSingle = !inSingle
		case c == '#' && !inStr && !inSingle:
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

func unquoteScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func parseProperties(rel, src string) []ConfigKey {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var out []ConfigKey
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		sep := strings.IndexAny(line, "=:")
		if sep <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:sep])
		if key == "" {
			continue
		}
		out = append(out, ConfigKey{Key: key, Value: strings.TrimSpace(line[sep+1:]), File: rel, Line: i + 1, Source: "config"})
	}
	return out
}

var reStarter = regexp.MustCompile(`spring-boot-starter(-[a-z0-9-]+)?`)

func parseDependencies(src string) []string {
	if src == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range reStarter.FindAllString(src, -1) {
		if m == "spring-boot-starter-parent" { // 父 POM 不是依赖
			continue
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}
