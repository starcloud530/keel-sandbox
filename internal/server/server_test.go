package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func TestHTTPParity(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.Open(sandbox.CreateOptions{
		WorkspaceRoot: dir,
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	sb.Version = "test"
	sb.Runtime = "local"

	srv := New(Config{Sandbox: sb, APIKey: "secret"})
	h := srv.Handler()

	// unauthorized
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/info", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 got %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/info", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("info: %d %s", rec.Code, rec.Body.String())
	}
	var info map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info["mode"] != "workspace-write" {
		t.Fatalf("info mode: %v", info["mode"])
	}
	if _, ok := info["pythonRuntimes"]; !ok {
		t.Fatal("missing pythonRuntimes")
	}

	// write + read
	body, _ := json.Marshal(map[string]string{"path": "a.txt", "content": "abc"})
	req = httptest.NewRequest(http.MethodPut, "/files/content", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("write: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/files/content?path=a.txt", nil)
	req.Header.Set("X-Api-Key", "secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte(`"content":"abc"`)) {
		t.Fatalf("read: %s", rec.Body.String())
	}

	// commands
	body, _ = json.Marshal(map[string]string{"command": "echo ok"})
	req = httptest.NewRequest(http.MethodPost, "/commands", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("commands: %d %s", rec.Code, rec.Body.String())
	}

	// shells
	body, _ = json.Marshal(map[string]any{"idleTimeoutMs": 0, "init": "true"})
	req = httptest.NewRequest(http.MethodPost, "/shells", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("shells create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	shellID, _ := created["shellId"].(string)
	if shellID == "" {
		t.Fatalf("no shellId: %s", rec.Body.String())
	}

	body, _ = json.Marshal(map[string]string{"command": "echo from-shell", "shellId": shellID})
	req = httptest.NewRequest(http.MethodPost, "/commands", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("shell run: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/shells", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("list shells: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Bytes()[0] != '[' {
		t.Fatalf("list should be array: %s", rec.Body.String())
	}

	// healthz no auth
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("healthz %d", rec.Code)
	}
}
