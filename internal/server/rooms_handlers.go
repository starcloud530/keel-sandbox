package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

type roomContextKey struct{}

func (s *Server) roomOf(r *http.Request) *sandbox.Sandbox {
	if r != nil {
		if sb, ok := r.Context().Value(roomContextKey{}).(*sandbox.Sandbox); ok && sb != nil {
			return sb
		}
	}
	return s.cfg.Sandbox
}

func (s *Server) registerRoomRoutes() {
	s.mux.HandleFunc("POST /rooms", s.withAuth(s.handleAllocateRoom))
	s.mux.HandleFunc("GET /rooms/{token}", s.withAuth(s.handleGetRoom))
	s.mux.HandleFunc("POST /rooms/{token}/renew", s.withAuth(s.handleRenewRoom))
	s.mux.HandleFunc("DELETE /rooms/{token}", s.withAuth(s.handleReleaseRoom))

	s.mux.HandleFunc("POST /rooms/{token}/exec", s.withAuth(s.handleRoomExec))
	s.mux.HandleFunc("GET /rooms/{token}/exec/{execId}", s.withAuth(s.handleGetRoomExec))
	s.mux.HandleFunc("POST /rooms/{token}/exec/{execId}/cancel", s.withAuth(s.handleCancelRoomExec))

	// Isomorphic per-room sandbox tool routes: upstream Keel/AgentOS clients can pass
	// http://host:8787/rooms/{leaseToken} as baseURL with zero client code changes.
	s.mux.HandleFunc("GET /rooms/{token}/info", s.withAuth(s.withRoom(s.handleInfo)))
	s.mux.HandleFunc("GET /rooms/{token}/files", s.withAuth(s.withRoom(s.handleListFiles)))
	s.mux.HandleFunc("GET /rooms/{token}/files/content", s.withAuth(s.withRoom(s.handleReadFile)))
	s.mux.HandleFunc("PUT /rooms/{token}/files/content", s.withAuth(s.withRoom(s.handleWriteFile)))
	s.mux.HandleFunc("POST /rooms/{token}/files/submit", s.withAuth(s.withRoom(s.handleSubmitFile)))
	s.mux.HandleFunc("POST /rooms/{token}/files/replace", s.withAuth(s.withRoom(s.handleReplaceFile)))
	s.mux.HandleFunc("POST /rooms/{token}/shells", s.withAuth(s.withRoom(s.handleCreateShell)))
	s.mux.HandleFunc("GET /rooms/{token}/shells", s.withAuth(s.withRoom(s.handleListShells)))
	s.mux.HandleFunc("GET /rooms/{token}/env", s.withAuth(s.withRoom(s.handleGetEnv)))
	s.mux.HandleFunc("PUT /rooms/{token}/env", s.withAuth(s.withRoom(s.handlePutEnv)))
	s.mux.HandleFunc("PUT /rooms/{token}/env/{key}", s.withAuth(s.withRoom(s.handlePutEnvKey)))
	s.mux.HandleFunc("DELETE /rooms/{token}/env/{key}", s.withAuth(s.withRoom(s.handleDeleteEnvKey)))
	s.mux.HandleFunc("GET /rooms/{token}/credentials", s.withAuth(s.withRoom(s.handleListCredentials)))
	s.mux.HandleFunc("PUT /rooms/{token}/credentials/{name}", s.withAuth(s.withRoom(s.handlePutCredential)))
	s.mux.HandleFunc("DELETE /rooms/{token}/credentials/{name}", s.withAuth(s.withRoom(s.handleDeleteCredential)))
	s.mux.HandleFunc("POST /rooms/{token}/commands", s.withAuth(s.withRoom(s.handleCommands)))
	s.mux.HandleFunc("POST /rooms/{token}/commands/skill", s.withAuth(s.withRoom(s.handleSkill)))
	s.mux.HandleFunc("POST /rooms/{token}/commands/jobs", s.withAuth(s.withRoom(s.handleStartJob)))
	s.mux.HandleFunc("GET /rooms/{token}/commands/jobs/{id}/output", s.withAuth(s.withRoom(s.handleJobOutput)))
	s.mux.HandleFunc("DELETE /rooms/{token}/commands/jobs/{id}", s.withAuth(s.withRoom(s.handleKillJob)))
	s.mux.HandleFunc("POST /rooms/{token}/kill", s.withAuth(s.handleReleaseRoom))
}

func (s *Server) requireRooms(w http.ResponseWriter) *sandbox.RoomManager {
	if s.cfg.Rooms == nil {
		writeCodeErr(w, http.StatusNotImplemented, "rooms_disabled", "当前服务实例未启用多租户房间池")
		return nil
	}
	return s.cfg.Rooms
}

func (s *Server) withRoom(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mgr := s.requireRooms(w)
		if mgr == nil {
			return
		}
		token := r.PathValue("token")
		sb, mergedCtx, release, err := mgr.AcquireSandbox(r.Context(), token)
		if err != nil {
			writeRoomOrBusyErr(w, err, http.StatusBadRequest)
			return
		}
		defer release()

		ctx := context.WithValue(mergedCtx, roomContextKey{}, sb)
		next(w, r.WithContext(ctx))
	}
}

func callerOwner(r *http.Request, bodyOwner string) string {
	if v := strings.TrimSpace(bodyOwner); v != "" {
		return v
	}
	return strings.TrimSpace(r.Header.Get("X-Keel-Owner"))
}

func (s *Server) handleAllocateRoom(w http.ResponseWriter, r *http.Request) {
	mgr := s.requireRooms(w)
	if mgr == nil {
		return
	}
	var body sandbox.AllocateRoomOptions
	if err := readJSON(r, &body); err != nil {
		writeCodeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	body.Owner = callerOwner(r, body.Owner)
	if strings.TrimSpace(body.IdempotencyKey) == "" {
		body.IdempotencyKey = strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
	}
	view, err := mgr.Allocate(body)
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleGetRoom(w http.ResponseWriter, r *http.Request) {
	mgr := s.requireRooms(w)
	if mgr == nil {
		return
	}
	view, err := mgr.Query(r.PathValue("token"))
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleRenewRoom(w http.ResponseWriter, r *http.Request) {
	mgr := s.requireRooms(w)
	if mgr == nil {
		return
	}
	var body struct {
		TTLMs *int64 `json:"ttlMs"`
		Owner string `json:"owner"`
	}
	if err := readJSON(r, &body); err != nil {
		writeCodeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	view, err := mgr.Renew(r.PathValue("token"), body.TTLMs, callerOwner(r, body.Owner))
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleReleaseRoom(w http.ResponseWriter, r *http.Request) {
	mgr := s.requireRooms(w)
	if mgr == nil {
		return
	}
	var body struct {
		Owner string `json:"owner"`
	}
	_ = readJSON(r, &body)
	view, err := mgr.Release(r.PathValue("token"), callerOwner(r, body.Owner))
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleRoomExec(w http.ResponseWriter, r *http.Request) {
	mgr := s.requireRooms(w)
	if mgr == nil {
		return
	}
	var body sandbox.RoomExecRequest
	if err := readJSON(r, &body); err != nil {
		writeCodeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(body.IdempotencyKey) == "" {
		body.IdempotencyKey = strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
	}
	snap, err := mgr.Exec(r.Context(), r.PathValue("token"), body)
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
		return
	}
	status := http.StatusOK
	if body.Async && snap.Status == sandbox.ExecStatusRunning {
		status = http.StatusAccepted
	}
	writeJSON(w, status, snap)
}

func (s *Server) handleGetRoomExec(w http.ResponseWriter, r *http.Request) {
	mgr := s.requireRooms(w)
	if mgr == nil {
		return
	}
	snap, err := mgr.GetExec(r.PathValue("token"), r.PathValue("execId"))
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleCancelRoomExec(w http.ResponseWriter, r *http.Request) {
	mgr := s.requireRooms(w)
	if mgr == nil {
		return
	}
	snap, err := mgr.CancelExec(r.PathValue("token"), r.PathValue("execId"))
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func writeCodeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{
		"error": msg,
		"code":  code,
	})
}

func writeRoomOrBusyErr(w http.ResponseWriter, err error, fallbackStatus int) {
	var roomErr *sandbox.RoomError
	if errors.As(err, &roomErr) {
		writeCodeErr(w, roomErr.HTTPStatus, roomErr.Code, roomErr.Message)
		return
	}
	var busyErr *sandbox.BusyError
	if errors.As(err, &busyErr) {
		writeCodeErr(w, http.StatusTooManyRequests, busyErr.Code, busyErr.Message)
		return
	}
	writeErr(w, fallbackStatus, err.Error())
}
