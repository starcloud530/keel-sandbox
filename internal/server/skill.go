package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

const skillFileLimit = 32 * 1024 * 1024

type skillFile struct {
	Path string
	URL  string
	Hash string
}

func (s *Server) handleSkill(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Command string `json:"command"`
		Files   []struct {
			Path string `json:"path"`
			URL  string `json:"url"`
			Hash string `json:"hash"`
		} `json:"files"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Command == "" {
		writeErr(w, http.StatusBadRequest, "缺少字符串参数 command")
		return
	}
	files, err := parseSkillFiles(body.Files)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.runSkill(r.Context(), body.Command, files)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stdout":   res.Stdout,
		"stderr":   res.Stderr,
		"exitCode": res.ExitCode,
	})
}

func parseSkillFiles(raw []struct {
	Path string `json:"path"`
	URL  string `json:"url"`
	Hash string `json:"hash"`
}) ([]skillFile, error) {
	if raw == nil {
		return nil, nil
	}
	out := make([]skillFile, 0, len(raw))
	for _, item := range raw {
		if item.Path == "" {
			return nil, simpleError("缺少字符串参数 path")
		}
		if item.URL == "" {
			return nil, simpleError("缺少字符串参数 url")
		}
		if item.Hash == "" {
			return nil, simpleError("缺少字符串参数 hash")
		}
		rel, err := safeRelative(item.Path)
		if err != nil {
			return nil, err
		}
		out = append(out, skillFile{Path: rel, URL: item.URL, Hash: item.Hash})
	}
	return out, nil
}

func (s *Server) runSkill(ctx context.Context, command string, files []skillFile) (sandbox.CommandResult, error) {
	for _, file := range files {
		s.placedMu.Lock()
		prev, ok := s.placed[file.Path]
		s.placedMu.Unlock()
		if ok && prev == file.Hash {
			continue
		}
		bytes, err := s.loadAllowed(ctx, file.URL)
		if err != nil {
			return sandbox.CommandResult{}, err
		}
		sum := sha256.Sum256(bytes)
		actual := hex.EncodeToString(sum[:])
		if actual != file.Hash {
			return sandbox.CommandResult{}, fmt.Errorf("哈希不符 %s", file.Path)
		}
		if err := s.cfg.Sandbox.Files.WriteBytes(file.Path, bytes, ""); err != nil {
			return sandbox.CommandResult{}, err
		}
		s.placedMu.Lock()
		s.placed[file.Path] = file.Hash
		s.placedMu.Unlock()
	}
	return s.cfg.Sandbox.Commands.Run(ctx, command, sandbox.CommandRunOptions{})
}

func (s *Server) loadAllowed(ctx context.Context, url string) ([]byte, error) {
	allow := s.cfg.SkillAllowPrefixes
	if len(allow) == 0 {
		return nil, simpleError("没有配置白名单")
	}
	lower := strings.ToLower(url)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		bare := url
		if i := strings.IndexByte(url, '?'); i >= 0 {
			bare = url[:i]
		}
		ok := false
		for _, prefix := range allow {
			if strings.HasPrefix(bare, prefix) {
				ok = true
				break
			}
		}
		if !ok {
			return nil, fmt.Errorf("地址不在白名单 %s", url)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		client := s.cfg.HTTPClient
		if client == nil {
			client = &http.Client{
				Timeout: 60 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("拉取失败: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("拉取失败 %d", resp.StatusCode)
		}
		limited := io.LimitReader(resp.Body, skillFileLimit+1)
		b, err := io.ReadAll(limited)
		if err != nil {
			return nil, err
		}
		if len(b) > skillFileLimit {
			return nil, simpleError("文件过大")
		}
		return b, nil
	}
	if !allowedLocal(url, allow) {
		return nil, fmt.Errorf("地址不在白名单 %s", url)
	}
	b, err := os.ReadFile(url)
	if err != nil {
		return nil, err
	}
	if len(b) > skillFileLimit {
		return nil, simpleError("文件过大")
	}
	return b, nil
}

func allowedLocal(file string, prefixes []string) bool {
	resolved := sandbox.CanonicalPath(file)
	sep := string(os.PathSeparator)
	for _, prefix := range prefixes {
		root := sandbox.CanonicalPath(prefix)
		if resolved == root {
			return true
		}
		base := root
		if !strings.HasSuffix(base, sep) {
			base += sep
		}
		if strings.HasPrefix(resolved, base) {
			return true
		}
	}
	return false
}

func safeRelative(file string) (string, error) {
	relative := strings.TrimSpace(file)
	relative = strings.ReplaceAll(relative, `\`, `/`)
	relative = strings.TrimPrefix(relative, "./")
	if relative == "" || strings.HasPrefix(relative, "/") || isWindowsDrive(relative) {
		return "", fmt.Errorf("路径超出工作区 %s", file)
	}
	parts := strings.Split(relative, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("路径超出工作区 %s", file)
		}
	}
	return strings.Join(parts, "/"), nil
}

func isWindowsDrive(p string) bool {
	if len(p) < 2 {
		return false
	}
	c := p[0]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
		return false
	}
	return p[1] == ':'
}
