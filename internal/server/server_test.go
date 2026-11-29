package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == sandbox.NetnsBridgeSubcommand {
		os.Exit(sandbox.RunNetnsBridge(os.Args[2:]))
	}
	sandbox.RegisterSelfAsBridgeBin()
	os.Exit(m.Run())
}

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

func TestSkillEndpoint(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "skill-src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("hello-skill\n")
	srcFile := filepath.Join(src, "payload.txt")
	if err := os.WriteFile(srcFile, content, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])

	ws := filepath.Join(dir, "ws")
	_ = os.MkdirAll(ws, 0o755)
	sb, err := sandbox.Open(sandbox.CreateOptions{WorkspaceRoot: ws, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	srv := New(Config{
		Sandbox:            sb,
		SkillAllowPrefixes: []string{src},
	})
	h := srv.Handler()

	body, _ := json.Marshal(map[string]any{
		"command": "cat skills/payload.txt",
		"files": []map[string]string{
			{"path": "skills/payload.txt", "url": srcFile, "hash": hash},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/commands/skill", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("skill: %d %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("hello-skill")) {
		t.Fatalf("stdout missing: %s", rec.Body.String())
	}

	// hash mismatch
	body, _ = json.Marshal(map[string]any{
		"command": "true",
		"files": []map[string]string{
			{"path": "skills/bad.txt", "url": srcFile, "hash": "deadbeef"},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/commands/skill", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 || !bytes.Contains(rec.Body.Bytes(), []byte("哈希不符")) {
		t.Fatalf("want hash error: %d %s", rec.Code, rec.Body.String())
	}

	// no whitelist
	srv2 := New(Config{Sandbox: sb})
	body, _ = json.Marshal(map[string]any{
		"command": "true",
		"files": []map[string]string{
			{"path": "a.txt", "url": srcFile, "hash": hash},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/commands/skill", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv2.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 || !bytes.Contains(rec.Body.Bytes(), []byte("没有配置白名单")) {
		t.Fatalf("want whitelist error: %s", rec.Body.String())
	}
}

func TestSkillPathEscape(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.Open(sandbox.CreateOptions{WorkspaceRoot: dir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	srv := New(Config{Sandbox: sb, SkillAllowPrefixes: []string{dir}})
	body, _ := json.Marshal(map[string]any{
		"command": "true",
		"files": []map[string]string{
			{"path": "../escape.txt", "url": filepath.Join(dir, "x"), "hash": "abc"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/commands/skill", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 || !bytes.Contains(rec.Body.Bytes(), []byte("路径超出工作区")) {
		t.Fatalf("want path escape: %s", rec.Body.String())
	}
}
