package api

// IDE 层的 HTTP 面：Spring 语义模型、补全、诊断、符号跳转、变更列表、提交图。
// 所有客户端（GUI / CLI / MCP / TUI）都走这里，保证看到的模型只有一份。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"runlite/internal/git"
	"runlite/internal/ide"
)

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
