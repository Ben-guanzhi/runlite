package service

// Java 语言服务（jdtls）的会话管理。每个工程最多一个 jdtls 进程，索引缓存放在
// daemon 主目录的 lsp/<项目 id>——不往用户仓库写任何东西。
//
// 启动是懒的：只有第一次“定义/引用/悬停”才拉进程。jdtls 导入 Maven 工程可能
// 几十秒，所以请求会等 ServiceReady；等不到也照发，服务端会给空结果或报错，
// 客户端看到的是真实原因，不是伪造的“没找到”。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"runlite/internal/ide"
	"runlite/internal/lsp"
)

const (
	javaStartTimeout   = 90 * time.Second
	javaRequestTimeout = 120 * time.Second
	javaReadLimit      = 4 << 20
)

type javaServers struct {
	dataRoot string
	tools    func() map[string]string

	mu       sync.Mutex
	live     map[string]*lsp.Session
	startErr map[string]startFailure
	starting map[string]chan struct{}
}

type startFailure struct {
	err error
	at  time.Time
}

func newJavaServers(home string, tools func() map[string]string) *javaServers {
	return &javaServers{
		dataRoot: filepath.Join(home, "lsp"),
		tools:    tools,
		live:     map[string]*lsp.Session{},
		startErr: map[string]startFailure{},
		starting: map[string]chan struct{}{},
	}
}

func (j *javaServers) toolPaths() map[string]string {
	if j.tools == nil {
		return nil
	}
	return j.tools()
}

func (j *javaServers) find() string { return lsp.Find("", j.toolPaths()) }

// dataDir 把项目 id 变成安全的目录名：id 可能含路径分隔符或 ".."，不能让它
// 把索引缓存写到 lsp/ 之外。
func (j *javaServers) dataDir(key string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, key)
	name = strings.Trim(name, ".")
	if name == "" {
		name = "project"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	return filepath.Join(j.dataRoot, name)
}

func (j *javaServers) status(key string) ide.JavaStatus {
	st := ide.JavaStatus{DataDir: j.dataDir(key), Exec: j.find()}
	st.Available = st.Exec != ""
	if !st.Available {
		st.Detail = lsp.ErrNotFound.Error()
		return st
	}
	j.mu.Lock()
	sess := j.live[key]
	fail, failed := j.startErr[key]
	j.mu.Unlock()
	if sess != nil && sess.Running() {
		st.Running = true
		st.Ready = sess.Ready()
		if !st.Ready {
			st.Detail = "语言服务已启动，正在导入工程（首次会解析 Maven 依赖）"
		}
		return st
	}
	if failed && time.Since(fail.at) < time.Minute {
		st.Detail = fail.err.Error()
	}
	return st
}

func (j *javaServers) liveSession(key string) *lsp.Session {
	j.mu.Lock()
	defer j.mu.Unlock()
	sess := j.live[key]
	if sess == nil || !sess.Running() {
		return nil
	}
	return sess
}

// session 返回（必要时拉起）该工程的 jdtls。并发调用只启动一次：后来的等
// starting 通道关闭后重试。
func (j *javaServers) session(ctx context.Context, key, dir string) (*lsp.Session, error) {
	for {
		j.mu.Lock()
		if sess := j.live[key]; sess != nil {
			if sess.Running() {
				j.mu.Unlock()
				return sess, nil
			}
			delete(j.live, key)
			_ = sess.Close()
		}
		if fail, ok := j.startErr[key]; ok && time.Since(fail.at) < 30*time.Second {
			j.mu.Unlock()
			return nil, fail.err
		}
		if ch := j.starting[key]; ch != nil {
			j.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		ch := make(chan struct{})
		j.starting[key] = ch
		j.mu.Unlock()

		sess, err := lsp.Start(ctx, lsp.Config{
			ToolPaths: j.toolPaths(),
			Root:      dir,
			Name:      filepath.Base(dir),
			DataDir:   j.dataDir(key),
			Timeout:   javaStartTimeout,
		})

		j.mu.Lock()
		delete(j.starting, key)
		if err != nil {
			j.startErr[key] = startFailure{err: err, at: time.Now()}
		} else {
			delete(j.startErr, key)
			j.live[key] = sess
		}
		close(ch)
		j.mu.Unlock()
		return sess, err
	}
}

func (j *javaServers) closeAll() {
	j.mu.Lock()
	sessions := make([]*lsp.Session, 0, len(j.live))
	for key, sess := range j.live {
		sessions = append(sessions, sess)
		delete(j.live, key)
	}
	j.mu.Unlock()
	for _, sess := range sessions {
		_ = sess.Close()
	}
}

// ---- 门面方法 ----

// JavaStatus 报告 jdtls 是否安装、进程是否在跑、工程是否导入完成。它不启动进程。
func (s *Service) JavaStatus(key string) (*ide.JavaStatus, error) {
	p, _, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	st := s.java.status(p.ID)
	return &st, nil
}

// JavaDefinition 返回光标处的定义（IDEA 的 Ctrl+B）。
func (s *Service) JavaDefinition(key string, req ide.PositionRequest) ([]ide.Location, error) {
	return s.javaLocations(key, req, false)
}

// JavaReferences 返回光标处的引用（IDEA 的 Find Usages）。
func (s *Service) JavaReferences(key string, req ide.PositionRequest) ([]ide.Location, error) {
	return s.javaLocations(key, req, true)
}

func (s *Service) javaLocations(key string, req ide.PositionRequest, refs bool) ([]ide.Location, error) {
	dir, full, content, line, char, err := s.javaPrepare(key, req)
	if err != nil {
		return nil, err
	}
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), javaRequestTimeout)
	defer cancel()
	sess, err := s.java.session(ctx, p.ID, dir)
	if err != nil {
		return nil, err
	}
	// 首次导入需要时间；就绪后再发请求，拿到的才是完整类型信息。
	sess.WaitReady(ctx)

	var locs []lsp.Location
	if refs {
		locs, err = sess.References(ctx, full, content, line, char)
	} else {
		locs, err = sess.Definition(ctx, full, content, line, char)
	}
	if err != nil {
		return nil, err
	}
	return toIdeLocations(dir, locs), nil
}

// JavaComplete 用 jdtls 给语义补全。候选为空不算错误：工程可能还没导入完成，
// 客户端应当回落静态候选。
func (s *Service) JavaComplete(key string, req ide.CompletionRequest) (*ide.CompletionResult, error) {
	dir, full, content, line, char, err := s.javaPrepare(key, ide.PositionRequest{
		Path: req.Path, Line: req.Line, Column: req.Column, Content: req.Content,
	})
	if err != nil {
		return nil, err
	}
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), javaRequestTimeout)
	defer cancel()
	sess, err := s.java.session(ctx, p.ID, dir)
	if err != nil {
		return nil, err
	}
	sess.WaitReady(ctx)
	items, err := sess.Completion(ctx, full, content, line, char)
	if err != nil {
		return nil, err
	}
	out := make([]ide.CompletionItem, 0, len(items))
	for _, it := range items {
		out = append(out, ide.CompletionItem{
			Label:  it.Label,
			Insert: it.Insert,
			Detail: it.Detail,
			Kind:   javaCompletionKind(it.Kind),
		})
	}
	return &ide.CompletionResult{Items: out, Source: "jdtls"}, nil
}

// javaCompletionKind 把 LSP 的 CompletionItemKind 翻成客户端能显示的词。
func javaCompletionKind(k int) string {
	switch k {
	case 2, 3:
		return "method"
	case 4:
		return "constructor"
	case 5:
		return "field"
	case 6:
		return "variable"
	case 7:
		return "class"
	case 8:
		return "interface"
	case 9:
		return "module"
	case 10:
		return "property"
	case 13:
		return "enum"
	case 14:
		return "keyword"
	case 15:
		return "snippet"
	case 21:
		return "constant"
	case 22:
		return "struct"
	case 25:
		return "type"
	}
	return "text"
}

// JavaHover 返回光标处的悬停文档。
func (s *Service) JavaHover(key string, req ide.PositionRequest) (*ide.Hover, error) {
	dir, full, content, line, char, err := s.javaPrepare(key, req)
	if err != nil {
		return nil, err
	}
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), javaRequestTimeout)
	defer cancel()
	sess, err := s.java.session(ctx, p.ID, dir)
	if err != nil {
		return nil, err
	}
	sess.WaitReady(ctx)
	text, err := sess.Hover(ctx, full, content, line, char)
	if err != nil {
		return nil, err
	}
	return &ide.Hover{Text: strings.TrimSpace(text)}, nil
}

// JavaDiagnostics 返回语言服务为某文件推送的诊断。它不主动启动进程：
// 没有运行中的会话就如实报告，而不是为了一次查询等一分钟导入。
func (s *Service) JavaDiagnostics(key, path string) ([]ide.Check, error) {
	p, dir, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	rel, full, err := javaRel(dir, path)
	if err != nil {
		return nil, err
	}
	_ = rel
	sess := s.java.liveSession(p.ID)
	if sess == nil {
		return nil, fmt.Errorf("语言服务未运行：先对 Java 文件做一次定义/悬停查询")
	}
	diags := sess.Diagnostics(full)
	out := make([]ide.Check, 0, len(diags))
	for _, d := range diags {
		out = append(out, ide.Check{
			Severity: javaSeverity(d.Severity),
			Code:     "jdt",
			Message:  d.Message,
			File:     rel,
			Line:     d.Range.Start.Line + 1,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out, nil
}

// javaPrepare 校验请求、取内容并把 1 基行/0 基 rune 列换成 LSP 的 0 基行与
// UTF-16 列。列换算很重要：emoji/中文之外，Java 源码里也可能有代理对。
func (s *Service) javaPrepare(key string, req ide.PositionRequest) (dir, full, content string, line, char int, err error) {
	_, dir, err = s.ideProject(key)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	_, full, err = javaRel(dir, req.Path)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	content = req.Content
	if content == "" {
		if st, statErr := os.Stat(full); statErr != nil || st.IsDir() {
			return "", "", "", 0, 0, fmt.Errorf("读不到 %s", req.Path)
		} else if st.Size() > javaReadLimit {
			return "", "", "", 0, 0, fmt.Errorf("%s 超过 %d MB，语言服务不处理", req.Path, javaReadLimit>>20)
		}
		raw, readErr := os.ReadFile(full)
		if readErr != nil {
			return "", "", "", 0, 0, readErr
		}
		content = string(raw)
	}
	if strings.TrimSpace(content) == "" {
		return "", "", "", 0, 0, fmt.Errorf("%s 是空文件", req.Path)
	}
	line = req.Line
	if line < 1 {
		line = 1
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if line > len(lines) {
		line = len(lines)
	}
	char = utf16Column(lines[line-1], req.Column)
	return dir, full, content, line - 1, char, nil
}

// javaRel 把请求里的相对路径解析成绝对路径，并拒绝越出工程。
func javaRel(dir, path string) (rel, full string, err error) {
	clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(path)), "/")
	if clean == "" {
		return "", "", fmt.Errorf("缺少文件路径")
	}
	if filepath.IsAbs(clean) || strings.HasPrefix(filepath.ToSlash(clean), "../") || clean == ".." {
		return "", "", fmt.Errorf("路径 %q 不在工程内", path)
	}
	full = filepath.Join(dir, filepath.FromSlash(clean))
	r, relErr := filepath.Rel(dir, full)
	if relErr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("路径 %q 不在工程内", path)
	}
	return filepath.ToSlash(r), full, nil
}

// utf16Column 把 rune 下标换成 UTF-16 code unit 下标（LSP 的列）。
func utf16Column(line string, runeCol int) int {
	if runeCol <= 0 {
		return 0
	}
	runes := []rune(line)
	if runeCol > len(runes) {
		runeCol = len(runes)
	}
	n := 0
	for _, r := range runes[:runeCol] {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func javaSeverity(s int) string {
	switch s {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	}
	return "hint"
}

// toIdeLocations 丢掉工程外的位置（JDK 源码、jar 里的类），并按文件/行排序去重。
func toIdeLocations(dir string, locs []lsp.Location) []ide.Location {
	out := make([]ide.Location, 0, len(locs))
	seen := map[string]bool{}
	for _, loc := range locs {
		abs, err := lsp.URIToPath(loc.URI)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(dir, abs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		file := filepath.ToSlash(rel)
		line := loc.Range.Start.Line + 1
		key := file + ":" + fmt.Sprint(line)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ide.Location{File: file, Line: line, Kind: "java", Detail: "jdtls"})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out
}
