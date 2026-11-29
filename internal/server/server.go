package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

const bodyLimit = 1024 * 1024

// Config for HTTP server.
type Config struct {
	Addr               string
	APIKey             string
	Sandbox            *sandbox.Sandbox
	Rooms              *sandbox.RoomManager
	SkillAllowPrefixes []string
	// HTTPClient optional override for skill URL fetches (tests).
	HTTPClient *http.Client
}

// Server is the Keel-compatible sandbox HTTP API.
type Server struct {
	cfg Config
	mux *http.ServeMux
	// skillFileLimit overrides the 32MiB skill payload cap (tests only; 0 = default).
	skillFileLimit int
}

// New builds the server.
func New(cfg Config) *Server {
	s := &Server{
		cfg: cfg,
		mux: http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /info", s.withAuth(s.handleInfo))
	s.mux.HandleFunc("GET /files", s.withAuth(s.handleListFiles))
	s.mux.HandleFunc("GET /files/content", s.withAuth(s.handleReadFile))
	s.mux.HandleFunc("PUT /files/content", s.withAuth(s.handleWriteFile))
	s.mux.HandleFunc("POST /files/submit", s.withAuth(s.handleSubmitFile))
	s.mux.HandleFunc("POST /files/replace", s.withAuth(s.handleReplaceFile))
	s.mux.HandleFunc("POST /shells", s.withAuth(s.handleCreateShell))
	s.mux.HandleFunc("GET /shells", s.withAuth(s.handleListShells))
	s.mux.HandleFunc("GET /env", s.withAuth(s.handleGetEnv))
	s.mux.HandleFunc("PUT /env", s.withAuth(s.handlePutEnv))
	s.mux.HandleFunc("PUT /env/{key}", s.withAuth(s.handlePutEnvKey))
	s.mux.HandleFunc("DELETE /env/{key}", s.withAuth(s.handleDeleteEnvKey))
	s.mux.HandleFunc("GET /credentials", s.withAuth(s.handleListCredentials))
	s.mux.HandleFunc("PUT /credentials/{name}", s.withAuth(s.handlePutCredential))
	s.mux.HandleFunc("DELETE /credentials/{name}", s.withAuth(s.handleDeleteCredential))
	s.mux.HandleFunc("POST /commands", s.withAuth(s.handleCommands))
	s.mux.HandleFunc("POST /commands/skill", s.withAuth(s.handleSkill))
	s.mux.HandleFunc("POST /commands/jobs", s.withAuth(s.handleStartJob))
	s.mux.HandleFunc("GET /commands/jobs/{id}/output", s.withAuth(s.handleJobOutput))
	s.mux.HandleFunc("DELETE /commands/jobs/{id}", s.withAuth(s.handleKillJob))
	s.mux.HandleFunc("POST /kill", s.withAuth(s.handleKill))
	s.registerRoomRoutes()
}

// Handler exposes the mux for tests.
func (s *Server) Handler() http.Handler { return s.mux }

// ListenAndServe starts HTTP.
func (s *Server) ListenAndServe() error {
	srv := &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return srv.ListenAndServe()
}

// NewHTTPServer builds an *http.Server bound to Config.Addr for graceful lifecycle control.
func (s *Server) NewHTTPServer() *http.Server {
	return &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.APIKey == "" {
			next(w, r)
			return
		}
		key := strings.TrimSpace(r.Header.Get("X-Api-Key"))
		if key == "" {
			auth := r.Header.Get("Authorization")
			const p = "Bearer "
			if len(auth) >= len(p) && strings.EqualFold(auth[:len(p)], p) {
				key = strings.TrimSpace(auth[len(p):])
			}
		}
		if key != s.cfg.APIKey {
			writeErr(w, http.StatusUnauthorized, "未授权")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
