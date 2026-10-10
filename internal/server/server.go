package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/starcloud530/keel-sandbox/internal/local"
)

// Config for the HTTP sandbox server.
type Config struct {
	Mode          string
	WorkspaceRoot string
	Addr          string
	APIKey        string
	Version       string
	Runner        *local.Runner
}

// Server is the Keel-compatible sandbox HTTP API.
type Server struct {
	cfg Config
	mux *http.ServeMux
}

func New(cfg Config) *Server {
	s := &Server{cfg: cfg, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /info", s.withAuth(s.handleInfo))
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("POST /commands", s.withAuth(s.handleCommands))
	s.mux.HandleFunc("POST /shells", s.withAuth(s.handleCreateShell))
	s.mux.HandleFunc("GET /shells", s.withAuth(s.handleListShells))
	s.mux.HandleFunc("GET /shells/{id}", s.withAuth(s.handleGetShell))
}

func (s *Server) ListenAndServe() error {
	srv := &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return srv.ListenAndServe()
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.APIKey == "" {
			next(w, r)
			return
		}
		key := r.Header.Get("X-Api-Key")
		if key == "" {
			auth := r.Header.Get("Authorization")
			if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
				key = strings.TrimSpace(auth[7:])
			}
		}
		if key != s.cfg.APIKey {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
