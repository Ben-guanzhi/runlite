// Package ide 是 runlite 的 IDE 核心：Spring Boot 工程的语义快照、补全、诊断与
// 变更列表（changelist）。
//
// 分层意图（见 ARCHITECTURE.md）：
//
//	客户端（GUI / CLI / MCP / TUI）
//	        │  HTTP（daemon 是唯一事实源）
//	internal/service        门面：解析项目、缓存失效
//	        │
//	internal/ide            应用层：Model / Complete / Checks / Changelist
//	        │  只读源码，不启动进程
//	internal/detect · internal/proc · internal/git · internal/effects
//	        基础设施适配器
//
// 这一层刻意不引入 LSP：它做的是"Spring Boot 专有的静态模型"——端点、Bean、
// 配置键、诊断。需要完整 Java 语义（跳转/重构/类型检查）时，这里是接 jdtls 的
// 落点，而不是把语言服务塞进 GUI。
package ide

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Type 是源码里的一个类型声明。
type Type struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"` // class/interface/enum/record
	Package     string   `json:"package,omitempty"`
	File        string   `json:"file"`
	Line        int      `json:"line"`
	Annotations []string `json:"annotations,omitempty"`
}

// Endpoint 是一条 Spring MVC 映射。Path 是类级 @RequestMapping 与方法级注解拼接
// 之后的结果；Method 为 ANY 表示没有限定 HTTP 方法。
type Endpoint struct {
	Method     string `json:"method"`
	Path       string `json:"path"`
	Handler    string `json:"handler"`
	Class      string `json:"class,omitempty"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Controller bool   `json:"controller"`
}

// Bean 是 @Component 家族或 @Bean 方法。
type Bean struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	File string `json:"file"`
	Line int    `json:"line"`
}

// ConfigProp 是 @ConfigurationProperties 类及其绑定键。
type ConfigProp struct {
	Class  string   `json:"class"`
	Prefix string   `json:"prefix"`
	File   string   `json:"file"`
	Line   int      `json:"line"`
	Keys   []string `json:"keys,omitempty"`
}

// ConfigKey 是一条配置键：来自 application*.yml|properties（Source=config）、
// @ConfigurationProperties 字段（configprop）或 @Value("${...}")（code）。
type ConfigKey struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Source string `json:"source"`
}

// Model 是一个 Spring Boot 工程的静态快照。它不缓存文件内容，只缓存解析结果，
// 由 Engine 按文件签名决定何时重建。
type Model struct {
	Dir          string       `json:"dir"`
	MainClass    string       `json:"mainClass,omitempty"`
	Package      string       `json:"package,omitempty"`
	Types        []Type       `json:"types,omitempty"`
	Endpoints    []Endpoint   `json:"endpoints,omitempty"`
	Beans        []Bean       `json:"beans,omitempty"`
	ConfigProps  []ConfigProp `json:"configProps,omitempty"`
	ConfigKeys   []ConfigKey  `json:"configKeys,omitempty"`
	Dependencies []string     `json:"dependencies,omitempty"`
	Files        int          `json:"files"`
}

// Location 是一个可跳转的位置（IDEA 的 Go to Declaration）。
type Location struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Kind   string `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

// Engine 持有按目录缓存的 Model。签名覆盖 java/yml/properties/pom/gradle 的
// 路径、大小与 mtime，所以一次保存后下一次请求就会重建，不需要客户端通知。
type Engine struct {
	mu    sync.Mutex
	cache map[string]*cacheEntry
}

type cacheEntry struct {
	sig   string
	model *Model
}

func NewEngine() *Engine { return &Engine{cache: map[string]*cacheEntry{}} }

// Model 返回目录的语义快照，命中缓存时不重新解析。
func (e *Engine) Model(dir string) (*Model, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	abs = filepath.Clean(abs)
	if st, err := os.Stat(abs); err != nil {
		return nil, err
	} else if !st.IsDir() {
		return nil, os.ErrInvalid
	}
	files, err := collectFiles(abs)
	if err != nil {
		return nil, err
	}
	sig := signature(abs, files)

	e.mu.Lock()
	hit := e.cache[abs]
	e.mu.Unlock()
	if hit != nil && hit.sig == sig {
		return hit.model, nil
	}

	m := Build(abs, files)
	e.mu.Lock()
	if len(e.cache) >= 8 {
		e.cache = map[string]*cacheEntry{}
	}
	e.cache[abs] = &cacheEntry{sig: sig, model: m}
	e.mu.Unlock()
	return m, nil
}

// Invalidate 丢掉一个目录的快照（项目被移除或切换分支后由门面调用）。
func (e *Engine) Invalidate(dir string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return
	}
	e.mu.Lock()
	delete(e.cache, filepath.Clean(abs))
	e.mu.Unlock()
}

// Symbols 按名字模糊查找类型、Bean、端点与配置前缀。
func (m *Model) Symbols(q string) []Location {
	q = strings.ToLower(strings.TrimSpace(q))
	match := func(s string) bool { return q == "" || strings.Contains(strings.ToLower(s), q) }

	var out []Location
	for _, t := range m.Types {
		if match(t.Name) {
			out = append(out, Location{File: t.File, Line: t.Line, Kind: "type", Detail: t.Name})
		}
	}
	for _, b := range m.Beans {
		if match(b.Name) {
			out = append(out, Location{File: b.File, Line: b.Line, Kind: "bean", Detail: b.Name + " (" + b.Kind + ")"})
		}
	}
	for _, ep := range m.Endpoints {
		if match(ep.Path) || match(ep.Handler) {
			out = append(out, Location{File: ep.File, Line: ep.Line, Kind: "endpoint", Detail: ep.Method + " " + ep.Path})
		}
	}
	for _, cp := range m.ConfigProps {
		if match(cp.Prefix) {
			out = append(out, Location{File: cp.File, Line: cp.Line, Kind: "config", Detail: cp.Prefix})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Kind < out[j].Kind
	})
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}
