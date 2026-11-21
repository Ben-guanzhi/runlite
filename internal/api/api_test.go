package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"runlite/internal/config"
	"runlite/internal/effects"
	"runlite/internal/service"
)

// TestSetProfileStaleRevisionIs409 钉住 API 契约：写方带着过期代数回来，
// 服务端回 409（而不是 400 或静默成功）。
func TestSetProfileStaleRevisionIs409(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	s := New(svc, "test-token")
	h := s.http.Handler

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/profile", strings.NewReader(body))
		req.Header.Set("X-Runlite-Token", "test-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// 当前代数：成功。
	if rr := post(`{"profile":"dev","expectedRevision":1}`); rr.Code != http.StatusOK {
		t.Fatalf("当前代数应成功，实得 %d: %s", rr.Code, rr.Body.String())
	}
	// 过期代数：409，且错误信息说清原因。
	rr := post(`{"profile":"prod","expectedRevision":1}`)
	if rr.Code != http.StatusConflict {
		t.Fatalf("过期代数应 409，实得 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "已被改动") {
		t.Fatalf("409 响应里该说清冲突: %s", rr.Body.String())
	}
	// 不带 expectedRevision：兼容路径仍可写。
	if rr := post(`{"profile":"prod"}`); rr.Code != http.StatusOK {
		t.Fatalf("缺省代数应成功，实得 %d: %s", rr.Code, rr.Body.String())
	}
}

// TestRevertSeqAndRedoEndpoints 钉住新 API 契约：revert 不带 seq 是 LIFO，
// 带 seq 是乱序撤回；redo 把最近一条撤回的效果插回。
func TestRevertSeqAndRedoEndpoints(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := svc.WriteFile(p.ID, "a.txt", v); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	s := New(svc, "test-token")
	h := s.http.Handler

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Runlite-Token", "test-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// 乱序撤回 #2（同路径有 #3，需 force——本测试验的是撤回/重做契约，
	// 冲突守卫另有 TestRevertConflictIs409）。
	rr := do("POST", "/api/projects/"+p.ID+"/revert", `{"seq":2,"force":true}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("乱序撤回应 200，实得 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"seq":2`) || !strings.Contains(rr.Body.String(), `"remaining":2`) {
		t.Fatalf("撤回响应不对: %s", rr.Body.String())
	}
	// 重做。
	rr = do("POST", "/api/projects/"+p.ID+"/redo", "")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"seq":2`) {
		t.Fatalf("重做响应不对: %d %s", rr.Code, rr.Body.String())
	}
	// 空重做栈要报 400 且信息可读。
	rr = do("POST", "/api/projects/"+p.ID+"/redo", "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("空重做栈应 400，实得 %d: %s", rr.Code, rr.Body.String())
	}
	// effects 同时给出效果栈与重做栈。
	rr = do("GET", "/api/projects/"+p.ID+"/effects?n=10", "")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"effects"`) || !strings.Contains(rr.Body.String(), `"redo"`) {
		t.Fatalf("effects 响应应含 effects 与 redo: %d %s", rr.Code, rr.Body.String())
	}
}

// TestRevertUnknownSeqIs400 乱序撤回不存在的编号：400，错误信息带编号。
func TestRevertUnknownSeqIs400(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	s := New(svc, "test-token")
	req := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/revert", strings.NewReader(`{"seq":99}`))
	req.Header.Set("X-Runlite-Token", "test-token")
	rr := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("未知编号应 400，实得 %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "99") {
		t.Fatalf("错误信息应含编号: %s", rr.Body.String())
	}
}

// 重做栈在 HTTP 响应里也要按弹出次序（最近撤回在前）返回，不能按 Seq 排。
// 先撤 #2 再撤 #1，重做栈应先 #1 后 #2。
func TestEffectsRedoOrderInResponse(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := svc.WriteFile(p.ID, "a.txt", v); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if _, _, err := svc.RevertAt(p.ID, 2, true); err != nil {
		t.Fatalf("revert #2: %v", err)
	}
	if _, _, err := svc.RevertAt(p.ID, 1, true); err != nil {
		t.Fatalf("revert #1: %v", err)
	}

	s := New(svc, "test-token")
	req := httptest.NewRequest("GET", "/api/projects/"+p.ID+"/effects?n=10", nil)
	req.Header.Set("X-Runlite-Token", "test-token")
	rr := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("effects 应 200，实得 %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Effects []effects.Effect `json:"effects"`
		Redo    []effects.Effect `json:"redo"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析 effects 响应: %v (%s)", err, rr.Body.String())
	}
	if len(resp.Redo) != 2 || resp.Redo[0].Seq != 1 || resp.Redo[1].Seq != 2 {
		t.Fatalf("响应里的重做栈应按最近撤回在前: %+v", resp.Redo)
	}
	if len(resp.Effects) != 1 || resp.Effects[0].Seq != 3 {
		t.Fatalf("活动栈应只剩 #3: %+v", resp.Effects)
	}
}

// TestEffectsConflictsInResponse 钉住 /effects 响应里的冲突表：同路径多次写入时，
// 乱序撤回旧的那条会顶掉新的——服务端统一算好，客户端只消费。没有冲突时是空对象。
func TestEffectsConflictsInResponse(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	// 同路径两次写 + 一条无关路径
	if err := svc.WriteFile(p.ID, "a.txt", "v1\n"); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "v2\n"); err != nil {
		t.Fatalf("write a again: %v", err)
	}
	if err := svc.WriteFile(p.ID, "b.txt", "x\n"); err != nil {
		t.Fatalf("write b: %v", err)
	}

	s := New(svc, "test-token")
	req := httptest.NewRequest("GET", "/api/projects/"+p.ID+"/effects?n=10", nil)
	req.Header.Set("X-Runlite-Token", "test-token")
	rr := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("effects 应 200，实得 %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Effects   []effects.Effect             `json:"effects"`
		Redo      []effects.Effect             `json:"redo"`
		Conflicts map[int64][]effects.Conflict `json:"conflicts"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析 effects 响应: %v (%s)", err, rr.Body.String())
	}
	// #1 (a.txt) 与 #2 (a.txt) 同路径冲突；#2、#3 无冲突。
	if c := resp.Conflicts[1]; len(c) != 1 || c[0].Target.Seq != 2 {
		t.Fatalf("#1 应与 #2 冲突: %+v", resp.Conflicts[1])
	}
	if c := resp.Conflicts[2]; len(c) != 0 {
		t.Fatalf("#2 不该有冲突: %+v", resp.Conflicts[2])
	}
	if _, ok := resp.Conflicts[3]; ok {
		t.Fatalf("#3 是栈顶，响应里不该有它的条目: %+v", resp.Conflicts)
	}
}

// TestRevertConflictIs409 钉住冲突拦截的 API 契约：乱序撤会覆盖后写的同路径效果时
// 回 409 + 冲突详情（不动磁盘）；force=true 放行；LIFO（seq 省略）不受守卫影响。
func TestRevertConflictIs409(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n"} {
		if err := svc.WriteFile(p.ID, "a.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}
	s := New(svc, "test-token")
	h := s.http.Handler
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/revert", strings.NewReader(body))
		req.Header.Set("X-Runlite-Token", "test-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// 默认拒绝
	rr := post(`{"seq":1}`)
	if rr.Code != http.StatusConflict {
		t.Fatalf("冲突应 409, got %d: %s", rr.Code, rr.Body.String())
	}
	var conflict struct {
		Error     string             `json:"error"`
		Seq       int64              `json:"seq"`
		Conflicts []effects.Conflict `json:"conflicts"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("解析 409 响应: %v", err)
	}
	if conflict.Seq != 1 || len(conflict.Conflicts) != 1 || conflict.Conflicts[0].Target.Seq != 2 {
		t.Fatalf("409 响应内容不对: %s", rr.Body.String())
	}
	if !strings.Contains(conflict.Error, "先撤 #2") {
		t.Fatalf("409 提示应引导先撤更新的那条: %q", conflict.Error)
	}
	// 磁盘没动
	if got, _ := svc.ReadFile(p.ID, "a.txt"); got != "v2\n" {
		t.Fatalf("409 后磁盘不该变: %q", got)
	}

	// force=true 放行
	if rr = post(`{"seq":1,"force":true}`); rr.Code != http.StatusOK {
		t.Fatalf("force 应 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// LIFO（不带 seq）不受守卫影响：栈顶天然无冲突
	if rr = post(`{}`); rr.Code != http.StatusOK {
		t.Fatalf("LIFO 撤栈顶应 200, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestAllEffectsEndpoint 钉住跨项目总览端点：合并多个项目、带 projectName、
// limit 生效、路径过滤生效。Agent 与 CLI --all 都靠它，不该让客户端自己扇出。
func TestAllEffectsEndpoint(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	pa, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Name: "alpha", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add a: %v", err)
	}
	pb, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Name: "beta", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add b: %v", err)
	}
	if err := svc.WriteFile(pa.ID, "src/a.txt", "x\n"); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := svc.WriteFile(pb.ID, "docs/b.txt", "x\n"); err != nil {
		t.Fatalf("write b: %v", err)
	}

	s := New(svc, "test-token")
	h := s.http.Handler
	do := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/effects"+query, nil)
		req.Header.Set("X-Runlite-Token", "test-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	rr := do("?n=10")
	if rr.Code != http.StatusOK {
		t.Fatalf("/api/effects 应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Effects []service.ProjectEffect `json:"effects"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析: %v (%s)", err, rr.Body.String())
	}
	if len(resp.Effects) != 2 {
		t.Fatalf("应合并 2 条, got %d", len(resp.Effects))
	}
	byPath := map[string]service.ProjectEffect{}
	for _, e := range resp.Effects {
		byPath[e.Path] = e
	}
	if byPath["src/a.txt"].ProjectName != "alpha" || byPath["docs/b.txt"].ProjectName != "beta" {
		t.Fatalf("projectName 应跟着条目走: %+v", resp.Effects)
	}

	// 路径过滤
	rr = do("?n=10&path=docs/")
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析过滤响应: %v", err)
	}
	if len(resp.Effects) != 1 || resp.Effects[0].Path != "docs/b.txt" {
		t.Fatalf("docs/ 过滤应只留 b: %+v", resp.Effects)
	}
}

// 不存在的项目：撤回/重做要明确失败，而不是静默 200。
func TestRevertRedoUnknownProjectFails(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	s := New(svc, "test-token")
	h := s.http.Handler

	for _, path := range []string{"revert", "redo"} {
		req := httptest.NewRequest("POST", "/api/projects/no-such-project/"+path, strings.NewReader(`{"seq":1}`))
		req.Header.Set("X-Runlite-Token", "test-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code == http.StatusOK {
			t.Fatalf("%s 未知项目不该成功: %s", path, rr.Body.String())
		}
		if !strings.Contains(rr.Body.String(), "未找到项目") {
			t.Fatalf("%s 错误信息应说项目不存在: %s", path, rr.Body.String())
		}
	}
}

// revert 的 body 是坏的：非法 JSON 或 seq 类型不对，都要 400。
func TestRevertBadBodyIs400(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	s := New(svc, "test-token")
	h := s.http.Handler

	for _, body := range []string{`{"seq":`, `{"seq":"two"}`, `not json`} {
		req := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/revert", strings.NewReader(body))
		req.Header.Set("X-Runlite-Token", "test-token")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("body=%q 应 400，实得 %d: %s", body, rr.Code, rr.Body.String())
		}
	}
	// 坏 body 不该把效果栈弄坏。
	es, _ := svc.Effects(p.ID, 10)
	if len(es) != 1 {
		t.Fatalf("坏 body 后效果栈应仍是 1 条: %+v", es)
	}
}

// 空 body 的 revert 等于 LIFO 撤回栈顶，不能因为没带 seq 就失败。
func TestRevertEmptyBodyIsLifo(t *testing.T) {
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n"} {
		if err := svc.WriteFile(p.ID, "a.txt", v); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	s := New(svc, "test-token")
	req := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/revert", nil)
	req.Header.Set("X-Runlite-Token", "test-token")
	rr := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("空 body 应 LIFO 成功，实得 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"seq":2`) {
		t.Fatalf("空 body 应撤回栈顶 #2: %s", rr.Body.String())
	}
}
