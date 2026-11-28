package jdwp

import (
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// fakeVM 是一个只回答测试所需命令的 JDWP 服务端。它的 ID 宽度一律 4 字节，
// 顺带验证客户端确实读了 IDSizes 而不是假设 8 字节。
const (
	fClassApp   ID = 0x11
	fClassLate  ID = 0x33
	fMethodRun  ID = 0x22
	fMethodLate ID = 0x44
	fThread     ID = 0x55
	fFrame      ID = 0x66
	fString     ID = 0x99
)

type reqSet struct {
	kind byte
	raw  []byte
}

type fakeVM struct {
	ln   net.Listener
	addr string

	mu   sync.Mutex
	conn net.Conn
	next uint32
	sets []reqSet

	latePrepared bool
	stopThread   ID
	frameClass   ID
	frameMethod  ID
	frameIndex   uint64
}

func startFake(t *testing.T) *fakeVM {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	vm := &fakeVM{ln: ln, addr: ln.Addr().String(), frameClass: fClassApp, frameMethod: fMethodRun, frameIndex: 5}
	go vm.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return vm
}

func (v *fakeVM) serve() {
	conn, err := v.ln.Accept()
	if err != nil {
		return
	}
	v.mu.Lock()
	v.conn = conn
	v.mu.Unlock()
	hs := make([]byte, len("JDWP-Handshake"))
	if _, err := io.ReadFull(conn, hs); err != nil {
		return
	}
	if _, err := conn.Write([]byte("JDWP-Handshake")); err != nil {
		return
	}
	for {
		p, err := readPacket(conn)
		if err != nil {
			return
		}
		data, code := v.handle(p.cmdSet, p.cmd, p.data)
		if err := writeReply(conn, p.id, code, data); err != nil {
			return
		}
	}
}

func (v *fakeVM) handle(set, cmd byte, payload []byte) ([]byte, uint16) {
	r := newReader(payload, sizes{field: 4, method: 4, object: 4, refType: 4, frame: 4})
	w := &buf{}
	switch {
	case set == 1 && cmd == 7: // IDSizes
		for i := 0; i < 5; i++ {
			w.u32(4)
		}
		return w.bytes(), 0
	case set == 1 && cmd == 2: // ClassesBySignature
		sig := r.str()
		v.mu.Lock()
		late := v.latePrepared
		v.mu.Unlock()
		if sig == "Ldemo/Late;" && !late {
			w.u32(0)
			return w.bytes(), 0
		}
		id := fClassApp
		if sig == "Ldemo/Late;" {
			id = fClassLate
		}
		w.u32(1)
		w.u8(1)
		w.id(id, 4)
		w.u32(3)
		return w.bytes(), 0
	case set == 2 && cmd == 1: // ReferenceType.Signature
		id := r.id(4)
		if id == fClassLate {
			w.str("Ldemo/Late;")
		} else {
			w.str("Ldemo/App;")
		}
		return w.bytes(), 0
	case set == 2 && cmd == 5: // ReferenceType.Methods
		id := r.id(4)
		w.u32(1)
		if id == fClassLate {
			w.id(fMethodLate, 4)
			w.str("late")
		} else {
			w.id(fMethodRun, 4)
			w.str("run")
		}
		w.str("()V")
		w.u32(1)
		return w.bytes(), 0
	case set == 6 && cmd == 1: // Method.LineTable
		_ = r.id(4) // class
		method := r.id(4)
		w.u64(0)
		w.u64(100)
		if method == fMethodLate {
			w.u32(2)
			w.u64(0)
			w.u32(6)
			w.u64(3)
			w.u32(7)
		} else {
			w.u32(2)
			w.u64(0)
			w.u32(3)
			w.u64(5)
			w.u32(4)
		}
		return w.bytes(), 0
	case set == 15 && cmd == 1: // EventRequest.Set
		kind := r.u8()
		_ = r.u8() // policy
		_ = r.u32()
		v.mu.Lock()
		v.sets = append(v.sets, reqSet{kind: kind, raw: append([]byte(nil), payload...)})
		v.next++
		n := v.next
		v.mu.Unlock()
		w.u32(n)
		return w.bytes(), 0
	case set == 15 && cmd == 2: // EventRequest.Clear
		return nil, 0
	case set == 1 && cmd == 9, set == 1 && cmd == 8: // Resume / Suspend
		return nil, 0
	case set == 11 && cmd == 6: // ThreadReference.Frames
		_ = r.id(4)
		_ = r.u32()
		_ = r.u32()
		v.mu.Lock()
		class, method, index := v.frameClass, v.frameMethod, v.frameIndex
		v.mu.Unlock()
		w.u32(1)
		w.id(fFrame, 4)
		w.u8(1)
		w.id(class, 4)
		w.id(method, 4)
		w.u64(index)
		return w.bytes(), 0
	case set == 6 && cmd == 2: // Method.VariableTable
		w.u32(0)
		w.u32(1)
		w.u64(0)
		w.str("who")
		w.str("Ljava/lang/String;")
		w.u32(10)
		w.u32(0)
		return w.bytes(), 0
	case set == 16 && cmd == 1: // StackFrame.GetValues
		_ = r.id(4)
		_ = r.id(4)
		n := int(r.u32())
		w.u32(uint32(n))
		for i := 0; i < n; i++ {
			_ = r.u32() // slot
			_ = r.u8()  // sigbyte
			w.u8('s')
			w.id(fString, 4)
		}
		return w.bytes(), 0
	case set == 10 && cmd == 1: // StringReference.Value
		_ = r.id(4)
		w.str("bob")
		return w.bytes(), 0
	case set == 1 && cmd == 6: // Dispose
		return nil, 0
	}
	return nil, 35 // NOT_IMPLEMENTED
}

func (v *fakeVM) sendEvent(payload []byte) {
	v.mu.Lock()
	conn := v.conn
	v.mu.Unlock()
	if conn == nil {
		return
	}
	_ = writePacket(conn, 0, eventSet, eventComposite, payload)
}

// breakpointEvent 组织一个复合事件包，里面只有一次断点命中。
func (v *fakeVM) breakpointEvent(requestID uint32, class, method ID, index uint64) []byte {
	w := &buf{}
	w.u8(suspendAll)
	w.u32(1)
	w.u8(eventBreakpoint)
	w.u32(requestID)
	w.id(0x55, 4)
	w.u8(1)
	w.id(class, 4)
	w.id(method, 4)
	w.u64(index)
	return w.bytes()
}

func (v *fakeVM) classPrepareEvent(requestID uint32, sig string) []byte {
	w := &buf{}
	w.u8(suspendAll)
	w.u32(1)
	w.u8(eventClassPrepare)
	w.u32(requestID)
	w.id(0x55, 4)
	w.u8(1)
	w.id(fClassLate, 4)
	w.str(sig)
	w.u32(3)
	return w.bytes()
}

func (v *fakeVM) setKinds() []byte {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]byte, 0, len(v.sets))
	for _, s := range v.sets {
		out = append(out, s.kind)
	}
	return out
}

func (v *fakeVM) lastSet() reqSet {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.sets) == 0 {
		return reqSet{}
	}
	return v.sets[len(v.sets)-1]
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func TestDialAndBreakpointOnLoadedClass(t *testing.T) {
	vm := startFake(t)
	c, err := Dial(vm.addr, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	bp, err := c.SetBreakpoint("Ldemo/App;", 4)
	if err != nil {
		t.Fatalf("SetBreakpoint: %v", err)
	}
	if bp.Pending {
		t.Fatal("类已加载时不该挂起")
	}
	if bp.Method != "run" || bp.CodeIndex != 5 || bp.RequestID == 0 {
		t.Fatalf("断点定位不对: %+v", bp)
	}
	set := vm.lastSet()
	if set.kind != eventBreakpoint {
		t.Fatalf("事件请求 kind = %d，期望 %d", set.kind, eventBreakpoint)
	}
	// 断点修饰符：LocationOnly + 类 + 方法 + 字节码下标
	r := newReader(set.raw, sizes{field: 4, method: 4, object: 4, refType: 4, frame: 4})
	_ = r.u8()
	_ = r.u8()
	_ = r.u32()
	if mod := r.u8(); mod != ModLocation {
		t.Fatalf("修饰符 = %d，期望 LocationOnly", mod)
	}
	_ = r.u8()
	if got := r.id(4); got != fClassApp {
		t.Fatalf("断点类 = %#x", got)
	}
	if got := r.id(4); got != fMethodRun {
		t.Fatalf("断点方法 = %#x", got)
	}
	if got := r.u64(); got != 5 {
		t.Fatalf("断点字节码下标 = %d，期望 5", got)
	}

	vm.sendEvent(vm.breakpointEvent(uint32(bp.RequestID), fClassApp, fMethodRun, 5))
	waitFor(t, "命中断点", func() bool { return c.LastStop() != nil })
	st := c.LastStop()
	if st.Line != 4 || st.Method != "run" || st.ClassSig != "Ldemo/App;" || st.Reason != "breakpoint" {
		t.Fatalf("停点信息不对: %+v", st)
	}

	frames, err := c.Frames(st.Thread)
	if err != nil {
		t.Fatalf("Frames: %v", err)
	}
	if len(frames) != 1 || frames[0].Line != 4 || frames[0].Method != "run" || frames[0].ClassSig != "Ldemo/App;" {
		t.Fatalf("栈帧不对: %+v", frames)
	}

	vars, err := c.Locals(st.Thread, 0)
	if err != nil {
		t.Fatalf("Locals: %v", err)
	}
	if len(vars) != 1 || vars[0].Name != "who" || vars[0].Value != "bob" {
		t.Fatalf("局部变量不对: %+v", vars)
	}

	if err := c.Resume(); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if c.LastStop() != nil {
		t.Fatal("恢复后不该还留着停点")
	}
	for _, kind := range vm.setKinds() {
		if kind != eventBreakpoint {
			t.Fatalf("意外的事件请求 kind=%d", kind)
		}
	}
	if err := c.ClearBreakpoint(bp); err != nil {
		t.Fatalf("ClearBreakpoint: %v", err)
	}
	if len(c.Breakpoints()) != 0 {
		t.Fatalf("清掉后还剩 %d 个断点", len(c.Breakpoints()))
	}
}

func TestPendingBreakpointWaitsForClassPrepare(t *testing.T) {
	vm := startFake(t)
	c, err := Dial(vm.addr, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	bp, err := c.SetBreakpoint("Ldemo/Late;", 7)
	if err != nil {
		t.Fatalf("SetBreakpoint: %v", err)
	}
	if !bp.Pending {
		t.Fatal("类没加载时应当挂起")
	}
	set := vm.lastSet()
	if set.kind != eventClassPrepare {
		t.Fatalf("应登记 ClassPrepare，实际 kind=%d", set.kind)
	}
	// ClassMatch 修饰符带的是 JDWP 类名（demo.Late），不是 JNI 签名（Ldemo/Late;）。
	want := "demo.Late"
	if got := string(set.raw[len(set.raw)-len(want):]); got != want {
		t.Fatalf("ClassMatch 类名不对: %q，期望 %q", got, want)
	}

	vm.mu.Lock()
	vm.latePrepared = true
	vm.frameClass, vm.frameMethod, vm.frameIndex = fClassLate, fMethodLate, 3
	vm.mu.Unlock()
	vm.sendEvent(vm.classPrepareEvent(1, "Ldemo/Late;"))

	waitFor(t, "挂起断点自动落地", func() bool {
		for _, b := range c.Breakpoints() {
			if b.Signature == "Ldemo/Late;" && !b.Pending && b.RequestID != 0 {
				return true
			}
		}
		return false
	})
	for _, b := range c.Breakpoints() {
		if b.Pending {
			t.Fatalf("还有挂起断点: %+v", b)
		}
		if b.Line != 7 || b.Method != "late" || b.CodeIndex != 3 {
			t.Fatalf("落地后的断点不对: %+v", b)
		}
	}
}

func TestBreakpointLineWithoutCode(t *testing.T) {
	vm := startFake(t)
	c, err := Dial(vm.addr, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	if _, err := c.SetBreakpoint("Ldemo/App;", 42); err == nil {
		t.Fatal("行号不在行号表里应当报错，而不是悄悄成功")
	}
}

func TestClassSignatureFromPath(t *testing.T) {
	cases := []struct{ in, want string }{
		{"src/main/java/com/demo/App.java", "Lcom/demo/App;"},
		{"src/test/java/com/demo/AppTest.java", "Lcom/demo/AppTest;"},
		{"src\\main\\java\\com\\demo\\App.java", "Lcom/demo/App;"},
		{"app/src/main/java/com/demo/App.java", "Lcom/demo/App;"},
		{"plain/Demo.java", "Lplain/Demo;"},
	}
	for _, c := range cases {
		got, err := ClassSignatureFromPath(c.in)
		if err != nil || got != c.want {
			t.Fatalf("%q -> %q (%v)，期望 %q", c.in, got, err, c.want)
		}
	}
	if _, err := ClassSignatureFromPath("README.md"); err == nil {
		t.Fatal("非 java 文件应当报错")
	}
}

// 确认解码器在负载被截断时置错而不是越界 panic。
func TestReaderTruncated(t *testing.T) {
	r := newReader([]byte{0, 0, 0}, defaultSizes())
	_ = r.u32()
	_ = r.u64()
	if r.err == nil {
		t.Fatal("截断的负载应当报错")
	}
}
