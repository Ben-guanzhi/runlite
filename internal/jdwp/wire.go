// Package jdwp 是一个够用的 Java Debug Wire Protocol 客户端：握手、按类签名下断点、
// 命中断点后的栈与局部变量、单步与恢复。
//
// 它不实现调试器的全部能力（求值、修改变量、监视点、方法断点），但把 IDEA 调试
// 里最常用的那条路走通：在源码行上停住，看看栈和变量，再继续。
package jdwp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ID 是 JDWP 里各种对象/方法/类标识的通用表示。实际宽度由目标 VM 的 IDSizes 决定。
type ID uint64

// sizes 是目标 VM 的标识宽度（字节）。不同 JVM 可能不同，必须问，不能假设。
type sizes struct {
	field   int
	method  int
	object  int
	refType int
	frame   int
}

func defaultSizes() sizes { return sizes{field: 4, method: 8, object: 8, refType: 8, frame: 8} }

// packet 是一个 JDWP 包。11 字节包头 + 负载。
type packet struct {
	id      uint32
	flags   byte
	cmdSet  byte
	cmd     byte
	errCode uint16
	data    []byte
}

func readPacket(r io.Reader) (*packet, error) {
	var head [11]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(head[0:4])
	if length < 11 || length > 64<<20 {
		return nil, fmt.Errorf("JDWP 包长度非法：%d", length)
	}
	p := &packet{
		id:    binary.BigEndian.Uint32(head[4:8]),
		flags: head[8],
	}
	if p.flags&0x80 != 0 {
		p.errCode = binary.BigEndian.Uint16(head[9:11])
	} else {
		p.cmdSet, p.cmd = head[9], head[10]
	}
	if n := int(length) - 11; n > 0 {
		p.data = make([]byte, n)
		if _, err := io.ReadFull(r, p.data); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func writePacket(w io.Writer, id uint32, cmdSet, cmd byte, data []byte) error {
	buf := make([]byte, 11+len(data))
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(buf)))
	binary.BigEndian.PutUint32(buf[4:8], id)
	buf[8] = 0
	buf[9], buf[10] = cmdSet, cmd
	copy(buf[11:], data)
	_, err := w.Write(buf)
	return err
}

func writeReply(w io.Writer, id uint32, errCode uint16, data []byte) error {
	buf := make([]byte, 11+len(data))
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(buf)))
	binary.BigEndian.PutUint32(buf[4:8], id)
	buf[8] = 0x80
	binary.BigEndian.PutUint16(buf[9:11], errCode)
	copy(buf[11:], data)
	_, err := w.Write(buf)
	return err
}

// buf 是负载编码器。JDWP 一律大端。
type buf struct{ b []byte }

func (w *buf) u8(v byte)    { w.b = append(w.b, v) }
func (w *buf) u16(v uint16) { w.b = binary.BigEndian.AppendUint16(w.b, v) }
func (w *buf) u32(v uint32) { w.b = binary.BigEndian.AppendUint32(w.b, v) }
func (w *buf) u64(v uint64) { w.b = binary.BigEndian.AppendUint64(w.b, v) }
func (w *buf) id(v ID, size int) {
	switch size {
	case 4:
		w.u32(uint32(v))
	case 2:
		w.u16(uint16(v))
	default:
		w.u64(uint64(v))
	}
}

// str 按规范写 "int 长度 + UTF-8 字节"。
func (w *buf) str(s string) {
	w.u32(uint32(len(s)))
	w.b = append(w.b, s...)
}

func (w *buf) bytes() []byte { return w.b }

// reader 是负载解码器。任何越界都会置 err，后续调用返回零值，
// 调用方只需在结尾检查一次——比每读一个字段都判错轻。
type reader struct {
	b     []byte
	off   int
	err   error
	sizes sizes
}

func newReader(b []byte, s sizes) *reader { return &reader{b: b, sizes: s} }

func (r *reader) need(n int) bool {
	if r.err != nil {
		return false
	}
	if r.off+n > len(r.b) {
		r.err = errors.New("JDWP 负载被截断")
		return false
	}
	return true
}

func (r *reader) u8() byte {
	if !r.need(1) {
		return 0
	}
	v := r.b[r.off]
	r.off++
	return v
}

func (r *reader) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := binary.BigEndian.Uint16(r.b[r.off:])
	r.off += 2
	return v
}

func (r *reader) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := binary.BigEndian.Uint32(r.b[r.off:])
	r.off += 4
	return v
}

func (r *reader) u64() uint64 {
	if !r.need(8) {
		return 0
	}
	v := binary.BigEndian.Uint64(r.b[r.off:])
	r.off += 8
	return v
}

func (r *reader) id(size int) ID {
	switch size {
	case 4:
		return ID(r.u32())
	case 2:
		return ID(r.u16())
	default:
		return ID(r.u64())
	}
}

func (r *reader) str() string {
	n := int(r.u32())
	if n < 0 || !r.need(n) {
		return ""
	}
	s := string(r.b[r.off : r.off+n])
	r.off += n
	return s
}

func (r *reader) location() Location {
	loc := Location{
		TypeTag:   r.u8(),
		ClassID:   r.id(r.sizes.refType),
		MethodID:  r.id(r.sizes.method),
		CodeIndex: r.u64(),
	}
	return loc
}

// Location 是一个可执行位置：类 + 方法 + 字节码下标。
type Location struct {
	TypeTag   byte   `json:"typeTag"`
	ClassID   ID     `json:"classId"`
	MethodID  ID     `json:"methodId"`
	CodeIndex uint64 `json:"codeIndex"`
}

// 错误码只在提示里出现；不需要穷举。
func errorText(code uint16) string {
	switch code {
	case 10:
		return "INVALID_THREAD"
	case 13:
		return "THREAD_NOT_SUSPENDED"
	case 20:
		return "INVALID_OBJECT"
	case 21:
		return "INVALID_CLASS"
	case 22:
		return "CLASS_NOT_PREPARED"
	case 23:
		return "INVALID_METHODID"
	case 24:
		return "INVALID_LOCATION"
	case 30:
		return "INVALID_FRAMEID"
	case 31:
		return "NO_MORE_FRAMES"
	case 100:
		return "VM_DEAD"
	}
	return fmt.Sprintf("错误码 %d", code)
}

// ClassSignatureFromPath 把 src/main/java/com/demo/UserService.java 变成
// "Lcom/demo/UserService;"。找不到 java 源码根时返回错误。
func ClassSignatureFromPath(rel string) (string, error) { return classSignatureFromPath(rel) }

// classSignatureFromPath 是上面的实现。
func classSignatureFromPath(rel string) (string, error) {
	slash := strings.ReplaceAll(rel, "\\", "/")
	for _, root := range []string{"src/main/java/", "src/test/java/"} {
		if i := strings.Index(slash, root); i >= 0 {
			pkg := strings.TrimSuffix(slash[i+len(root):], ".java")
			if pkg == "" || strings.Contains(pkg, "..") {
				break
			}
			return "L" + pkg + ";", nil
		}
	}
	// 兜底：只要路径以 .java 结尾，就把去掉首尾的路径当包名（有些工程目录不是标准布局）。
	// 非 .java 文件不猜：拿一个 README 去查类只会得到一个空结果，比报错更难查。
	if !strings.HasSuffix(slash, ".java") {
		return "", fmt.Errorf("%q 不是 .java 源文件", rel)
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(slash, "/"), ".java")
	if trimmed == "" || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("%q 不像 Java 源文件路径", rel)
	}
	return "L" + trimmed + ";", nil
}
