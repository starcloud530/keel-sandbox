package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func TestEnvHTTP(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.Open(sandbox.CreateOptions{WorkspaceRoot: dir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	srv := New(Config{Sandbox: sb, APIKey: "secret"})
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/env", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 got %d", rec.Code)
	}

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rdr *bytes.Reader
		if body == nil {
			rdr = bytes.NewReader(nil)
		} else {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	empty := do(http.MethodGet, "/env", nil)
	if empty.Code != 200 {
		t.Fatalf("empty get: %d %s", empty.Code, empty.Body.String())
	}
	var view envBody
	if err := json.Unmarshal(empty.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Vars) != 0 || len(view.Secrets) != 0 {
		t.Fatalf("empty: %+v", view)
	}

	put := do(http.MethodPut, "/env", map[string]any{
		"vars":    map[string]string{"FOO": "room", "BAR": "from-room"},
		"secrets": []string{},
	})
	if put.Code != 200 {
		t.Fatalf("put: %d %s", put.Code, put.Body.String())
	}

	token := "ghp_test_secret_value"
	one := do(http.MethodPut, "/env/GITHUB_TOKEN", map[string]any{"value": token, "secret": true})
	if one.Code != 200 {
		t.Fatalf("put key: %d %s", one.Code, one.Body.String())
	}
	if bytes.Contains(one.Body.Bytes(), []byte(token)) {
		t.Fatalf("secret value echoed: %s", one.Body.String())
	}
	var keyRes struct {
		Key    string `json:"key"`
		Secret bool   `json:"secret"`
	}
	if err := json.Unmarshal(one.Body.Bytes(), &keyRes); err != nil {
		t.Fatal(err)
	}
	if keyRes.Key != "GITHUB_TOKEN" || !keyRes.Secret {
		t.Fatalf("key res: %+v", keyRes)
	}

	got := do(http.MethodGet, "/env", nil)
	if bytes.Contains(got.Body.Bytes(), []byte(token)) {
		t.Fatalf("GET leaked secret: %s", got.Body.String())
	}
	if err := json.Unmarshal(got.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Vars["FOO"] != "room" || view.Vars["BAR"] != "from-room" || view.Vars["GITHUB_TOKEN"] != "***" {
		t.Fatalf("view: %+v", view)
	}
	if !containsStr(view.Secrets, "GITHUB_TOKEN") {
		t.Fatalf("secrets: %+v", view.Secrets)
	}

	infoRec := do(http.MethodGet, "/info", nil)
	var info map[string]any
	if err := json.Unmarshal(infoRec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	caps, _ := info["capabilities"].(map[string]any)
	if caps["envStore"] != true {
		t.Fatalf("capabilities: %v", info["capabilities"])
	}
	if info["envKeyCount"] != float64(3) {
		t.Fatalf("envKeyCount: %v", info["envKeyCount"])
	}

	shell := do(http.MethodPost, "/shells", map[string]any{
		"idleTimeoutMs": 0,
		"export":        map[string]string{"FOO": "shell"},
		"init":          `printf 'init:%s\n' "$BAR"`,
	})
	if shell.Code != 200 {
		t.Fatalf("shell: %d %s", shell.Code, shell.Body.String())
	}
	var created struct {
		ShellID string `json:"shellId"`
		Logs    string `json:"logs"`
	}
	if err := json.Unmarshal(shell.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains([]byte(created.Logs), []byte("init:from-room")) {
		t.Fatalf("init logs: %q", created.Logs)
	}

	run := do(http.MethodPost, "/commands", map[string]any{
		"shellId": created.ShellID,
		"command": `printf 'FOO:%s\nBAR:%s\n' "$FOO" "$BAR"`,
	})
	if run.Code != 200 || !bytes.Contains(run.Body.Bytes(), []byte("FOO:shell")) || !bytes.Contains(run.Body.Bytes(), []byte("BAR:from-room")) {
		t.Fatalf("shell run: %s", run.Body.String())
	}

	later := do(http.MethodPut, "/env", map[string]any{
		"vars": map[string]string{"LATER": "1"},
	})
	if later.Code != 200 {
		t.Fatalf("later: %d %s", later.Code, later.Body.String())
	}
	// Upsert without secrets clears the secret flag on keys being written only.
	// GITHUB_TOKEN was not in this body, so it stays secret. LATER is non-secret.
	if err := json.Unmarshal(later.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Vars["LATER"] != "1" || view.Vars["GITHUB_TOKEN"] != "***" || view.Vars["FOO"] != "room" {
		t.Fatalf("merge lost keys: %+v", view)
	}

	stale := do(http.MethodPost, "/commands", map[string]any{
		"shellId": created.ShellID,
		"command": `if [ -n "${LATER+x}" ]; then printf 'set:%s' "$LATER"; else printf unset; fi`,
	})
	if !bytes.Contains(stale.Body.Bytes(), []byte("unset")) {
		t.Fatalf("running shell saw new room env: %s", stale.Body.String())
	}

	shot := do(http.MethodPost, "/commands", map[string]any{
		"command": `printf 'FOO:%s\nLATER:%s\nTOK:%s\n' "$FOO" "$LATER" "$GITHUB_TOKEN"`,
	})
	if shot.Code != 200 || !bytes.Contains(shot.Body.Bytes(), []byte("FOO:room")) || !bytes.Contains(shot.Body.Bytes(), []byte("LATER:1")) || !bytes.Contains(shot.Body.Bytes(), []byte("TOK:"+token)) {
		t.Fatalf("one-shot: %s", shot.Body.String())
	}

	del := do(http.MethodDelete, "/env/BAR", nil)
	if del.Code != 200 {
		t.Fatalf("delete: %d %s", del.Code, del.Body.String())
	}
	missing := do(http.MethodDelete, "/env/BAR", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("delete missing: %d %s", missing.Code, missing.Body.String())
	}
	bad := do(http.MethodPut, "/env/not-a-name", map[string]any{"value": "x"})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad key: %d %s", bad.Code, bad.Body.String())
	}

	after := do(http.MethodGet, "/env", nil)
	if bytes.Contains(after.Body.Bytes(), []byte(`"BAR"`)) {
		t.Fatalf("BAR still listed: %s", after.Body.String())
	}
	gone := do(http.MethodPost, "/commands", map[string]any{
		"command": `if [ -n "${BAR+x}" ]; then printf set; else printf unset; fi`,
	})
	if !bytes.Contains(gone.Body.Bytes(), []byte("unset")) {
		t.Fatalf("deleted var still exported: %s", gone.Body.String())
	}
}

type envBody struct {
	Vars    map[string]string `json:"vars"`
	Secrets []string          `json:"secrets"`
}

func containsStr(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
