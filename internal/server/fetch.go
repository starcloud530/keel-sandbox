package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

func (s *Server) httpClient() *http.Client {
	base := s.cfg.HTTPClient
	if base == nil {
		base = &http.Client{Timeout: 60 * time.Second}
	}
	clone := *base
	// Never follow redirects. A 3xx is returned to the caller and rejected.
	clone.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone
}

func (s *Server) readAllowedLocal(file string) ([]byte, error) {
	if !allowedLocal(file, s.cfg.SkillAllowPrefixes) {
		return nil, fmt.Errorf("地址不在白名单 %s", file)
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("地址不在白名单 %s", file)
	}
	return readLimited(f, s.maxFileBytes())
}

func readLimited(r io.Reader, limit int) ([]byte, error) {
	limited := io.LimitReader(r, int64(limit)+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, simpleError("文件过大")
	}
	return b, nil
}

// allowlistedHeaders keeps outbound fetch headers to Authorization and X-Amz-*.
func allowlistedHeaders(in map[string]string) (http.Header, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(http.Header, len(in))
	for name, value := range in {
		canon, ok := canonicalAllowedHeader(name)
		if !ok {
			return nil, fmt.Errorf("请求头不在白名单 %s", strings.TrimSpace(name))
		}
		if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n") {
			return nil, fmt.Errorf("请求头值非法 %s", canon)
		}
		out.Set(canon, value)
	}
	return out, nil
}

func canonicalAllowedHeader(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || !validHeaderToken(name) {
		return "", false
	}
	canon := http.CanonicalHeaderKey(name)
	if canon == "Authorization" || strings.HasPrefix(canon, "X-Amz-") {
		return canon, true
	}
	return "", false
}

func validHeaderToken(name string) bool {
	for _, c := range name {
		if c <= ' ' || c >= 127 || c == ':' {
			return false
		}
	}
	return true
}

// urlAllowed checks an http(s) URL against allow prefixes.
// Query and fragment are ignored. Host must match exactly (no userinfo, no
// suffix confusion). Path must stay under the prefix after rejecting "." / "..".
// http is accepted only when the matching prefix itself is http
// (loopback or another operator-configured origin). https is the preferred scheme.
func urlAllowed(raw string, prefixes []string) error {
	scheme, host, port, cleanPath, err := normalizeHTTPBase(raw)
	if err != nil {
		return fmt.Errorf("地址不在白名单 %s", raw)
	}
	for _, prefix := range prefixes {
		ps, ph, pp, ppath, err := normalizeHTTPBase(prefix)
		if err != nil {
			continue
		}
		if ps != scheme || ph != host || !portsMatch(scheme, pp, port) {
			continue
		}
		if pathWithin(cleanPath, ppath) {
			return nil
		}
	}
	return fmt.Errorf("地址不在白名单 %s", raw)
}

func normalizeHTTPBase(raw string) (scheme, host, port, cleanPath string, err error) {
	if strings.TrimSpace(raw) == "" || strings.ContainsAny(raw, " \t\r\n\\") {
		return "", "", "", "", errors.New("invalid url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", "", "", err
	}
	scheme = strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", "", "", errors.New("scheme")
	}
	if u.User != nil || u.Hostname() == "" || strings.ContainsAny(u.Host, "@%\\") {
		return "", "", "", "", errors.New("host")
	}
	cleanPath, err = cleanFetchPath(u.EscapedPath())
	if err != nil {
		return "", "", "", "", err
	}
	return scheme, strings.ToLower(u.Hostname()), u.Port(), cleanPath, nil
}

func cleanFetchPath(p string) (string, error) {
	if p == "" {
		return "/", nil
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		if seg == "" {
			if i == 0 || i == len(segs)-1 {
				continue
			}
			return "", errors.New("slash")
		}
		dec, err := url.PathUnescape(seg)
		if err != nil {
			return "", err
		}
		if dec == "." || dec == ".." || strings.ContainsAny(dec, "/\\") {
			return "", errors.New("dot")
		}
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", errors.New("dot")
	}
	return c, nil
}

func pathWithin(urlPath, prefixPath string) bool {
	if prefixPath == "/" {
		return strings.HasPrefix(urlPath, "/")
	}
	if urlPath == prefixPath {
		return true
	}
	return strings.HasPrefix(urlPath, strings.TrimSuffix(prefixPath, "/")+"/")
}

func portsMatch(scheme, prefixPort, urlPort string) bool {
	if prefixPort == urlPort {
		return true
	}
	if prefixPort == "" && isDefaultPort(scheme, urlPort) {
		return true
	}
	if urlPort == "" && isDefaultPort(scheme, prefixPort) {
		return true
	}
	return false
}

func isDefaultPort(scheme, port string) bool {
	switch scheme {
	case "http":
		return port == "80"
	case "https":
		return port == "443"
	default:
		return false
	}
}
