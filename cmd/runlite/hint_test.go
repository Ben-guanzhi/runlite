package main

import (
	"errors"
	"strings"
	"testing"

	"runlite/internal/api"
	"runlite/internal/effects"
	"runlite/internal/proc"
)

// TestIsEmptyStackErr 钉住 HTTP 边界后的空栈判断：daemon 把 err.Error() 序列化
// 进 JSON 的 error 字段，客户端拿到的是 *api.HTTPError，errors.Is(ErrEmpty)
// 永远不成立——之前 revertErrHint / cmdRedo 里的那两行其实是死代码。
func TestIsEmptyStackErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"本地直连的哨兵错误", effects.ErrEmpty, true},
		{"HTTP 400 包装后的空栈", &api.HTTPError{StatusCode: 400, Message: effects.ErrEmpty.Error()}, true},
		{"HTTP 400 带上下文的空栈", &api.HTTPError{StatusCode: 400, Message: "重做失败：" + effects.ErrEmpty.Error()}, true},
		{"新 daemon 的机器码（改了文案也认）", &api.HTTPError{StatusCode: 400, Message: "任意措辞", Code: api.CodeEmptyStack}, true},
		{"409 冲突", &api.HTTPError{StatusCode: 409, Message: "先撤 #2"}, false},
		{"空重做栈（专用错误，不该误判成撤回空栈）", &api.HTTPError{StatusCode: 400, Message: effects.ErrEmptyRedo.Error()}, false},
		{"空重做栈的机器码", &api.HTTPError{StatusCode: 400, Message: "任意措辞", Code: api.CodeEmptyRedo}, false},
		{"普通错误", errors.New("连接失败"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := isEmptyStackErr(c.err); got != c.want {
			t.Errorf("%s: isEmptyStackErr = %v, want %v (err=%v)", c.name, got, c.want, c.err)
		}
	}
}

// TestRevertErrHint 空栈给友好提示，409 冲突补 --force 引导，其它错误原样透出。
func TestRevertErrHint(t *testing.T) {
	if got := revertErrHint(&api.HTTPError{StatusCode: 400, Message: effects.ErrEmpty.Error()}); got.Error() != "没有可撤回的文件效果" {
		t.Fatalf("空栈提示不对: %q", got.Error())
	}
	got := revertErrHint(&api.HTTPError{StatusCode: 409, Message: "撤回 #1 会覆盖后写的 #2；先撤 #2"})
	if !strings.Contains(got.Error(), "--force") {
		t.Fatalf("409 应补 --force 引导: %q", got.Error())
	}
	orig := errors.New("连接失败")
	if revertErrHint(orig) != orig {
		t.Fatal("其它错误应原样透出")
	}
}

// TestEffectsAllRejectsProjectArg --all 是跨项目总览，多给一个项目名不能静默吞掉。
// 这个检查必须发生在连 daemon 之前（不依赖网络）。
func TestEffectsAllRejectsProjectArg(t *testing.T) {
	t.Setenv("RUNLITE_HOME", t.TempDir())
	err := cmdEffects([]string{"--all", "someproj"})
	if err == nil {
		t.Fatal("--all 带项目名应报错")
	}
	if !strings.Contains(err.Error(), "someproj") || !strings.Contains(err.Error(), "--all") {
		t.Fatalf("错误应点明冲突的用法: %q", err.Error())
	}
}

// TestIsNotRunningErr 机器码优先、旧 daemon 文案兜底、哨兵错误也认。
func TestIsNotRunningErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"本地哨兵", proc.ErrNotRunning, true},
		{"机器码（改了文案也认）", &api.HTTPError{StatusCode: 400, Message: "任意措辞", Code: api.CodeNotRunning}, true},
		{"旧 daemon 文案一", &api.HTTPError{StatusCode: 400, Message: "当前没有在运行"}, true},
		{"旧 daemon 文案二", &api.HTTPError{StatusCode: 400, Message: "还没有运行记录"}, true},
		{"真错误", &api.HTTPError{StatusCode: 400, Message: "端口被占用"}, false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := isNotRunningErr(c.err); got != c.want {
			t.Errorf("%s: isNotRunningErr = %v, want %v", c.name, got, c.want)
		}
	}
}
