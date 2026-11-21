package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"runlite/internal/effects"
	"runlite/internal/fsutil"
	"runlite/internal/proc"
)

// TestErrorCodeMapping 钉住哨兵错误 → 机器可读 code 的映射。客户端靠这些 code
// 判断错误种类，映射错了会静默退化成"按中文文案猜"。
func TestErrorCodeMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"撤回空栈", effects.ErrEmpty, CodeEmptyStack},
		{"重做空栈", effects.ErrEmptyRedo, CodeEmptyRedo},
		{"项目没在跑", proc.ErrNotRunning, CodeNotRunning},
		{"路径越界", fsutil.ErrOutsideProject, CodeOutside},
		{"撤回冲突", &effects.ConflictError{Seq: 1, Path: "a.txt"}, CodeConflict},
		{"包装过的空栈", errors.Join(errors.New("撤回失败"), effects.ErrEmpty), CodeEmptyStack},
		{"未知错误", errors.New("连接失败"), ""},
		{"nil", nil, ""},
	}
	for _, c := range cases {
		if got := errorCode(c.err); got != c.want {
			t.Errorf("%s: errorCode = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestWriteErrIncludesCode HTTP 响应体里必须带 code：这是客户端唯一能拿到的
// 机器可读信息（错误类型本身在序列化时已经丢了）。
func TestWriteErrIncludesCode(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{effects.ErrEmpty, CodeEmptyStack},
		{effects.ErrEmptyRedo, CodeEmptyRedo},
		{proc.ErrNotRunning, CodeNotRunning},
		{errors.New("普通错误"), ""},
	}
	for _, c := range cases {
		rr := httptest.NewRecorder()
		writeErr(rr, http.StatusBadRequest, c.err)
		var body struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("解析响应: %v (%s)", err, rr.Body.String())
		}
		if body.Error != c.err.Error() {
			t.Errorf("error = %q, want %q", body.Error, c.err.Error())
		}
		if body.Code != c.code {
			t.Errorf("code = %q, want %q", body.Code, c.code)
		}
	}
}

// TestClientReadsErrorCode 端到端：handler 用 writeErr 写出的 code，能穿过
// Client.Do 落到 *HTTPError.Code，供调用方用 IsCode 判断。
func TestClientReadsErrorCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusBadRequest, effects.ErrEmpty)
	}))
	defer srv.Close()

	c := &Client{base: srv.URL, http: srv.Client()}
	err := c.Do(http.MethodGet, "/whatever", nil, nil)
	var he *HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("应是 *HTTPError, got %T %v", err, err)
	}
	if !he.IsCode(CodeEmptyStack) {
		t.Fatalf("IsCode(EMPTY_STACK) 应为 true, got Code=%q", he.Code)
	}
	if he.StatusCode != http.StatusBadRequest {
		t.Fatalf("StatusCode = %d", he.StatusCode)
	}
}

// TestHTTPErrorIsCodeNilSafe 空指针不该 panic（errors.As 拿不到时的兜底）。
func TestHTTPErrorIsCodeNilSafe(t *testing.T) {
	var he *HTTPError
	if he.IsCode(CodeEmptyStack) {
		t.Fatal("nil HTTPError 不该匹配任何 code")
	}
}
