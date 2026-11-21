package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"runlite/internal/config"
	"runlite/internal/service"
)

// newArchiveServer 起一个带真实服务层的测试 server。
func newArchiveServer(t *testing.T) (*httptest.Server, *service.Service) {
	t.Helper()
	svc, err := service.New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	s := New(svc, "test-token")
	srv := httptest.NewServer(s.http.Handler)
	t.Cleanup(srv.Close)
	return srv, svc
}

func postArchive(t *testing.T, srv *httptest.Server, project string, body []byte, replace bool) *httptest.ResponseRecorder {
	t.Helper()
	url := srv.URL + "/api/projects/" + project + "/effects/import"
	if replace {
		url += "?replace=1"
	}
	req := httptest.NewRequest("POST", url, bytes.NewReader(body))
	req.Header.Set("X-Runlite-Token", "test-token")
	req.Header.Set("Content-Type", "application/zip")
	rr := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(rr, req)
	return rr
}

// TestImportArchiveContract 钉住导入端点的 HTTP 契约：
//   - 目标已有效果 → 409 + TARGET_NOT_EMPTY（不是 400，也不是 200）；
//   - 归档损坏 → 400 + ARCHIVE_INVALID；
//   - 空 body → 400；
//   - 正常导入 → 200 + 报告。
func TestImportArchiveContract(t *testing.T) {
	srv, svc := newArchiveServer(t)

	// 造一个可导入的归档
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Name: "src", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "x"); err != nil {
		t.Fatalf("write: %v", err)
	}
	data, err := svc.ExportEffects(p.ID, "test")
	if err != nil {
		t.Fatalf("ExportEffects: %v", err)
	}

	// 目标项目（空栈）→ 200
	target, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Name: "dst", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add dst: %v", err)
	}
	rr := postArchive(t, srv, target.ID, data, false)
	if rr.Code != http.StatusOK {
		t.Fatalf("空目标导入应 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// 再导一次到同一目标 → 409 + TARGET_NOT_EMPTY
	rr = postArchive(t, srv, target.ID, data, false)
	if rr.Code != http.StatusConflict {
		t.Fatalf("非空目标应 409, got %d: %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析 409: %v", err)
	}
	if body.Code != CodeTargetNotEmpty {
		t.Fatalf("机器码 = %q, want %q", body.Code, CodeTargetNotEmpty)
	}
	if !strings.Contains(body.Error, "--replace") {
		t.Fatalf("错误应提示 --replace: %q", body.Error)
	}

	// replace=1 → 200
	rr = postArchive(t, srv, target.ID, data, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("replace 导入应 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// 损坏的归档 → 400 + ARCHIVE_INVALID
	rr = postArchive(t, srv, target.ID, []byte("not a zip at all"), true)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("坏归档应 400, got %d: %s", rr.Code, rr.Body.String())
	}
	body = struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}{}
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if body.Code != CodeArchiveInvalid {
		t.Fatalf("机器码 = %q, want %q", body.Code, CodeArchiveInvalid)
	}

	// 空 body → 400
	rr = postArchive(t, srv, target.ID, nil, true)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("空 body 应 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestExportEffectsEndpoint 导出端点返回 zip 字节与正确的 content-type。
func TestExportEffectsEndpoint(t *testing.T) {
	srv, svc := newArchiveServer(t)
	p, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Name: "exp", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "x"); err != nil {
		t.Fatalf("write: %v", err)
	}
	req := httptest.NewRequest("GET", srv.URL+"/api/projects/"+p.ID+"/effects/export", nil)
	req.Header.Set("X-Runlite-Token", "test-token")
	rr := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("导出应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	if !strings.Contains(rr.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("应是附件下载: %q", rr.Header().Get("Content-Disposition"))
	}
	if rr.Body.Len() == 0 {
		t.Fatal("导出内容为空")
	}
	// 必须是合法 zip
	if rr.Body.Bytes()[0] != 'P' || rr.Body.Bytes()[1] != 'K' {
		t.Fatalf("导出内容不是 zip: %q", rr.Body.Bytes()[:4])
	}
}
