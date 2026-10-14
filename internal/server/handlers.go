package server

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.cfg.Sandbox.Info())
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		path = "."
	}
	shellID := r.URL.Query().Get("shellId")
	entries, err := s.cfg.Sandbox.Files.List(path, shellID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (s *Server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeErr(w, http.StatusBadRequest, "缺少参数 path")
		return
	}
	shellID := r.URL.Query().Get("shellId")
	content, err := s.cfg.Sandbox.Files.Read(path, shellID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": content})
}

func (s *Server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		ShellID string `json:"shellId"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Path == "" {
		writeErr(w, http.StatusBadRequest, "缺少字符串参数 path")
		return
	}
	if err := s.cfg.Sandbox.Files.Write(body.Path, body.Content, body.ShellID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	out := map[string]any{"ok": true}
	if body.ShellID != "" {
		out["shellId"] = body.ShellID
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleReplaceFile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path       string `json:"path"`
		OldText    string `json:"oldText"`
		NewText    string `json:"newText"`
		ReplaceAll bool   `json:"replaceAll"`
		Regex      bool   `json:"regex"`
		ShellID    string `json:"shellId"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Path == "" {
		writeErr(w, http.StatusBadRequest, "缺少字符串参数 path")
		return
	}
	res, err := s.cfg.Sandbox.Files.Replace(body.Path, body.OldText, body.NewText, sandbox.FileReplaceOptions{
		ReplaceAll: body.ReplaceAll,
		Regex:      body.Regex,
		ShellID:    body.ShellID,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	out := map[string]any{"matches": res.Matches}
	if body.ShellID != "" {
		out["shellId"] = body.ShellID
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateShell(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path          string            `json:"path"`
		Export        map[string]string `json:"export"`
		Init          string            `json:"init"`
		Cwd           string            `json:"cwd"`
		IdleTimeoutMs *int              `json:"idleTimeoutMs"`
	}
	// empty body is ok
	_ = readJSON(r, &body)
	res, err := s.cfg.Sandbox.Shells.Create(r.Context(), sandbox.ShellCreateOptions{
		Path: body.Path, Export: body.Export, Init: body.Init,
		Cwd: body.Cwd, IdleTimeoutMs: body.IdleTimeoutMs,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListShells(w http.ResponseWriter, _ *http.Request) {
	items, err := s.cfg.Sandbox.Shells.List()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCommands(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Command   string `json:"command"`
		Cwd       string `json:"cwd"`
		TimeoutMs *int   `json:"timeoutMs"`
		ShellID   string `json:"shellId"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Command == "" {
		writeErr(w, http.StatusBadRequest, "缺少字符串参数 command")
		return
	}
	res, err := s.cfg.Sandbox.Commands.Run(r.Context(), body.Command, sandbox.CommandRunOptions{
		Cwd: body.Cwd, TimeoutMs: body.TimeoutMs, ShellID: body.ShellID,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStartJob(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Command == "" {
		writeErr(w, http.StatusBadRequest, "缺少字符串参数 command")
		return
	}
	job, err := s.cfg.Sandbox.Commands.Start(r.Context(), body.Command, sandbox.CommandStartOptions{Cwd: body.Cwd})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"jobId": job.JobID})
}

func (s *Server) handleJobOutput(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, ok := s.cfg.Sandbox.Commands.GetJob(id)
	if !ok {
		writeErr(w, http.StatusBadRequest, "没有作业 "+id)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": job.ReadOutput()})
}

func (s *Server) handleKillJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, ok := s.cfg.Sandbox.Commands.GetJob(id)
	if !ok {
		writeErr(w, http.StatusBadRequest, "没有作业 "+id)
		return
	}
	job.Kill()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleKill(w http.ResponseWriter, _ *http.Request) {
	s.cfg.Sandbox.Kill()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func readJSON(r *http.Request, dst any) error {
	return readJSONLimit(r, dst, bodyLimit)
}

func readJSONLimit(r *http.Request, dst any, limit int) error {
	defer r.Body.Close()
	limited := io.LimitReader(r.Body, int64(limit)+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return err
	}
	if len(b) > limit {
		return simpleError("请求体过大")
	}
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return simpleError("请求体不是 JSON")
	}
	return nil
}

type simpleError string

func (e simpleError) Error() string { return string(e) }
