package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// EgressGatewayPrefix is the reserved local path prefix intercepted by EgressProxy for credential brokering.
const EgressGatewayPrefix = "/__keel_egress/"

var credentialNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// CredentialNotFoundError indicates a missing credential broker rule on DELETE /credentials/{name}.
type CredentialNotFoundError struct {
	Name string
}

func (e *CredentialNotFoundError) Error() string {
	return "没有出网凭证规则 " + e.Name
}

// CredentialSpec defines an out-of-sandbox outbound header injection rule.
type CredentialSpec struct {
	TargetURL         string `json:"targetUrl"`
	HeaderName        string `json:"headerName,omitempty"`
	HeaderValue       string `json:"headerValue"`
	AllowInsecureHTTP bool   `json:"allowInsecureHttp,omitempty"`
}

type storedCredential struct {
	Name              string `json:"name"`
	TargetURL         string `json:"targetUrl"`
	HeaderName        string `json:"headerName"`
	HeaderValue       string `json:"headerValue"`
	AllowInsecureHTTP bool   `json:"allowInsecureHttp,omitempty"`
}

// CredentialView is the redacted public view of a registered credential rule (never includes HeaderValue).
type CredentialView struct {
	Name        string `json:"name"`
	TargetURL   string `json:"targetUrl"`
	HeaderName  string `json:"headerName"`
	GatewayPath string `json:"gatewayPath"`
	EnvVar      string `json:"envVar"`
}

type credentialsDoc struct {
	Rules map[string]storedCredential `json:"rules"`
}

// CredentialStore persists outbound credential rules inside the host-only vault directory (mode 0600).
// Secret HeaderValue strings NEVER enter workspace files or child process environment variables.
type CredentialStore struct {
	filePath string
	mu       sync.RWMutex
}

func newCredentialStore(vaultDir string) *CredentialStore {
	return &CredentialStore{
		filePath: filepath.Join(vaultDir, "credentials.json"),
	}
}

// List returns redacted views of all configured credential broker rules sorted by name.
func (c *CredentialStore) List() ([]CredentialView, error) {
	if c == nil {
		return []CredentialView{}, nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	doc, err := c.loadLocked()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(doc.Rules))
	for name := range doc.Rules {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]CredentialView, 0, len(names))
	for _, name := range names {
		out = append(out, toCredentialView(doc.Rules[name]))
	}
	return out, nil
}

// Count returns the number of configured credential rules.
func (c *CredentialStore) Count() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	doc, err := c.loadLocked()
	if err != nil {
		return 0
	}
	return len(doc.Rules)
}

// Names returns sorted rule names (safe non-secret identifiers used to build gateway URL env vars).
func (c *CredentialStore) Names() []string {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	doc, err := c.loadLocked()
	if err != nil || len(doc.Rules) == 0 {
		return nil
	}
	names := make([]string, 0, len(doc.Rules))
	for name := range doc.Rules {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Put validates and upserts an out-of-sandbox credential rule.
func (c *CredentialStore) Put(rawName string, spec CredentialSpec) (CredentialView, error) {
	if c == nil {
		return CredentialView{}, fmt.Errorf("当前房间未启用盒外凭证库")
	}
	name, err := normalizeCredentialName(rawName)
	if err != nil {
		return CredentialView{}, err
	}
	normalizedTarget, err := validateCredentialTargetURL(spec.TargetURL, spec.AllowInsecureHTTP)
	if err != nil {
		return CredentialView{}, err
	}
	headerName, err := normalizeCredentialHeaderName(spec.HeaderName)
	if err != nil {
		return CredentialView{}, err
	}
	if strings.TrimSpace(spec.HeaderValue) == "" || strings.ContainsAny(spec.HeaderValue, "\r\n\x00") {
		return CredentialView{}, fmt.Errorf("凭证值不能为空且禁止包含控制换行符")
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	doc, err := c.loadLocked()
	if err != nil {
		return CredentialView{}, err
	}
	rec := storedCredential{
		Name:              name,
		TargetURL:         normalizedTarget,
		HeaderName:        headerName,
		HeaderValue:       spec.HeaderValue,
		AllowInsecureHTTP: spec.AllowInsecureHTTP,
	}
	doc.Rules[name] = rec
	if err := c.saveLocked(doc); err != nil {
		return CredentialView{}, err
	}
	return toCredentialView(rec), nil
}

// Delete removes a credential rule by name.
func (c *CredentialStore) Delete(rawName string) error {
	if c == nil {
		return fmt.Errorf("当前房间未启用盒外凭证库")
	}
	name, err := normalizeCredentialName(rawName)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	doc, err := c.loadLocked()
	if err != nil {
		return err
	}
	if _, ok := doc.Rules[name]; !ok {
		return &CredentialNotFoundError{Name: name}
	}
	delete(doc.Rules, name)
	return c.saveLocked(doc)
}

func (c *CredentialStore) lookup(name string) (storedCredential, bool) {
	if c == nil {
		return storedCredential{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	doc, err := c.loadLocked()
	if err != nil {
		return storedCredential{}, false
	}
	rec, ok := doc.Rules[name]
	return rec, ok
}

func (c *CredentialStore) loadLocked() (credentialsDoc, error) {
	b, err := os.ReadFile(c.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return credentialsDoc{Rules: map[string]storedCredential{}}, nil
		}
		return credentialsDoc{}, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return credentialsDoc{Rules: map[string]storedCredential{}}, nil
	}
	var doc credentialsDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return credentialsDoc{}, fmt.Errorf("凭证库存储损坏")
	}
	if doc.Rules == nil {
		doc.Rules = map[string]storedCredential{}
	}
	return doc, nil
}

func (c *CredentialStore) saveLocked(doc credentialsDoc) error {
	dir := filepath.Dir(c.filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if doc.Rules == nil {
		doc.Rules = map[string]storedCredential{}
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := c.filePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.filePath)
}

func toCredentialView(rec storedCredential) CredentialView {
	return CredentialView{
		Name:        rec.Name,
		TargetURL:   rec.TargetURL,
		HeaderName:  rec.HeaderName,
		GatewayPath: strings.TrimSuffix(EgressGatewayPrefix, "/") + "/" + rec.Name,
		EnvVar:      CredentialEnvVarName(rec.Name),
	}
}

// CredentialEnvVarName converts a rule name (e.g. "github-api") to KEEL_EGRESS_GITHUB_API_URL.
func CredentialEnvVarName(name string) string {
	upper := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	return "KEEL_EGRESS_" + upper + "_URL"
}

func normalizeCredentialName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if !credentialNameRe.MatchString(name) {
		return "", fmt.Errorf("凭证名称不合法 %q（需匹配 [a-z0-9][a-z0-9_-]{0,62}）", raw)
	}
	return name, nil
}

func normalizeCredentialHeaderName(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "Authorization", nil
	}
	for _, ch := range h {
		if ch <= ' ' || ch >= 127 || ch == ':' {
			return "", fmt.Errorf("凭证请求头名称不合法 %q", raw)
		}
	}
	canon := http.CanonicalHeaderKey(h)
	switch strings.ToLower(canon) {
	case "host", "content-length", "transfer-encoding", "connection", "upgrade", "proxy-authorization", "te", "trailer":
		return "", fmt.Errorf("禁止使用协议控制头 %s 作为凭证头", canon)
	}
	return canon, nil
}

func validateCredentialTargetURL(raw string, allowInsecureHTTP bool) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("targetUrl 不合法（需为无用户信息与查询串的基址 URL）")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(allowInsecureHTTP && scheme == "http") {
		return "", fmt.Errorf("targetUrl 必须使用 https（测试环境如需 http 请显式声明 allowInsecureHttp）")
	}
	cleanPath := path.Clean("/" + strings.TrimPrefix(u.Path, "/"))
	if cleanPath == "/" {
		cleanPath = ""
	}
	u.Scheme = scheme
	u.Host = strings.ToLower(u.Host)
	u.Path = cleanPath
	u.RawPath = ""
	return u.String(), nil
}

func isGatewayLoopbackRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if !strings.HasPrefix(r.URL.Path, EgressGatewayPrefix) {
		return false
	}
	if !r.URL.IsAbs() {
		return true
	}
	h := strings.ToLower(r.URL.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// handleCredentialGateway forwards /__keel_egress/{name}/{subpath...} to the bound upstream TargetURL,
// injecting the secret header strictly on the host side without following redirects or exposing the secret to the sandbox.
func (p *EgressProxy) handleCredentialGateway(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Credentials == nil {
		http.Error(w, "凭证代填网关未启用", http.StatusNotFound)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, EgressGatewayPrefix)
	name, subPath, _ := strings.Cut(rest, "/")
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		http.Error(w, "缺少凭证规则名称", http.StatusBadRequest)
		return
	}

	rule, ok := p.cfg.Credentials.lookup(name)
	if !ok {
		http.Error(w, "未找到出网凭证规则 "+name, http.StatusNotFound)
		return
	}

	// Reject any path traversal segment ("..") so callers cannot escape a scoped base path on TargetURL.
	for _, seg := range strings.Split(subPath, "/") {
		dec, err := url.PathUnescape(seg)
		if err != nil || dec == ".." || strings.ContainsAny(dec, "\\\x00") {
			http.Error(w, "网关子路径包含非法段", http.StatusForbidden)
			return
		}
	}

	baseURL, err := url.Parse(rule.TargetURL)
	if err != nil {
		http.Error(w, "上游目标配置错误", http.StatusInternalServerError)
		return
	}

	joinedPath := baseURL.Path
	if subPath != "" {
		joinedPath = strings.TrimSuffix(baseURL.Path, "/") + "/" + subPath
	} else if joinedPath == "" {
		joinedPath = "/"
	}

	upstreamURL := &url.URL{
		Scheme:   baseURL.Scheme,
		Host:     baseURL.Host,
		Path:     joinedPath,
		RawQuery: r.URL.RawQuery,
	}

	outReq := r.Clone(r.Context())
	outReq.URL = upstreamURL
	outReq.Host = upstreamURL.Host
	outReq.RequestURI = ""
	stripHopHeaders(outReq.Header)
	outReq.Header.Del("Authorization")
	outReq.Header.Del("Proxy-Authorization")
	outReq.Header.Set(rule.HeaderName, rule.HeaderValue)

	// http.Transport.RoundTrip NEVER follows 3xx redirects, guaranteeing the injected secret header
	// is never forwarded to a third-party Location redirect target.
	resp, err := p.httpTransport.RoundTrip(outReq)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrEgressBlocked) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}
	defer resp.Body.Close()

	stripHopHeaders(resp.Header)
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
