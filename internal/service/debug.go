package service

// 调试会话：daemon 持有到目标 JVM 的 JDWP 连接。客户端（CLI/GUI/MCP）只发 HTTP，
// 断点、暂停位置与栈都在 daemon 里，切客户端不会丢状态。
//
// 目标 JVM 由项目自己启动（pom/gradle 里加 -agentlib:jdwp，或用
// `runlite start <项目> --debug` 的后续版本）。这里只负责 attach，不负责拉 JVM：
// 调试与运行是两条生命周期，混在一起会让“停掉调试”变成“停掉服务”。

import (
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"runlite/internal/jdwp"
	"runlite/internal/project"
)

// DebugStatus 是调试面板需要的全部状态。
type DebugStatus struct {
	Attached    bool              `json:"attached"`
	Address     string            `json:"address,omitempty"`
	Stopped     bool              `json:"stopped"`
	Stop        *jdwp.Stop        `json:"stop,omitempty"`
	Breakpoints []DebugBreakpoint `json:"breakpoints,omitempty"`
	Detail      string            `json:"detail,omitempty"`
}

// DebugBreakpoint 是“文件:行”视角的断点。
type DebugBreakpoint struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Signature string `json:"signature"`
	Pending   bool   `json:"pending"`
	Method    string `json:"method,omitempty"`
	Reason    string `json:"reason,omitempty"`
	RequestID int32  `json:"requestId,omitempty"`
}

type debugSession struct {
	dir  string
	addr string
	c    *jdwp.Client

	mu   sync.Mutex
	bps  []DebugBreakpoint
	last *jdwp.Stop
}

func (d *debugSession) status() *DebugStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := &DebugStatus{Attached: true, Address: d.addr, Breakpoints: append([]DebugBreakpoint(nil), d.bps...)}
	if d.last != nil {
		cp := *d.last
		st.Stop = &cp
		st.Stopped = true
	}
	return st
}

func (s *Service) debugSession(key string) (*project.Project, *debugSession, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, nil, err
	}
	s.debugMu.Lock()
	d := s.debug[p.ID]
	s.debugMu.Unlock()
	if d == nil {
		return nil, nil, fmt.Errorf("项目 %s 没有调试会话：先 runlite debug <项目> attach --port N", p.Name)
	}
	return p, d, nil
}

// DebugAttach 连接一个已经开着 JDWP 的 JVM。重复 attach 会先断开旧连接。
func (s *Service) DebugAttach(key string, port int, host string) (*DebugStatus, error) {
	if port <= 0 || port > 65535 {
		return nil, fmt.Errorf("端口无效：%d", port)
	}
	p, dir, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(host) == "" {
		host = "127.0.0.1"
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	c, err := jdwp.Dial(addr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	d := &debugSession{dir: dir, addr: addr, c: c}
	s.debugMu.Lock()
	old := s.debug[p.ID]
	s.debug[p.ID] = d
	s.debugMu.Unlock()
	if old != nil {
		_ = old.c.Close()
	}
	go func() {
		for {
			select {
			case st := <-c.Stops():
				d.mu.Lock()
				cp := st
				d.last = &cp
				d.mu.Unlock()
			case <-c.Done():
				return
			}
		}
	}()
	st := d.status()
	st.Detail = "已连接；目标 JVM 若以 suspend=n 启动，请先下断点再触发业务"
	return st, nil
}

// DebugStatus 不启动/不连接，只报告当前会话。
func (s *Service) DebugStatus(key string) (*DebugStatus, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	s.debugMu.Lock()
	d := s.debug[p.ID]
	s.debugMu.Unlock()
	if d == nil {
		return &DebugStatus{Detail: "没有调试会话（attach 一个 JDWP 端口后可用）"}, nil
	}
	select {
	case <-d.c.Done():
		return &DebugStatus{Detail: "调试连接已断开"}, nil
	default:
	}
	st := d.status()
	if !st.Stopped {
		st.Detail = "运行中；命中断点或单步后会停住"
	}
	return st, nil
}

// DebugBreak 在源码行上下断点。类未加载时挂起，加载后自动生效。
func (s *Service) DebugBreak(key, path string, line int) (*DebugStatus, error) {
	_, d, err := s.debugSession(key)
	if err != nil {
		return nil, err
	}
	rel, _, err := debugRel(d.dir, path)
	if err != nil {
		return nil, err
	}
	sig, err := jdwp.ClassSignatureFromPath(rel)
	if err != nil {
		return nil, err
	}
	bp, err := d.c.SetBreakpoint(sig, line)
	if err != nil {
		return nil, err
	}
	entry := DebugBreakpoint{
		Path: rel, Line: line, Signature: sig, Pending: bp.Pending,
		Method: bp.Method, Reason: bp.Reason, RequestID: bp.RequestID,
	}
	d.mu.Lock()
	replaced := false
	for i := range d.bps {
		if d.bps[i].Path == rel && d.bps[i].Line == line {
			d.bps[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		d.bps = append(d.bps, entry)
	}
	d.mu.Unlock()
	st := d.status()
	return st, nil
}

// DebugClearBreakpoints 清掉会话里的全部断点。
func (s *Service) DebugClearBreakpoints(key string) (*DebugStatus, error) {
	_, d, err := s.debugSession(key)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	bps := append([]DebugBreakpoint(nil), d.bps...)
	d.mu.Unlock()
	for _, b := range bps {
		_ = d.c.ClearBreakpoint(jdwp.Breakpoint{
			Signature: b.Signature, Line: b.Line, RequestID: b.RequestID,
		})
	}
	d.mu.Lock()
	d.bps = nil
	d.mu.Unlock()
	return d.status(), nil
}

// DebugResume 恢复所有线程。
func (s *Service) DebugResume(key string) (*DebugStatus, error) {
	_, d, err := s.debugSession(key)
	if err != nil {
		return nil, err
	}
	if err := d.c.Resume(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.last = nil
	d.mu.Unlock()
	return d.status(), nil
}

// DebugStep 单步（into/over/out），然后继续执行到下一个停点。
func (s *Service) DebugStep(key, kind string) (*DebugStatus, error) {
	_, d, err := s.debugSession(key)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	last := d.last
	d.mu.Unlock()
	if last == nil {
		return nil, fmt.Errorf("当前没有停住的线程：先让断点命中，或先 suspend")
	}
	depth := jdwp.StepOver
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "over":
	case "into":
		depth = jdwp.StepInto
	case "out":
		depth = jdwp.StepOut
	default:
		return nil, fmt.Errorf("单步方式 %q 无效（into/over/out）", kind)
	}
	if err := d.c.Step(last.Thread, depth, jdwp.ModStep); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.last = nil
	d.mu.Unlock()
	return d.status(), nil
}

// DebugStack 返回当前停住线程的调用栈。
func (s *Service) DebugStack(key string) ([]jdwp.Frame, error) {
	_, d, err := s.debugSession(key)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	last := d.last
	d.mu.Unlock()
	if last == nil {
		return nil, fmt.Errorf("当前没有停住的线程")
	}
	return d.c.Frames(last.Thread)
}

// DebugLocals 返回指定栈帧的局部变量。
func (s *Service) DebugLocals(key string, frame int) ([]jdwp.Variable, error) {
	_, d, err := s.debugSession(key)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	last := d.last
	d.mu.Unlock()
	if last == nil {
		return nil, fmt.Errorf("当前没有停住的线程")
	}
	return d.c.Locals(last.Thread, frame)
}

// DebugWait 等下一次停住（断点/单步）。timeout 上限 5 分钟。
func (s *Service) DebugWait(key string, timeout time.Duration) (*DebugStatus, error) {
	_, d, err := s.debugSession(key)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > 5*time.Minute {
		timeout = 5 * time.Minute
	}
	deadline := time.Now().Add(timeout)
	for {
		d.mu.Lock()
		last := d.last
		d.mu.Unlock()
		if last != nil {
			return d.status(), nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%v 内没有停住（断点没命中？）", timeout)
		}
		select {
		case <-d.c.Done():
			return nil, fmt.Errorf("调试连接已断开")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// DebugDetach 断开调试连接，目标 JVM 继续运行。
func (s *Service) DebugDetach(key string) error {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return err
	}
	s.debugMu.Lock()
	d := s.debug[p.ID]
	delete(s.debug, p.ID)
	s.debugMu.Unlock()
	if d == nil {
		return fmt.Errorf("没有调试会话")
	}
	return d.c.Close()
}

// closeDebug 在 daemon 关闭时统一断开。
func (s *Service) closeDebug() {
	s.debugMu.Lock()
	sessions := make([]*debugSession, 0, len(s.debug))
	for id, d := range s.debug {
		sessions = append(sessions, d)
		delete(s.debug, id)
	}
	s.debugMu.Unlock()
	for _, d := range sessions {
		_ = d.c.Close()
	}
}

// debugRel 校验“文件:行”请求里的路径在工程内。
func debugRel(dir, path string) (rel, full string, err error) {
	clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(path)), "/")
	if clean == "" {
		return "", "", fmt.Errorf("缺少文件路径")
	}
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", "", fmt.Errorf("路径 %q 不在工程内", path)
	}
	full = filepath.Join(dir, filepath.FromSlash(clean))
	r, relErr := filepath.Rel(dir, full)
	if relErr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("路径 %q 不在工程内", path)
	}
	return filepath.ToSlash(r), full, nil
}
