package server

import (
	"errors"
	"net/http"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func (s *Server) handleListCredentials(w http.ResponseWriter, r *http.Request) {
	items, err := s.roomOf(r).Credentials.List()
	if err != nil {
		writeCredErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"credentials": items})
}

func (s *Server) handlePutCredential(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body sandbox.CredentialSpec
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	view, err := s.roomOf(r).Credentials.Put(name, body)
	if err != nil {
		writeCredErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeleteCredential(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.roomOf(r).Credentials.Delete(name); err != nil {
		writeCredErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func writeCredErr(w http.ResponseWriter, err error) {
	var missing *sandbox.CredentialNotFoundError
	if errors.As(err, &missing) {
		writeCodeErr(w, http.StatusNotFound, "credential_not_found", err.Error())
		return
	}
	writeCodeErr(w, http.StatusBadRequest, "invalid_credential", err.Error())
}
