package api

// JDWP 调试的 HTTP 面与客户端。daemon 持有连接，CLI/GUI/MCP 都只是观察者。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"runlite/internal/jdwp"
	"runlite/internal/service"
)

func (s *Server) debugAttach(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Port int    `json:"port"`
		Host string `json:"host,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	st, err := s.svc.DebugAttach(r.PathValue("key"), req.Port, req.Host)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) debugStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.DebugStatus(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) debugBreak(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
		Line int    `json:"line"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	st, err := s.svc.DebugBreak(r.PathValue("key"), req.Path, req.Line)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) debugClearBreakpoints(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.DebugClearBreakpoints(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) debugResume(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.DebugResume(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) debugStep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string `json:"kind"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	st, err := s.svc.DebugStep(r.PathValue("key"), req.Kind)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) debugStack(w http.ResponseWriter, r *http.Request) {
	frames, err := s.svc.DebugStack(r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"frames": frames})
}

func (s *Server) debugLocals(w http.ResponseWriter, r *http.Request) {
	frame, _ := strconv.Atoi(r.URL.Query().Get("frame"))
	vars, err := s.svc.DebugLocals(r.PathValue("key"), frame)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"variables": vars})
}

func (s *Server) debugWait(w http.ResponseWriter, r *http.Request) {
	secs, _ := strconv.Atoi(r.URL.Query().Get("timeout"))
	st, err := s.svc.DebugWait(r.PathValue("key"), time.Duration(secs)*time.Second)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) debugDetach(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DebugDetach(r.PathValue("key")); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"detached": true})
}

// ---- Client ----

func (c *Client) DebugAttach(key string, port int, host string) (*service.DebugStatus, error) {
	var out service.DebugStatus
	body := map[string]any{"port": port, "host": host}
	if err := c.Do(http.MethodPost, projectPath(key, "/debug/attach"), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DebugStatus(key string) (*service.DebugStatus, error) {
	var out service.DebugStatus
	if err := c.Do(http.MethodGet, projectPath(key, "/debug/status"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DebugBreak(key, path string, line int) (*service.DebugStatus, error) {
	var out service.DebugStatus
	body := map[string]any{"path": path, "line": line}
	if err := c.Do(http.MethodPost, projectPath(key, "/debug/break"), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DebugClearBreakpoints(key string) (*service.DebugStatus, error) {
	var out service.DebugStatus
	if err := c.Do(http.MethodPost, projectPath(key, "/debug/breakpoints/clear"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DebugResume(key string) (*service.DebugStatus, error) {
	var out service.DebugStatus
	if err := c.Do(http.MethodPost, projectPath(key, "/debug/resume"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DebugStep(key, kind string) (*service.DebugStatus, error) {
	var out service.DebugStatus
	if err := c.Do(http.MethodPost, projectPath(key, "/debug/step"), map[string]string{"kind": kind}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DebugStack(key string) ([]jdwp.Frame, error) {
	var out struct {
		Frames []jdwp.Frame `json:"frames"`
	}
	if err := c.Do(http.MethodGet, projectPath(key, "/debug/stack"), nil, &out); err != nil {
		return nil, err
	}
	return out.Frames, nil
}

func (c *Client) DebugLocals(key string, frame int) ([]jdwp.Variable, error) {
	var out struct {
		Variables []jdwp.Variable `json:"variables"`
	}
	p := projectPath(key, "/debug/locals") + "?frame=" + strconv.Itoa(frame)
	if err := c.Do(http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	return out.Variables, nil
}

func (c *Client) DebugWait(key string, timeout time.Duration) (*service.DebugStatus, error) {
	var out service.DebugStatus
	secs := int(timeout / time.Second)
	if secs <= 0 {
		secs = 30
	}
	p := projectPath(key, "/debug/wait") + "?timeout=" + strconv.Itoa(secs) + "&_=" + url.QueryEscape(time.Now().Format("150405.000"))
	if err := c.Do(http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DebugDetach(key string) error {
	return c.Do(http.MethodPost, projectPath(key, "/debug/detach"), nil, nil)
}
