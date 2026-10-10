package server

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	pathEnv := os.Getenv("PATH")
	info := map[string]any{
		"name":          "keel-sandbox",
		"version":       s.cfg.Version,
		"mode":          s.cfg.Mode,
		"workspaceRoot": s.cfg.WorkspaceRoot,
		"paths": map[string]string{
			"workspace": s.cfg.WorkspaceRoot,
			"tmp":       os.TempDir(),
			"path":      pathEnv,
		},
		"pythonRuntimes": detectPythonRuntimes(),
		"runtimes":       detectRuntimes(),
		"capabilities": map[string]bool{
			"commands": true,
			"shells":   true, // create/list skeleton; full PTY TODO
			"pty":      false,
		},
	}
	writeJSON(w, http.StatusOK, info)
}

type commandRequest struct {
	Command string `json:"command"`
	Timeout string `json:"timeout,omitempty"` // e.g. "30s"
}

func (s *Server) handleCommands(w http.ResponseWriter, r *http.Request) {
	var req commandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if req.Command == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "command is required"})
		return
	}
	timeout := 60 * time.Second
	if req.Timeout != "" {
		if d, err := time.ParseDuration(req.Timeout); err == nil {
			timeout = d
		}
	}
	res, err := s.cfg.Runner.Exec(r.Context(), req.Command, timeout)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type createShellRequest struct {
	Cwd string `json:"cwd,omitempty"`
}

func (s *Server) handleCreateShell(w http.ResponseWriter, r *http.Request) {
	var req createShellRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	cwd := req.Cwd
	if cwd != "" && !filepath.IsAbs(cwd) {
		cwd = filepath.Join(s.cfg.WorkspaceRoot, cwd)
	}
	sh := s.cfg.Runner.CreateShell(cwd)
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) handleListShells(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"shells": s.cfg.Runner.ListShells(),
	})
}

func (s *Server) handleGetShell(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sh, ok := s.cfg.Runner.GetShell(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "shell not found"})
		return
	}
	writeJSON(w, http.StatusOK, sh)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func detectPythonRuntimes() []map[string]string {
	var out []map[string]string
	for _, name := range []string{"python3", "python"} {
		if p, err := exec.LookPath(name); err == nil {
			out = append(out, map[string]string{"name": name, "path": p})
		}
	}
	if out == nil {
		out = []map[string]string{}
	}
	return out
}

func detectRuntimes() map[string]any {
	runtimes := map[string]any{}
	for _, name := range []string{"node", "go", "python3", "bash"} {
		if p, err := exec.LookPath(name); err == nil {
			runtimes[name] = map[string]string{"path": p}
		}
	}
	return runtimes
}
