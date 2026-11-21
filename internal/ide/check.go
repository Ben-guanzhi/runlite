package ide

// 静态诊断：只报"Spring 启动或请求时一定会炸"的结构问题，以及配置里明显对不上
// 的占位符。宁可漏报也不误报——IDE 面板上一条假警告会让整块面板失去信任。

import (
	"sort"
	"strings"
)

type Check struct {
	Severity string `json:"severity"` // error / warning / info
	Code     string `json:"code"`
	Message  string `json:"message"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
}

func (m *Model) Checks() []Check {
	// 空切片而不是 nil：HTTP 上 "checks": [] 比 null 好判断，客户端不用区分两种空。
	out := make([]Check, 0, 4)

	if m.MainClass == "" {
		out = append(out, Check{Severity: "error", Code: "no-main",
			Message: "没有找到 @SpringBootApplication 启动类：工程无法启动"})
	}

	seen := map[string]Endpoint{}
	for _, ep := range m.Endpoints {
		if ep.Path == "" {
			continue
		}
		key := ep.Method + " " + ep.Path
		if prev, ok := seen[key]; ok {
			out = append(out, Check{Severity: "error", Code: "duplicate-endpoint",
				Message: "映射重复：" + ep.Method + " " + ep.Path + " 已由 " + prev.Handler + " 占用",
				File:    ep.File, Line: ep.Line})
			continue
		}
		seen[key] = ep
		if !ep.Controller {
			out = append(out, Check{Severity: "warning", Code: "mapping-without-controller",
				Message: "映射方法所在类没有 @Controller/@RestController：" + ep.Handler,
				File:    ep.File, Line: ep.Line})
		}
	}

	known := map[string]bool{}
	for _, k := range m.ConfigKeys {
		known[k.Key] = true
	}
	for _, k := range m.ConfigKeys {
		for _, ref := range placeholders(k.Value) {
			if known[ref] || strings.ToUpper(ref) == ref || strings.HasPrefix(ref, "env.") {
				continue
			}
			out = append(out, Check{Severity: "warning", Code: "unresolved-placeholder",
				Message: "占位符 ${" + ref + "} 没有在 application 配置里找到（可能来自环境变量或外部配置）",
				File:    k.File, Line: k.Line})
		}
	}

	for _, cp := range m.ConfigProps {
		if cp.Prefix == "" {
			out = append(out, Check{Severity: "warning", Code: "configprops-no-prefix",
				Message: "@ConfigurationProperties 没有 prefix：" + cp.Class,
				File:    cp.File, Line: cp.Line})
		}
	}

	rank := func(s string) int {
		switch s {
		case "error":
			return 0
		case "warning":
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank(out[i].Severity) != rank(out[j].Severity) {
			return rank(out[i].Severity) < rank(out[j].Severity)
		}
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out
}

// Engine.Check 供门面使用。
func (e *Engine) Check(dir string) ([]Check, error) {
	m, err := e.Model(dir)
	if err != nil {
		return nil, err
	}
	return m.Checks(), nil
}

func placeholders(v string) []string {
	var out []string
	for _, mm := range reValueRef.FindAllStringSubmatch(v, -1) {
		key := strings.TrimSpace(mm[1])
		if key != "" {
			out = append(out, key)
		}
	}
	return out
}
