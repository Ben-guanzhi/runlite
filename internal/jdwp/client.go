package jdwp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// 命令集与命令号（JDWP 规范）。
const (
	vmSet               = 1
	vmDispose           = 6
	vmIDSizes           = 7
	vmSuspend           = 8
	vmResume            = 9
	vmClassesBySig      = 2
	refTypeSet          = 2
	refTypeSignature    = 1
	refTypeMethods      = 5
	methodSet           = 6
	methodLineTable     = 1
	methodVarTable      = 2
	objectSet           = 9
	objectReferenceType = 1
	stringSet           = 10
	stringValue         = 1
	threadSet           = 11
	threadFrames        = 6
	eventReqSet         = 15
	eventReqClear       = 2
	stackFrameSet       = 16
	stackGetValues      = 1
	eventSet            = 64
	eventComposite      = 100
)

const (
	eventSingleStep   = 1
	eventBreakpoint   = 2
	eventClassPrepare = 8
	eventVMStart      = 90
	eventVMDeath      = 99
)

const suspendAll = 2

const (
	ModCount      = 1
	ModClassMatch = 5
	ModLocation   = 7
	ModStep       = 10
	ModMethod     = 11 // 方法断点修饰符
)

// StepDepth
const (
	StepInto = 0
	StepOver = 1
	StepOut  = 2
)

// ErrClosed 表示调试连接已经断开。
var ErrClosed = errors.New("调试连接已断开")

// Event 是从目标 VM 收到的事件（只保留 runlite 会用的三种）。
type Event struct {
	Kind      byte
	Thread    ID
	Location  Location
	TypeID    ID
	Signature string
}

// Stop 是一次“停下来”的快照。Reason 是 breakpoint / step。
type Stop struct {
	Thread   ID        `json:"-"`
	Location Location  `json:"-"`
	Reason   string    `json:"reason"`
	ClassSig string    `json:"classSig,omitempty"`
	Method   string    `json:"method,omitempty"`
	Line     int       `json:"line,omitempty"`
	At       time.Time `json:"at"`
}

// Breakpoint 是一条断点的状态。Pending 表示类还没加载，等 ClassPrepare。
type Breakpoint struct {
	Signature string `json:"signature"`
	Line      int    `json:"line"`
	RequestID int32  `json:"requestId,omitempty"`
	Pending   bool   `json:"pending"`
	Reason    string `json:"reason,omitempty"`
	ClassID   ID     `json:"-"`
	Method    string `json:"method,omitempty"`
	CodeIndex uint64 `json:"codeIndex,omitempty"`
}

// Client 是一条调试连接。所有导出方法都可以并发调用。
type Client struct {
	conn  net.Conn
	sizes sizes

	wmu  sync.Mutex
	next uint32

	pmu     sync.Mutex
	pending map[uint32]chan *packet

	done      chan struct{}
	closeOnce sync.Once
	errMu     sync.Mutex
	err       error

	evCh   chan Event
	stopCh chan Stop

	stopMu sync.Mutex
	last   *Stop

	bpMu       sync.Mutex
	pendingBPs map[string][]Breakpoint
	prepReq    map[string]int32
	bps        map[string]Breakpoint

	cacheMu sync.Mutex
	methods map[ID][]Method
	lines   map[lineKey][]lineEntry
	classes map[ID]string
	sigs    map[ID]string
}

type lineKey struct {
	class  ID
	method ID
}

// Method 是 ReferenceType.Methods 的一条。
type Method struct {
	ID      ID
	Name    string
	Sig     string
	ModBits uint32
}

type lineEntry struct {
	Index uint64
	Line  int
}

type pendingBP struct {
	sig  string
	line int
}

type jdwpError struct {
	code uint16
	cmd  string
}

func (e *jdwpError) Error() string {
	return fmt.Sprintf("%s 失败：%s", e.cmd, errorText(e.code))
}

// Dial 连接一个已经开着 JDWP 的 JVM（-agentlib:jdwp=...），完成握手与 IDSizes。
func Dial(addr string, timeout time.Duration) (*Client, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, fmt.Errorf("连接 jdwp %s 失败：%w", addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write([]byte("JDWP-Handshake")); err != nil {
		_ = conn.Close()
		return nil, err
	}
	hs := make([]byte, len("JDWP-Handshake"))
	if _, err := io.ReadFull(conn, hs); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("JDWP 握手失败：%w", err)
	}
	if string(hs) != "JDWP-Handshake" {
		_ = conn.Close()
		return nil, fmt.Errorf("目标不是 JDWP 调试端口（收到 %q）", string(hs))
	}

	c := &Client{
		conn:       conn,
		pending:    map[uint32]chan *packet{},
		done:       make(chan struct{}),
		evCh:       make(chan Event, 128),
		stopCh:     make(chan Stop, 16),
		pendingBPs: map[string][]Breakpoint{},
		prepReq:    map[string]int32{},
		bps:        map[string]Breakpoint{},
		methods:    map[ID][]Method{},
		lines:      map[lineKey][]lineEntry{},
		classes:    map[ID]string{},
		sigs:       map[ID]string{},
	}
	if err := c.readSizes(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	go c.readLoop()
	go c.controller()
	return c, nil
}

// readSizes 是握手后的第一条同步命令，此时还没有读循环。
func (c *Client) readSizes() error {
	id := c.newID()
	if err := writePacket(c.conn, id, vmSet, vmIDSizes, nil); err != nil {
		return err
	}
	var p *packet
	// 握手之后目标 VM 会主动推 VMStart(90)，它可能排在我们的回复前面。
	// 这里还没有读循环，不能把它当回复读：拿到非回复包就丢掉继续读。
	for {
		got, err := readPacket(c.conn)
		if err != nil {
			return err
		}
		if got.flags&0x80 == 0 {
			continue
		}
		if got.id != id {
			continue
		}
		p = got
		break
	}
	if p.errCode != 0 {
		return fmt.Errorf("读取 IDSizes 失败：%s", errorText(p.errCode))
	}
	r := newReader(p.data, defaultSizes())
	s := sizes{
		field:   int(r.u32()),
		method:  int(r.u32()),
		object:  int(r.u32()),
		refType: int(r.u32()),
		frame:   int(r.u32()),
	}
	if r.err != nil {
		return r.err
	}
	if s.field < 1 || s.method < 1 || s.object < 1 || s.refType < 1 || s.frame < 1 ||
		s.field > 8 || s.method > 8 || s.object > 8 || s.refType > 8 || s.frame > 8 {
		return fmt.Errorf("目标 VM 的 IDSizes 不合理：%+v", s)
	}
	c.sizes = s
	return nil
}

func (c *Client) newID() uint32 {
	c.wmu.Lock()
	c.next++
	id := c.next
	c.wmu.Unlock()
	return id
}

func (c *Client) readLoop() {
	for {
		p, err := readPacket(c.conn)
		if err != nil {
			c.fail(err)
			return
		}
		if trace := os.Getenv("RUNLITE_JDWP_TRACE"); trace != "" {
			fmt.Fprintf(os.Stderr, "jdwp pkt flags=%#x set=%d cmd=%d len=%d data=%x\n", p.flags, p.cmdSet, p.cmd, len(p.data), p.data)
		}
		if p.flags&0x80 != 0 {
			c.deliver(p)
			continue
		}
		c.handleEventPacket(p)
	}
}

func (c *Client) deliver(p *packet) {
	c.pmu.Lock()
	ch := c.pending[p.id]
	delete(c.pending, p.id)
	c.pmu.Unlock()
	if ch != nil {
		ch <- p
	}
}

func (c *Client) fail(err error) {
	c.errMu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.errMu.Unlock()
	c.closeOnce.Do(func() { close(c.done) })
}

func (c *Client) failure() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	if c.err != nil {
		return c.err
	}
	return ErrClosed
}

// call 发一条命令并等回复。
func (c *Client) call(ctx context.Context, cmdSet, cmd byte, data []byte) ([]byte, error) {
	id := c.newID()
	ch := make(chan *packet, 1)
	c.pmu.Lock()
	c.pending[id] = ch
	c.pmu.Unlock()

	c.wmu.Lock()
	err := writePacket(c.conn, id, cmdSet, cmd, data)
	c.wmu.Unlock()
	if err != nil {
		c.forget(id)
		return nil, err
	}

	select {
	case p := <-ch:
		if p.errCode != 0 {
			return nil, &jdwpError{code: p.errCode, cmd: fmt.Sprintf("%d/%d", cmdSet, cmd)}
		}
		return p.data, nil
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	case <-c.done:
		c.forget(id)
		return nil, c.failure()
	}
}

func (c *Client) forget(id uint32) {
	c.pmu.Lock()
	delete(c.pending, id)
	c.pmu.Unlock()
}

// callDefault 给内部命令一个固定超时：调试器不该因为目标 VM 不吭声而永远卡住。
func (c *Client) callDefault(cmdSet, cmd byte, data []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.call(ctx, cmdSet, cmd, data)
}

// ---- 事件 ----

func (c *Client) handleEventPacket(p *packet) {
	if p.cmdSet != eventSet || p.cmd != eventComposite {
		return
	}
	r := newReader(p.data, c.sizes)
	_ = r.u8() // suspendPolicy
	n := int(r.u32())
	if r.err != nil {
		return
	}
	for i := 0; i < n; i++ {
		kind := r.u8()
		switch kind {
		case eventBreakpoint, eventSingleStep:
			reqID := r.u32() // requestID
			if kind == eventSingleStep && reqID != 0 {
				// 单步是一次性动作：收到事件后立即撤销请求，否则在随后
				// Resume 时它会再次触发，把已经恢复的目标再次挂起。
				cb := &buf{}
				cb.u8(eventSingleStep)
				cb.u32(reqID)
				_, _ = c.callDefault(eventReqSet, eventReqClear, cb.bytes())
			}
			thread := r.id(c.sizes.object)
			loc := r.location()
			c.pushEvent(Event{Kind: kind, Thread: thread, Location: loc})
		case eventClassPrepare:
			_ = r.u32()
			_ = r.id(c.sizes.object) // 线程
			_ = r.u8()               // refTypeTag
			typeID := r.id(c.sizes.refType)
			sig := r.str()
			_ = r.u32() // status
			if r.err != nil {
				return
			}
			c.rememberClass(typeID, sig)
			c.pushEvent(Event{Kind: kind, TypeID: typeID, Signature: sig})
		case eventVMStart:
			_, _ = r.u32(), r.id(c.sizes.object)
		case eventVMDeath:
			_ = r.u32()
		default:
			// 我们只请求了上面几种；遇到不认识的（例如工具自行开启的事件）就没法安全跳过
			// 它的变长负载，直接放弃这一包，避免把后面的字节读错位。
			return
		}
	}
}

func (c *Client) pushEvent(ev Event) {
	select {
	case c.evCh <- ev:
	default:
		// 缓冲满说明消费者卡了；宁可丢事件，也不能让读循环停下来阻塞回复。
	}
}

func (c *Client) controller() {
	for {
		select {
		case ev := <-c.evCh:
			switch ev.Kind {
			case eventClassPrepare:
				c.onClassPrepare(ev.Signature)
			case eventBreakpoint, eventSingleStep:
				c.onStop(ev)
			}
		case <-c.done:
			return
		}
	}
}

// onClassPrepare：类加载后把之前挂起的断点真正设下去。
// 事件以 suspend=ALL 到达，所以装完后必须把 VM 放行——但如果 VM 本来就停在
// 某个断点上（LastStop 非空），这次 Resume 会把那个停点也放掉，绝不能做。
func (c *Client) onClassPrepare(sig string) {
	c.bpMu.Lock()
	bps := c.pendingBPs[sig]
	delete(c.pendingBPs, sig)
	c.bpMu.Unlock()
	for _, bp := range bps {
		set, err := c.installBreakpointAtClassPrepare(bp.Signature, bp.Line)
		c.bpMu.Lock()
		if err != nil {
			bp.Pending = false
			bp.Reason = err.Error()
			c.bps[bpKey(sig, bp.Line)] = bp
		} else {
			c.bps[bpKey(sig, bp.Line)] = set
		}
		c.bpMu.Unlock()
	}
	if c.LastStop() == nil {
		_ = c.Resume()
	}
}

func (c *Client) onStop(ev Event) {
	stop := Stop{Thread: ev.Thread, Location: ev.Location, Reason: "breakpoint", At: time.Now()}
	if ev.Kind == eventSingleStep {
		stop.Reason = "step"
	}
	if fr, err := c.framesFor(context.Background(), ev.Thread, 1); err == nil && len(fr) > 0 {
		stop.ClassSig = fr[0].ClassSig
		stop.Method = fr[0].Method
		stop.Line = fr[0].Line
	}
	c.stopMu.Lock()
	c.last = &stop
	c.stopMu.Unlock()
	select {
	case c.stopCh <- stop:
	default:
	}
}

// Stops 返回“停住”事件流；消费者应当持续读取。
func (c *Client) Stops() <-chan Stop { return c.stopCh }

// LastStop 返回最近一次停住的快照。
func (c *Client) LastStop() *Stop {
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	if c.last == nil {
		return nil
	}
	cp := *c.last
	return &cp
}

func (c *Client) clearStop() {
	c.stopMu.Lock()
	c.last = nil
	c.stopMu.Unlock()
}

// ---- 断点 ----

func bpKey(sig string, line int) string { return fmt.Sprintf("%s:%d", sig, line) }

// classNameFromSig turns a JNI class signature into the binary name JDWP
// ClassMatch expects: "LDemo;" -> "Demo", "Ldemo/App;" -> "demo.App".
func classNameFromSig(sig string) string {
	if len(sig) < 2 || sig[0] != 'L' {
		return sig
	}
	return strings.ReplaceAll(strings.TrimSuffix(sig[1:], ";"), "/", ".")
}

// SetBreakpoint 在类签名的第 line 行下断点。类还没加载时登记 ClassPrepare，
// 等加载后再设；返回值 Pending=true 表示“已排队”。
// 若 line <= 0，则在方法入口处下断点（method breakpoint），使用方法名提取签名。
func (c *Client) SetBreakpoint(sig string, line int) (Breakpoint, error) {
	if sig == "" || sig[0] != 'L' {
		return Breakpoint{}, fmt.Errorf("类签名无效：%q", sig)
	}
	if line <= 0 {
		// 方法断点：在方法入口处挂断。使用 ModMethod 修饰符。
		// 从类签名中提取方法名（最后部分，去掉分号和 L 前缀）
		methodName := sig[strings.LastIndex(sig, "/")+1 : len(sig)-1]
		if methodName == "" {
			methodName = sig[1 : len(sig)-1]
		}
		classID, err := c.classIDFromSig(sig)
		if err != nil {
			return Breakpoint{}, err
		}
		bp, err := c.installMethodBreakpoint(classID, methodName)
		if err != nil {
			return Breakpoint{}, err
		}
		c.bpMu.Lock()
		c.pendingBPs[sig] = append(c.pendingBPs[sig], bp)
		c.bps[bpKey(sig, -1)] = bp // -1 作为方法断点的占位
		c.bpMu.Unlock()
		return bp, nil
	}
	classID, loaded, err := c.classBySignature(sig)
	if err != nil {
		return Breakpoint{}, err
	}
	if !loaded {
		if err := c.ensureClassPrepare(sig); err != nil {
			return Breakpoint{}, err
		}
		bp := Breakpoint{Signature: sig, Line: line, Pending: true}
		c.bpMu.Lock()
		c.pendingBPs[sig] = append(c.pendingBPs[sig], bp)
		c.bps[bpKey(sig, line)] = bp
		c.bpMu.Unlock()
		return bp, nil
	}
	bp, err := c.installBreakpointAt(classID, sig, line)
	if err != nil {
		return Breakpoint{}, err
	}
	c.bpMu.Lock()
	c.bps[bpKey(sig, line)] = bp
	c.bpMu.Unlock()
	return bp, nil
}

// installMethodBreakpoint 在方法入口处安装断点。
// methodName 为方法的简单名称（不含 L 前缀和分号）。
func (c *Client) installMethodBreakpoint(classID ID, methodName string) (Breakpoint, error) {
	methods, err := c.refMethods(classID)
	if err != nil {
		return Breakpoint{}, err
	}
	for _, m := range methods {
		if m.Name == methodName || (m.Name != "" && strings.Contains(m.Name, methodName)) {
			mods := &buf{}
			mods.u8(ModMethod) // 方法断点修饰符
			mods.u8(1)         // ThreadOnly
			mods.id(classID, c.sizes.refType)
			mods.id(m.ID, c.sizes.method)
			mods.u32(1) // 计数为1
			reqID, err := c.requestEvent(eventBreakpoint, suspendAll, mods, 1)
			if err != nil {
				return Breakpoint{}, err
			}
			return Breakpoint{
				Signature: methodName, Line: 0, RequestID: reqID,
				ClassID: classID, Method: m.Name, CodeIndex: 0,
			}, nil
		}
	}
	return Breakpoint{}, fmt.Errorf("在类 %s 中找不到方法 %s", methodName, methodName)
}

func (c *Client) installBreakpoint(sig string, line int) (Breakpoint, error) {
	classID, loaded, err := c.classBySignature(sig)
	if err != nil {
		return Breakpoint{}, err
	}
	if !loaded {
		return Breakpoint{}, fmt.Errorf("类 %s 仍未加载", sig)
	}
	return c.installBreakpointAt(classID, sig, line)
}

func (c *Client) installBreakpointAt(classID ID, sig string, line int) (Breakpoint, error) {
	methods, err := c.refMethods(classID)
	if err != nil {
		return Breakpoint{}, err
	}
	for _, m := range methods {
		if m.Name == "<clinit>" {
			continue
		}
		entries, err := c.lineTable(classID, m.ID)
		if err != nil || len(entries) == 0 {
			continue
		}
		for _, e := range entries {
			if e.Line != line {
				continue
			}
			mods := &buf{}
			mods.u8(ModLocation)
			mods.u8(1) // TypeTag.CLASS
			mods.id(classID, c.sizes.refType)
			mods.id(m.ID, c.sizes.method)
			mods.u64(e.Index)
			reqID, err := c.requestEvent(eventBreakpoint, suspendAll, mods, 1)
			if err != nil {
				return Breakpoint{}, err
			}
			return Breakpoint{
				Signature: sig, Line: line, RequestID: reqID,
				ClassID: classID, Method: m.Name, CodeIndex: e.Index,
			}, nil
		}
	}
	return Breakpoint{}, fmt.Errorf("第 %d 行不在 %s 任何方法的行号表里（可能只有注释/空行，或源码与 class 不一致）", line, sig)
}

// installBreakpointAtClassPrepare 在类准备好时安装断点。用于 ClassPrepare 事件触发后的挂起断点。
func (c *Client) installBreakpointAtClassPrepare(sig string, line int) (Breakpoint, error) {
	classID, err := c.classIDFromSig(sig)
	if err != nil {
		return Breakpoint{}, err
	}
	methods, err := c.refMethods(classID)
	if err != nil {
		return Breakpoint{}, err
	}
	// 找到包含该行的方法
	for _, m := range methods {
		if m.Name == "<clinit>" {
			continue
		}
		entries, err := c.lineTable(classID, m.ID)
		if err != nil || len(entries) == 0 {
			continue
		}
		for _, e := range entries {
			if e.Line != line {
				continue
			}
			mods := &buf{}
			mods.u8(ModLocation)
			mods.u8(1) // TypeTag.CLASS
			mods.id(classID, c.sizes.refType)
			mods.id(m.ID, c.sizes.method)
			mods.u64(e.Index)
			reqID, err := c.requestEvent(eventBreakpoint, suspendAll, mods, 1)
			if err != nil {
				return Breakpoint{}, err
			}
			return Breakpoint{
				Signature: sig, Line: line, RequestID: reqID,
				ClassID: classID, Method: m.Name, CodeIndex: e.Index,
			}, nil
		}
	}
	return Breakpoint{}, fmt.Errorf("在类 %s 中找不到行 %d 的方法", sig, line)
}

// classIDFromSig 根据签名获取类 ID 的缓存查找
func (c *Client) classIDFromSig(sig string) (ID, error) {
	cid, _, err := c.classBySignature(sig)
	if err != nil {
		return 0, err
	}
	return cid, nil
}

// MethodIDFromSig 根据签名获取方法 ID 的缓存查找
func (c *Client) MethodIDFromSig(sig string) (ID, error) {
	methods, err := c.refMethodsBySig(sig)
	if err != nil {
		return 0, err
	}
	if len(methods) == 0 {
		return 0, fmt.Errorf("在类 %s 中找不到方法", sig)
	}
	return methods[0].ID, nil
}

// refMethodsBySig 根据类签名获取方法列表
func (c *Client) refMethodsBySig(sig string) ([]Method, error) {
	cid, _, err := c.classBySignature(sig)
	if err != nil {
		return nil, err
	}
	return c.refMethods(cid)
}

// Breakpoints 返回当前断点（含挂起中的）。
func (c *Client) Breakpoints() []Breakpoint {
	c.bpMu.Lock()
	defer c.bpMu.Unlock()
	out := make([]Breakpoint, 0, len(c.bps))
	for _, bp := range c.bps {
		out = append(out, bp)
	}
	return out
}

// ClearBreakpoint 清掉一个断点请求。
func (c *Client) ClearBreakpoint(bp Breakpoint) error {
	if bp.RequestID == 0 {
		// A pending breakpoint was installed later by onClassPrepare with a
		// real request ID; the caller still holds the original (ID=0) value.
		// Look up the installed one by key so the JVM request is actually
		// cleared — otherwise the breakpoint keeps firing on later iterations.
		c.bpMu.Lock()
		installed, found := c.bps[bpKey(bp.Signature, bp.Line)]
		delete(c.bps, bpKey(bp.Signature, bp.Line))
		c.bpMu.Unlock()
		if found && installed.RequestID != 0 {
			b := &buf{}
			b.u8(eventBreakpoint)
			b.u32(uint32(installed.RequestID))
			_, err := c.callDefault(eventReqSet, eventReqClear, b.bytes())
			return err
		}
		return nil
	}
	b := &buf{}
	b.u8(eventBreakpoint)
	b.u32(uint32(bp.RequestID))
	if _, err := c.callDefault(eventReqSet, eventReqClear, b.bytes()); err != nil {
		return err
	}
	c.bpMu.Lock()
	delete(c.bps, bpKey(bp.Signature, bp.Line))
	c.bpMu.Unlock()
	return nil
}

func (c *Client) ensureClassPrepare(sig string) error {
	c.bpMu.Lock()
	_, ok := c.prepReq[sig]
	c.bpMu.Unlock()
	if ok {
		return nil
	}
	mods := &buf{}
	if os.Getenv("RUNLITE_JDWP_ALL_PREPARE") == "" {
		mods.u8(ModClassMatch)
		// ClassPrepare 的 ClassMatch 匹配的是类名（JDWP "class name"，如 Demo），
		// 不是 JNI 签名（LDemo;）。传签名会永远匹配不到，目标一路跑到结束。
		mods.str(classNameFromSig(sig))
	}
	// 按 ALL 挂起：类刚准备好时程序马上就会执行到它，如果不停下来装断点，
	// 小方法的执行比安装快得多（实测迷你 Demo 在 ClassPrepare 后一个回合就跑完了）。
	// 装完断点在 onClassPrepare 里恢复；策略必须与那里成对，否则目标会一直停着。
	reqID, err := c.requestEvent(eventClassPrepare, suspendAll, mods, 1)
	if err != nil {
		return err
	}
	c.bpMu.Lock()
	c.prepReq[sig] = reqID
	c.bpMu.Unlock()
	return nil
}

func (c *Client) requestEvent(kind, policy byte, mods *buf, count uint32) (int32, error) {
	b := &buf{}
	b.u8(kind)
	b.u8(policy)
	b.u32(count)
	b.b = append(b.b, mods.bytes()...)
	raw, err := c.callDefault(eventReqSet, 1, b.bytes())
	if err != nil {
		return 0, err
	}
	r := newReader(raw, c.sizes)
	id := r.u32()
	if r.err != nil {
		return 0, r.err
	}
	return int32(id), nil
}

// ---- 控制 ----

// Resume 恢复所有线程。
func (c *Client) Resume() error {
	c.clearStop()
	_, err := c.callDefault(vmSet, vmResume, nil)
	return err
}

// Suspend 暂停所有线程。
func (c *Client) Suspend() error {
	_, err := c.callDefault(vmSet, vmSuspend, nil)
	return err
}

// Step 在指定线程上单步。depth=0:step into, depth=1:step over, depth=2:step out
// mods 可以是 ModStep（行单步）|ModMethod（方法断点）
func (c *Client) Step(thread ID, depth int, mods byte) error {
	if thread == 0 {
		return fmt.Errorf("没有停住的线程可单步")
	}
	if mods == 0 {
		mods = ModStep
	}
	b := &buf{}
	b.u8(mods)
	b.id(thread, c.sizes.object)
	b.u32(1) // StepSize.LINE 默认行单步
	b.u32(uint32(depth))
	_, err := c.requestEvent(eventSingleStep, suspendAll, b, 1)
	if err != nil {
		return err
	}
	return c.Resume()
}

// Close 断开连接。先 Dispose，让目标 VM 知道调试器走了。
func (c *Client) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _ = c.call(ctx, vmSet, vmDispose, nil)
	cancel()
	c.closeOnce.Do(func() { close(c.done) })
	return c.conn.Close()
}

// Done 在连接断开时关闭。
func (c *Client) Done() <-chan struct{} { return c.done }

// ---- 元数据 ----

func (c *Client) rememberClass(typeID ID, sig string) {
	c.cacheMu.Lock()
	c.classes[typeID] = sig
	c.cacheMu.Unlock()
}

func (c *Client) classBySignature(sig string) (ID, bool, error) {
	b := &buf{}
	b.str(sig)
	raw, err := c.callDefault(vmSet, vmClassesBySig, b.bytes())
	if err != nil {
		return 0, false, err
	}
	r := newReader(raw, c.sizes)
	n := int(r.u32())
	if r.err != nil {
		return 0, false, r.err
	}
	for i := 0; i < n; i++ {
		_ = r.u8() // refTypeTag
		id := r.id(c.sizes.refType)
		_ = r.u32() // status
		if r.err != nil {
			return 0, false, r.err
		}
		c.rememberClass(id, sig)
		return id, true, nil
	}
	return 0, false, nil
}

func (c *Client) refMethods(classID ID) ([]Method, error) {
	c.cacheMu.Lock()
	if m, ok := c.methods[classID]; ok {
		c.cacheMu.Unlock()
		return m, nil
	}
	c.cacheMu.Unlock()

	b := &buf{}
	b.id(classID, c.sizes.refType)
	raw, err := c.callDefault(refTypeSet, refTypeMethods, b.bytes())
	if err != nil {
		return nil, err
	}
	r := newReader(raw, c.sizes)
	n := int(r.u32())
	out := make([]Method, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Method{
			ID:      r.id(c.sizes.method),
			Name:    r.str(),
			Sig:     r.str(),
			ModBits: r.u32(),
		})
	}
	if r.err != nil {
		return nil, r.err
	}
	c.cacheMu.Lock()
	c.methods[classID] = out
	c.cacheMu.Unlock()
	return out, nil
}

func (c *Client) lineTable(classID, methodID ID) ([]lineEntry, error) {
	key := lineKey{class: classID, method: methodID}
	c.cacheMu.Lock()
	if e, ok := c.lines[key]; ok {
		c.cacheMu.Unlock()
		return e, nil
	}
	c.cacheMu.Unlock()

	b := &buf{}
	b.id(classID, c.sizes.refType)
	b.id(methodID, c.sizes.method)
	raw, err := c.callDefault(methodSet, methodLineTable, b.bytes())
	if err != nil {
		return nil, err
	}
	r := newReader(raw, c.sizes)
	_ = r.u64() // start
	_ = r.u64() // end
	n := int(r.u32())
	out := make([]lineEntry, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, lineEntry{Index: r.u64(), Line: int(r.u32())})
	}
	if r.err != nil {
		return nil, r.err
	}
	c.cacheMu.Lock()
	c.lines[key] = out
	c.cacheMu.Unlock()
	return out, nil
}

func (c *Client) refSignature(typeID ID) (string, error) {
	c.cacheMu.Lock()
	if s, ok := c.sigs[typeID]; ok {
		c.cacheMu.Unlock()
		return s, nil
	}
	c.cacheMu.Unlock()

	b := &buf{}
	b.id(typeID, c.sizes.refType)
	raw, err := c.callDefault(refTypeSet, refTypeSignature, b.bytes())
	if err != nil {
		return "", err
	}
	r := newReader(raw, c.sizes)
	sig := r.str()
	if r.err != nil {
		return "", r.err
	}
	c.cacheMu.Lock()
	c.sigs[typeID] = sig
	c.cacheMu.Unlock()
	return sig, nil
}
