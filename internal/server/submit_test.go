package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func newSkillServer(t *testing.T, apiKey string, prefixes []string) (*Server, string) {
	t.Helper()
	ws := t.TempDir()
	sb, err := sandbox.Open(sandbox.CreateOptions{WorkspaceRoot: ws, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sb.Kill)
	srv := New(Config{Sandbox: sb, APIKey: apiKey, SkillAllowPrefixes: prefixes})
	return srv, ws
}

func postJSON(h http.Handler, path, apiKey, auth string, payload any) *httptest.ResponseRecorder {
	b, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSubmitAuthRequired(t *testing.T) {
	srv, _ := newSkillServer(t, "secret", nil)
	h := srv.Handler()
	payload := map[string]string{"path": "a.txt", "bytes": base64.StdEncoding.EncodeToString([]byte("abc"))}

	rec := postJSON(h, "/files/submit", "", "", payload)
	if rec.Code != http.StatusUnauthorized || !bytes.Contains(rec.Body.Bytes(), []byte("未授权")) {
		t.Fatalf("want 401: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/files/submit", "wrong", "", payload)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/files/submit", "secret", "", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("X-Api-Key: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/files/submit", "", "Bearer secret", map[string]string{
		"path": "b.txt", "bytes": base64.StdEncoding.EncodeToString([]byte("z")),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("Bearer: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSubmitPathEscape(t *testing.T) {
	srv, ws := newSkillServer(t, "", nil)
	h := srv.Handler()
	payloads := []string{"../escape.txt", "/etc/passwd", `C:\windows\a.txt`, "foo/../../x", `foo\..\x`, "skills/./a.txt"}
	for _, p := range payloads {
		rec := postJSON(h, "/files/submit", "", "", map[string]string{
			"path": p, "bytes": base64.StdEncoding.EncodeToString([]byte("no")),
		})
		if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("路径超出工作区")) {
			t.Fatalf("path %q: %d %s", p, rec.Code, rec.Body.String())
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ws), "escape.txt")); err == nil {
		t.Fatal("escape file was written")
	}
}

func TestSubmitBytesHashSkipAndSkillRun(t *testing.T) {
	srv, ws := newSkillServer(t, "secret", nil)
	h := srv.Handler()
	content := []byte("hello-skill\n")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	b64 := base64.StdEncoding.EncodeToString(content)

	rec := postJSON(h, "/files/submit", "secret", "", map[string]string{
		"path": "scripts/run.py", "bytes": b64, "hash": hash,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("submit: %d %s", rec.Code, rec.Body.String())
	}
	var first submitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.Skipped || first.Hash != hash || first.Path != "scripts/run.py" {
		t.Fatalf("response: %+v", first)
	}
	got, err := os.ReadFile(filepath.Join(ws, "scripts", "run.py"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("wrote %q", got)
	}

	// Same hash skips even if the new bytes differ.
	rec = postJSON(h, "/files/submit", "secret", "", map[string]string{
		"path": "scripts/run.py", "bytes": base64.StdEncoding.EncodeToString([]byte("nope")), "hash": hash,
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"skipped":true`)) {
		t.Fatalf("skip: %d %s", rec.Code, rec.Body.String())
	}
	got, err = os.ReadFile(filepath.Join(ws, "scripts", "run.py"))
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("skip overwrote file: %q %v", got, err)
	}

	// A changed file with the same claimed hash is rewritten.
	if err := os.WriteFile(filepath.Join(ws, "scripts", "run.py"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = postJSON(h, "/files/submit", "secret", "", map[string]string{
		"path": "scripts/run.py", "bytes": b64, "hash": hash,
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"skipped":false`)) {
		t.Fatalf("rewrite: %d %s", rec.Code, rec.Body.String())
	}
	got, err = os.ReadFile(filepath.Join(ws, "scripts", "run.py"))
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("tamper not restored: %q %v", got, err)
	}

	// Wrong hash does not write.
	rec = postJSON(h, "/files/submit", "secret", "", map[string]string{
		"path":  "scripts/bad.py",
		"bytes": b64,
		"hash":  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("哈希不符")) {
		t.Fatalf("bad hash: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(ws, "scripts", "bad.py")); !os.IsNotExist(err) {
		t.Fatalf("bad hash wrote file: %v", err)
	}

	rec = postJSON(h, "/commands/skill", "secret", "", map[string]any{
		"command": "cat scripts/run.py",
		"files":   []map[string]string{{"path": "scripts/run.py", "hash": hash}},
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("hello-skill")) {
		t.Fatalf("skill ref: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/commands/skill", "secret", "", map[string]any{
		"command": "true",
		"files":   []map[string]string{{"path": "scripts/missing.py", "hash": hash}},
	})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("文件未提交")) {
		t.Fatalf("missing: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/commands/skill", "secret", "", map[string]any{
		"command": "true",
		"files": []map[string]string{{
			"path": "scripts/run.py",
			"hash": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		}},
	})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("哈希不符")) {
		t.Fatalf("skill hash: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSubmitBadURL(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "payload.txt")
	if err := os.WriteFile(local, []byte("local"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, _ := newSkillServer(t, "", []string{dir, "https://cdn.example/skills/"})
	h := srv.Handler()

	cases := []struct {
		url  string
		want string
	}{
		{url: "https://evil.example/skills/a.py", want: "地址不在白名单"},
		{url: "https://cdn.example.evil/skills/a.py", want: "地址不在白名单"},
		{url: "https://cdn.example/skills-evil/a.py", want: "地址不在白名单"},
		{url: "https://cdn.example/skills/../secret", want: "地址不在白名单"},
		{url: "https://user@cdn.example/skills/a.py", want: "地址不在白名单"},
		{url: "http://cdn.example/skills/a.py", want: "地址不在白名单"},
		{url: "file://" + local, want: "拒绝本地路径"},
		{url: local, want: "拒绝本地路径"},
	}
	for _, tc := range cases {
		rec := postJSON(h, "/files/submit", "", "", map[string]string{
			"path": "a.py", "url": tc.url,
		})
		if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte(tc.want)) {
			t.Fatalf("url %q want %s: %d %s", tc.url, tc.want, rec.Code, rec.Body.String())
		}
	}

	// Legacy command payload can still read an allowlisted local path.
	sum := sha256.Sum256([]byte("local"))
	rec := postJSON(h, "/commands/skill", "", "", map[string]any{
		"command": "cat skills/payload.txt",
		"files": []map[string]string{{
			"path": "skills/payload.txt",
			"url":  local,
			"hash": hex.EncodeToString(sum[:]),
		}},
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("local")) {
		t.Fatalf("legacy local url: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSubmitURLFetchHeadersAndRedirect(t *testing.T) {
	var hits int32
	var secretHits int32
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&secretHits, 1)
		_, _ = w.Write([]byte("secret"))
	}))
	defer secret.Close()

	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch r.URL.Path {
		case "/redir":
			http.Redirect(w, r, secret.URL+"/x", http.StatusFound)
		case "/need-auth":
			if r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			if r.Header.Get("X-Amz-Security-Token") != "aws" {
				http.Error(w, "no amz", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte("from-url"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer front.Close()

	srv, ws := newSkillServer(t, "", []string{front.URL + "/"})
	h := srv.Handler()

	rec := postJSON(h, "/files/submit", "", "", map[string]any{
		"path": "out.txt",
		"url":  front.URL + "/need-auth",
		"headers": map[string]string{
			"Authorization":        "Bearer tok",
			"x-amz-security-token": "aws",
		},
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"skipped":false`)) {
		t.Fatalf("fetch: %d %s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(ws, "out.txt"))
	if err != nil || string(got) != "from-url" {
		t.Fatalf("body %q %v", got, err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("hits %d", hits)
	}

	var fetched submitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &fetched); err != nil {
		t.Fatal(err)
	}
	rec = postJSON(h, "/files/submit", "", "", map[string]any{
		"path": "out.txt",
		"url":  front.URL + "/need-auth",
		"hash": fetched.Hash,
		"headers": map[string]string{
			"Authorization": "Bearer tok",
		},
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"skipped":true`)) {
		t.Fatalf("url skip: %d %s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("skip fetched again: %d", hits)
	}

	rec = postJSON(h, "/files/submit", "", "", map[string]any{
		"path":    "nope.txt",
		"url":     front.URL + "/need-auth",
		"headers": map[string]string{"X-Evil": "1"},
	})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("请求头不在白名单")) {
		t.Fatalf("header: %d %s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("bad header fetched: %d", hits)
	}

	rec = postJSON(h, "/files/submit", "", "", map[string]string{
		"path": "redir.txt", "url": front.URL + "/redir",
	})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("拉取失败 302")) {
		t.Fatalf("redirect: %d %s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&secretHits) != 0 {
		t.Fatalf("followed redirect: %d", secretHits)
	}
}

func TestSkillLegacyHTTPURL(t *testing.T) {
	body := []byte("via-http")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/skills/a.txt" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer ts.Close()

	srv, _ := newSkillServer(t, "", []string{ts.URL + "/skills/"})
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	rec := postJSON(srv.Handler(), "/commands/skill", "", "", map[string]any{
		"command": "cat skills/a.txt",
		"files": []map[string]string{{
			"path": "skills/a.txt",
			"url":  ts.URL + "/skills/a.txt?X-Amz-Signature=1",
			"hash": hash,
		}},
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), body) {
		t.Fatalf("legacy http: %d %s", rec.Code, rec.Body.String())
	}

	// Same hash already on disk: do not fetch again (URL would 404).
	rec = postJSON(srv.Handler(), "/commands/skill", "", "", map[string]any{
		"command": "cat skills/a.txt",
		"files": []map[string]string{{
			"path": "skills/a.txt",
			"url":  ts.URL + "/missing",
			"hash": hash,
		}},
	})
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), body) {
		t.Fatalf("legacy skip: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSubmitMutualExclusionAndSize(t *testing.T) {
	srv, _ := newSkillServer(t, "", []string{"https://cdn.example/skills/"})
	srv.skillFileLimit = 4
	h := srv.Handler()

	both := map[string]any{
		"path":  "a.txt",
		"bytes": base64.StdEncoding.EncodeToString([]byte("ab")),
		"url":   "https://cdn.example/skills/a.txt",
	}
	rec := postJSON(h, "/files/submit", "", "", both)
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("互斥")) {
		t.Fatalf("both: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/files/submit", "", "", map[string]string{"path": "a.txt"})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("缺少 bytes 或 url")) {
		t.Fatalf("neither: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/files/submit", "", "", map[string]string{
		"path": "a.txt", "bytes": base64.StdEncoding.EncodeToString([]byte("12345")),
	})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("文件过大")) {
		t.Fatalf("size: %d %s", rec.Code, rec.Body.String())
	}

	rec = postJSON(h, "/files/submit", "", "", map[string]any{
		"path":    "a.txt",
		"bytes":   base64.StdEncoding.EncodeToString([]byte("ok")),
		"headers": map[string]string{"Authorization": "Bearer x"},
	})
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("headers 仅用于 url")) {
		t.Fatalf("headers on bytes: %d %s", rec.Code, rec.Body.String())
	}
}

func TestURLAllowlistPrefixes(t *testing.T) {
	allow := []string{
		"https://cdn.example/skills",
		"http://127.0.0.1:9/artifacts/",
	}
	ok := []string{
		"https://cdn.example/skills",
		"https://cdn.example/skills/a.py?X-Amz-Signature=abc",
		"https://cdn.example:443/skills/a.py",
		"http://127.0.0.1:9/artifacts/pkg.tgz",
	}
	for _, raw := range ok {
		if err := urlAllowed(raw, allow); err != nil {
			t.Fatalf("allow %s: %v", raw, err)
		}
	}
	bad := []string{
		"https://cdn.example/skills-evil/a.py",
		"https://cdn.example.evil/skills/a.py",
		"https://cdn.example/skills/../../etc/passwd",
		"https://cdn.example/skills/%2e%2e/secret",
		"https://user:pw@cdn.example/skills/a.py",
		"http://cdn.example/skills/a.py",
		"http://127.0.0.1:10/artifacts/a",
		"file:///tmp/a",
	}
	for _, raw := range bad {
		if err := urlAllowed(raw, allow); err == nil {
			t.Fatalf("expected reject %s", raw)
		}
	}
}
