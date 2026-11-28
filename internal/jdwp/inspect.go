package jdwp

// 停了以后能看见什么：栈帧与局部变量。值只做只读解析——求值/改值需要
// InvokeMethod，那会把调试器变成一个小小的求值器，不在这一步的范围里。

import (
	"context"
	"fmt"
	"math"
	"strings"
)

// Frame 是一个栈帧。FrameID 只在对应线程挂起期间有效。
type Frame struct {
	Index     int    `json:"index"`
	FrameID   ID     `json:"-"`
	ClassID   ID     `json:"-"`
	ClassSig  string `json:"classSig"`
	MethodID  ID     `json:"-"`
	Method    string `json:"method"`
	Line      int    `json:"line"`
	CodeIndex uint64 `json:"codeIndex"`
}

// Variable 是一个局部变量。
type Variable struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Slot  int    `json:"slot"`
	Value string `json:"value"`
}

// Frames 返回线程的完整调用栈（已解析类名、方法名与行号）。
func (c *Client) Frames(thread ID) ([]Frame, error) {
	return c.framesFor(context.Background(), thread, -1)
}

func (c *Client) framesFor(ctx context.Context, thread ID, limit int) ([]Frame, error) {
	if thread == 0 {
		return nil, fmt.Errorf("没有指定的线程")
	}
	b := &buf{}
	b.id(thread, c.sizes.object)
	b.u32(0) // startFrame
	if limit > 0 {
		b.u32(uint32(limit))
	} else {
		b.u32(0xFFFFFFFF) // -1：取全部剩余
	}
	raw, err := c.call(ctx, threadSet, threadFrames, b.bytes())
	if err != nil {
		return nil, err
	}
	r := newReader(raw, c.sizes)
	n := int(r.u32())
	out := make([]Frame, 0, n)
	for i := 0; i < n; i++ {
		f := Frame{Index: i, FrameID: r.id(c.sizes.frame)}
		loc := r.location()
		f.ClassID, f.MethodID, f.CodeIndex = loc.ClassID, loc.MethodID, loc.CodeIndex
		out = append(out, f)
	}
	if r.err != nil {
		return nil, r.err
	}
	for i := range out {
		out[i] = c.resolveFrame(out[i])
	}
	return out, nil
}

func (c *Client) resolveFrame(f Frame) Frame {
	if sig, err := c.refSignature(f.ClassID); err == nil {
		f.ClassSig = sig
	}
	if methods, err := c.refMethods(f.ClassID); err == nil {
		for _, m := range methods {
			if m.ID == f.MethodID {
				f.Method = m.Name
				break
			}
		}
	}
	if entries, err := c.lineTable(f.ClassID, f.MethodID); err == nil {
		for _, e := range entries {
			if e.Index <= f.CodeIndex {
				f.Line = e.Line
			}
		}
	}
	return f
}

type variableEntry struct {
	codeIndex uint64
	name      string
	sig       string
	length    uint32
	slot      int
}

// Locals 读取指定栈帧（0 = 当前帧）的局部变量及其值。
func (c *Client) Locals(thread ID, frameIndex int) ([]Variable, error) {
	frames, err := c.framesFor(context.Background(), thread, frameIndex+1)
	if err != nil {
		return nil, err
	}
	if frameIndex < 0 || frameIndex >= len(frames) {
		return nil, fmt.Errorf("栈帧 %d 不存在（共 %d 帧）", frameIndex, len(frames))
	}
	fr := frames[frameIndex]

	vars, err := c.varTable(fr.ClassID, fr.MethodID, fr.CodeIndex)
	if err != nil {
		return nil, err
	}
	if len(vars) == 0 {
		return nil, nil
	}

	b := &buf{}
	b.id(thread, c.sizes.object)
	b.id(fr.FrameID, c.sizes.frame)
	b.u32(uint32(len(vars)))
	for _, v := range vars {
		b.u32(uint32(v.slot))
		sig := v.sig
		if sig == "" {
			sig = "V"
		}
		b.u8(sig[0])
	}
	raw, err := c.callDefault(stackFrameSet, stackGetValues, b.bytes())
	if err != nil {
		return nil, err
	}
	r := newReader(raw, c.sizes)
	n := int(r.u32())
	out := make([]Variable, 0, n)
	for i := 0; i < n; i++ {
		tag := r.u8()
		name, sig, slot := "", "", 0
		if i < len(vars) {
			name, sig, slot = vars[i].name, vars[i].sig, vars[i].slot
		}
		out = append(out, Variable{Name: name, Type: sig, Slot: slot, Value: c.readValueText(r, tag)})
	}
	if r.err != nil {
		return nil, r.err
	}
	return out, nil
}

// varTable 取 VariableTable 并只留当前 code index 可见的槽位。
func (c *Client) varTable(classID, methodID ID, codeIndex uint64) ([]variableEntry, error) {
	b := &buf{}
	b.id(classID, c.sizes.refType)
	b.id(methodID, c.sizes.method)
	raw, err := c.callDefault(methodSet, methodVarTable, b.bytes())
	if err != nil {
		// 编译时没带 -g 就没有局部变量名：不是错误，只是没有信息。
		return nil, nil
	}
	r := newReader(raw, c.sizes)
	_ = r.u32() // argCnt
	n := int(r.u32())
	var out []variableEntry
	for i := 0; i < n; i++ {
		e := variableEntry{
			codeIndex: r.u64(),
			name:      r.str(),
			sig:       r.str(),
			length:    r.u32(),
			slot:      int(r.u32()),
		}
		if r.err != nil {
			return nil, r.err
		}
		if codeIndex >= e.codeIndex && codeIndex < e.codeIndex+uint64(e.length) {
			out = append(out, e)
		}
	}
	return out, nil
}

// readValueText 读一个 tagged value 并渲染成文本。
func (c *Client) readValueText(r *reader, tag byte) string {
	switch tag {
	case 'V':
		return ""
	case 'Z':
		if r.u8() != 0 {
			return "true"
		}
		return "false"
	case 'B':
		return fmt.Sprintf("%d", int8(r.u8()))
	case 'C':
		return string(rune(r.u16()))
	case 'S':
		return fmt.Sprintf("%d", int16(r.u16()))
	case 'I':
		return fmt.Sprintf("%d", int32(r.u32()))
	case 'J':
		return fmt.Sprintf("%d", int64(r.u64()))
	case 'F':
		return fmt.Sprintf("%v", math.Float32frombits(r.u32()))
	case 'D':
		return fmt.Sprintf("%v", math.Float64frombits(r.u64()))
	case 'L', '[', 't', 'g', 'l', 'c', 's':
		obj := r.id(c.sizes.object)
		if r.err != nil {
			return ""
		}
		if obj == 0 {
			return "null"
		}
		if tag == 's' {
			if s, err := c.stringValue(obj); err == nil {
				return s
			}
			return "string@" + fmt.Sprint(obj)
		}
		if tag == '[' {
			if n, err := c.arrayLength(obj); err == nil {
				return fmt.Sprintf("%s(%d)", c.objectType(obj), n)
			}
		}
		if sig := c.objectType(obj); sig != "" {
			return strings.TrimSuffix(sig, ";") + "@" + fmt.Sprint(obj)
		}
		return "@" + fmt.Sprint(obj)
	}
	return ""
}

func (c *Client) stringValue(obj ID) (string, error) {
	b := &buf{}
	b.id(obj, c.sizes.object)
	raw, err := c.callDefault(stringSet, stringValue, b.bytes())
	if err != nil {
		return "", err
	}
	r := newReader(raw, c.sizes)
	s := r.str()
	return s, r.err
}

func (c *Client) arrayLength(obj ID) (int, error) {
	b := &buf{}
	b.id(obj, c.sizes.object)
	raw, err := c.callDefault(13, 1, b.bytes()) // ArrayReference.Length
	if err != nil {
		return 0, err
	}
	r := newReader(raw, c.sizes)
	n := int(r.u32())
	return n, r.err
}

// objectType 把对象 ID 解析成类的 JNI 签名（例如 "Ljava/lang/String;"）。
func (c *Client) objectType(obj ID) string {
	b := &buf{}
	b.id(obj, c.sizes.object)
	raw, err := c.callDefault(objectSet, objectReferenceType, b.bytes())
	if err != nil {
		return ""
	}
	r := newReader(raw, c.sizes)
	_ = r.u8()
	typeID := r.id(c.sizes.refType)
	if r.err != nil {
		return ""
	}
	sig, err := c.refSignature(typeID)
	if err != nil {
		return ""
	}
	return sig
}
