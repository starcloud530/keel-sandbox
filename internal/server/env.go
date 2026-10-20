package server

import (
	"errors"
	"net/http"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func (s *Server) handleGetEnv(w http.ResponseWriter, _ *http.Request) {
	view, err := s.cfg.Sandbox.Env.Get()
	if err != nil {
		writeEnvErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handlePutEnv(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Vars    map[string]string `json:"vars"`
		Secrets *[]string         `json:"secrets"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var secrets []string
	hasSecrets := body.Secrets != nil
	if hasSecrets {
		secrets = *body.Secrets
	}
	view, err := s.cfg.Sandbox.Env.Upsert(body.Vars, secrets, hasSecrets)
	if err != nil {
		writeEnvErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handlePutEnvKey(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var body struct {
		Value  *string `json:"value"`
		Secret *bool   `json:"secret"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Value == nil {
		writeErr(w, http.StatusBadRequest, "缺少字符串参数 value")
		return
	}
	secret := false
	if body.Secret != nil {
		secret = *body.Secret
	}
	res, err := s.cfg.Sandbox.Env.Set(key, *body.Value, secret)
	if err != nil {
		writeEnvErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteEnvKey(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := s.cfg.Sandbox.Env.Delete(key); err != nil {
		writeEnvErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func writeEnvErr(w http.ResponseWriter, err error) {
	var missing *sandbox.EnvNotFoundError
	if errors.As(err, &missing) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeErr(w, http.StatusBadRequest, err.Error())
}
