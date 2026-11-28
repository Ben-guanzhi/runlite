package api

// 3-way 逐块合并的 HTTP 面与客户端。

import (
	"encoding/json"
	"net/http"
	"net/url"

	"runlite/internal/git"
)

func (s *Server) gitConflicts(w http.ResponseWriter, r *http.Request) {
	cf, err := s.svc.GitConflicts(r.PathValue("key"), r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, cf)
}

func (s *Server) gitResolveBlocks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string   `json:"path"`
		Choices []string `json:"choices"`
		Stage   *bool    `json:"stage,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	stage := true
	if req.Stage != nil {
		stage = *req.Stage
	}
	cf, err := s.svc.GitResolveBlocks(r.PathValue("key"), req.Path, req.Choices, stage)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, cf)
}

func (c *Client) GitConflicts(key, path string) (*git.ConflictFile, error) {
	var out git.ConflictFile
	p := projectPath(key, "/git/conflicts") + "?path=" + url.QueryEscape(path)
	if err := c.Do(http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitResolveBlocks(key, path string, choices []string, stage bool) (*git.ConflictFile, error) {
	var out git.ConflictFile
	body := map[string]any{"path": path, "choices": choices, "stage": stage}
	if err := c.Do(http.MethodPost, projectPath(key, "/git/resolve-blocks"), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
