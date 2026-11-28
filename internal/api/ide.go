package api

// IDE 层的 HTTP 面：Spring 语义模型、补全、诊断、符号跳转、变更列表、提交图。
// 所有客户端（GUI / CLI / MCP / TUI）都走这里，保证看到的模型只有一份。

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"runlite/internal/git"
	"runlite/internal/ide"
	"runlite/internal/service"
)

type Range struct {
	Start struct {
		Line      int
		Character int
	} `json:"start"`
	End   struct {
		Line      int
		Character int
	} `json:"end"`
}

type CodeAction struct {
	Title       string   `json:"title"`
	Kind        string   `json:"kind"`
	Description string   `json:"description,omitempty"`
	Edit        *Edit    `json:"edit,omitempty"`
	OutputName  string   `json:"outputName,omitempty"`
}

type CodeActionEdit struct {
	Changes map[string][]TextEdit `json:"changes,omitempty"`
	DocumentChanges []TextEdit `json:"documentChanges,omitempty"`
}

type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}
	

type Edit struct {
	Kind string `json:"kind"`
}

type ChangelistRequest struct {
	Action  string   `json:"action"` // create / delete / rename / assign
	Name    string   `json:"name"`
	NewName string   `json:"newName,omitempty"`
	Paths   []string `json:"paths,omitempty"`
}

func (s *Server) ideModel(w http.ResponseWriter, r *http.Request) {
	m, err := s.svc.IDEModel(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) ideCheck(w http.ResponseWriter, r *http.Request) {
	checks, err := s.svc.IDECheck(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": checks})
}

func (s *Server) ideSymbols(w http.ResponseWriter, r *http.Request) {
	locs, err := s.svc.IDESymbols(r.PathValue("key"), r.URL.Query().Get("q"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"symbols": locs})
}

func (s *Server) ideComplete(w http.ResponseWriter, r *http.Request) {
	var req ide.CompletionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	items, err := s.svc.IDEComplete(r.PathValue("key"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// ---- Java 语义（jdtls）----

func (s *Server) javaStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.JavaStatus(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func decodePosition(w http.ResponseWriter, r *http.Request) (ide.PositionRequest, bool) {
	var req ide.PositionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return req, false
	}
	return req, true
}

func (s *Server) javaDefinition(w http.ResponseWriter, r *http.Request) {
	req, ok := decodePosition(w, r)
	if !ok {
		return
	}
	locs, err := s.svc.JavaDefinition(r.PathValue("key"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"locations": locs})
}

func (s *Server) javaReferences(w http.ResponseWriter, r *http.Request) {
	req, ok := decodePosition(w, r)
	if !ok {
		return
	}
	locs, err := s.svc.JavaReferences(r.PathValue("key"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"locations": locs})
}

func (s *Server) javaHover(w http.ResponseWriter, r *http.Request) {
	req, ok := decodePosition(w, r)
	if !ok {
		return
	}
	hover, err := s.svc.JavaHover(r.PathValue("key"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, hover)
}

func (s *Server) javaComplete(w http.ResponseWriter, r *http.Request) {
	var req ide.CompletionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.svc.JavaComplete(r.PathValue("key"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) javaDiagnostics(w http.ResponseWriter, r *http.Request) {
	checks, err := s.svc.JavaDiagnostics(r.PathValue("key"), r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": checks})
}

// ---- CodeAction ----

func (s *Server) codeAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Context []struct {
			Only []string `json:"only"`
		} `json:"context"`
		Only []string `json:"only"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	uri := r.URL.Query().Get("uri")
	if uri == "" {
		writeErr(w, http.StatusBadRequest, errors.New("缺少 uri 参数"))
		return
	}
	// 从查询参数读取 range
	rangeStart := r.URL.Query().Get("range.start.line")
	rangeStartChar := r.URL.Query().Get("range.start.character")
	rangeEnd := r.URL.Query().Get("range.end.line")
	rangeEndChar := r.URL.Query().Get("range.end.character")
	var rangeObj struct {
		Start struct {
			Line      int
			Character int
		} `json:"start"`
		End   struct {
			Line      int
			Character int
		} `json:"end"`
	}
	if rangeStart != "" {
		rangeObj.Start.Line, _ = strconv.Atoi(rangeStart)
		rangeObj.Start.Character, _ = strconv.Atoi(rangeStartChar)
	}
	if rangeEnd != "" {
		rangeObj.End.Line, _ = strconv.Atoi(rangeEnd)
		rangeObj.End.Character, _ = strconv.Atoi(rangeEndChar)
	}
	codeActions, err := s.svc.CodeAction(r.PathValue("key"), uri, req.Only)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"codeActions": codeActions})
}

func (s *Server) changelists(w http.ResponseWriter, r *http.Request) {
	lists, err := s.svc.Changelists(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changelists": lists})
}

func (s *Server) changelistAction(w http.ResponseWriter, r *http.Request) {
	var req ChangelistRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	lists, err := s.svc.ChangelistAction(r.PathValue("key"), req.Action, req.Name, req.NewName, req.Paths)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changelists": lists})
}

func (s *Server) gitGraph(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	nodes, err := s.svc.GitGraph(r.PathValue("key"), limit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commits": nodes})
}

// ---- Client ----

func projectPath(key, suffix string) string {
	return "/api/projects/" + url.PathEscape(key) + suffix
}

func (c *Client) IDEModel(key string) (*ide.Model, error) {
	var out ide.Model
	if err := c.Do(http.MethodGet, projectPath(key, "/ide/model"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IDECheck(key string) ([]ide.Check, error) {
	var out struct {
		Checks []ide.Check `json:"checks"`
	}
	if err := c.Do(http.MethodGet, projectPath(key, "/ide/check"), nil, &out); err != nil {
		return nil, err
	}
	return out.Checks, nil
}

func (c *Client) IDEComplete(key string, req ide.CompletionRequest) ([]ide.CompletionItem, error) {
	var out struct {
		Items []ide.CompletionItem `json:"items"`
	}
	if err := c.Do(http.MethodPost, projectPath(key, "/ide/complete"), req, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

func (c *Client) IDESymbols(key, q string) ([]ide.Location, error) {
	var out struct {
		Symbols []ide.Location `json:"symbols"`
	}
	path := projectPath(key, "/ide/symbols") + "?q=" + url.QueryEscape(q)
	if err := c.Do(http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Symbols, nil
}

// RunTests 同步等测试跑完；失败用例仍是 nil error，报告里带结果。
func (c *Client) RunTests(key, filter string) (*service.TestOutcome, error) {
	var out service.TestOutcome
	if err := c.Do(http.MethodPost, projectPath(key, "/test"), map[string]string{"filter": filter}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) JavaStatus(key string) (*ide.JavaStatus, error) {
	var out ide.JavaStatus
	if err := c.Do(http.MethodGet, projectPath(key, "/ide/java/status"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) JavaDefinition(key string, req ide.PositionRequest) ([]ide.Location, error) {
	var out struct {
		Locations []ide.Location `json:"locations"`
	}
	if err := c.Do(http.MethodPost, projectPath(key, "/ide/definition"), req, &out); err != nil {
		return nil, err
	}
	return out.Locations, nil
}

func (c *Client) JavaReferences(key string, req ide.PositionRequest) ([]ide.Location, error) {
	var out struct {
		Locations []ide.Location `json:"locations"`
	}
	if err := c.Do(http.MethodPost, projectPath(key, "/ide/references"), req, &out); err != nil {
		return nil, err
	}
	return out.Locations, nil
}

func (c *Client) JavaComplete(key string, req ide.CompletionRequest) (*ide.CompletionResult, error) {
	var out ide.CompletionResult
	if err := c.Do(http.MethodPost, projectPath(key, "/ide/java/complete"), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) JavaHover(key string, req ide.PositionRequest) (*ide.Hover, error) {
	var out ide.Hover
	if err := c.Do(http.MethodPost, projectPath(key, "/ide/hover"), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) JavaDiagnostics(key, path string) ([]ide.Check, error) {
	var out struct {
		Checks []ide.Check `json:"checks"`
	}
	p := projectPath(key, "/ide/java/diagnostics") + "?path=" + url.QueryEscape(path)
	if err := c.Do(http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	return out.Checks, nil
}

func (c *Client) Changelists(key string) ([]ide.Changelist, error) {
	var out struct {
		Lists []ide.Changelist `json:"changelists"`
	}
	if err := c.Do(http.MethodGet, projectPath(key, "/changelists"), nil, &out); err != nil {
		return nil, err
	}
	return out.Lists, nil
}

func (c *Client) ChangelistAction(key string, req ChangelistRequest) ([]ide.Changelist, error) {
	var out struct {
		Lists []ide.Changelist `json:"changelists"`
	}
	if err := c.Do(http.MethodPost, projectPath(key, "/changelists"), req, &out); err != nil {
		return nil, err
	}
	return out.Lists, nil
}

func (c *Client) GitGraph(key string, limit int) ([]git.GraphNode, error) {
	var out struct {
		Commits []git.GraphNode `json:"commits"`
	}
	path := projectPath(key, "/git/graph") + "?limit=" + strconv.Itoa(limit)
	if err := c.Do(http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Commits, nil
}
