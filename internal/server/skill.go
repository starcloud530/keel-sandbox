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

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

const skillFileLimit = 32 * 1024 * 1024

// submitBodyLimit fits one base64 payload at skillFileLimit plus a JSON envelope.
const submitBodyLimit = skillFileLimit*4/3 + 1024*1024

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
	res, err := s.runSkill(r.Context(), s.roomOf(r), body.Command, files)
	if err != nil {
		writeRoomOrBusyErr(w, err, http.StatusBadRequest)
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
		if strings.TrimSpace(item.Path) == "" {
			return nil, simpleError("缺少字符串参数 path")
		}
		rel, err := safeRelative(item.Path)
		if err != nil {
			return nil, err
		}
		item.URL = strings.TrimSpace(item.URL)
		item.Hash = strings.TrimSpace(item.Hash)
		// Both absent keeps the historical error so old clients still see "url".
		if item.URL == "" && item.Hash == "" {
			return nil, simpleError("缺少字符串参数 url")
		}
		if item.URL == "" {
			sum, err := parseSHA256(item.Hash)
			if err != nil {
				return nil, err
			}
			out = append(out, skillFile{Path: rel, Hash: sum})
			continue
		}
		if item.Hash == "" {
			return nil, simpleError("缺少字符串参数 hash")
		}
		out = append(out, skillFile{Path: rel, URL: item.URL, Hash: canonHash(item.Hash)})
	}
	return out, nil
}

func (s *Server) runSkill(ctx context.Context, sb *sandbox.Sandbox, command string, files []skillFile) (sandbox.CommandResult, error) {
	for _, file := range files {
		got, present := s.diskHash(sb, file.Path)
		if present && got == file.Hash {
			continue
		}
		if file.URL == "" {
			if present {
				return sandbox.CommandResult{}, fmt.Errorf("哈希不符 %s", file.Path)
			}
			return sandbox.CommandResult{}, fmt.Errorf("文件未提交 %s", file.Path)
		}
		content, err := s.loadAllowed(ctx, file.URL, nil, false)
		if err != nil {
			return sandbox.CommandResult{}, err
		}
		if _, err := s.writeSkillFile(sb, file.Path, content, file.Hash); err != nil {
			return sandbox.CommandResult{}, err
		}
	}
	return sb.Commands.Run(ctx, command, sandbox.CommandRunOptions{})
}

func (s *Server) loadAllowed(ctx context.Context, raw string, headers http.Header, httpOnly bool) ([]byte, error) {
	if len(s.cfg.SkillAllowPrefixes) == 0 {
		return nil, simpleError("没有配置白名单")
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, simpleError("缺少字符串参数 url")
	}
	lower := strings.ToLower(raw)
	isHTTP := strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
	if !isHTTP {
		// file:// and filesystem paths are not a remote fetch. Legacy
		// /commands/skill may still read an allowlisted local path.
		if httpOnly || strings.HasPrefix(lower, "file:") {
			return nil, fmt.Errorf("拒绝本地路径 %s", raw)
		}
		if len(headers) > 0 {
			return nil, simpleError("本地路径不接受 headers")
		}
		return s.readAllowedLocal(raw)
	}
	if err := urlAllowed(raw, s.cfg.SkillAllowPrefixes); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	for key, vals := range headers {
		for _, v := range vals {
			req.Header.Add(key, v)
		}
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("拉取失败 %d", resp.StatusCode)
	}
	return readLimited(resp.Body, s.maxFileBytes())
}

func (s *Server) maxFileBytes() int {
	if s.skillFileLimit > 0 {
		return s.skillFileLimit
	}
	return skillFileLimit
}

// diskHash is the skip key: same sha256 already on disk means do not transfer again.
func (s *Server) diskHash(sb *sandbox.Sandbox, rel string) (string, bool) {
	resolved, err := sandbox.ResolveInWorkspace(sb.WorkspaceRoot, rel)
	if err != nil {
		return "", false
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", false
	}
	return hex.EncodeToString(sum.Sum(nil)), true
}

func (s *Server) sameAndPresent(sb *sandbox.Sandbox, path, hash string) bool {
	if hash == "" {
		return false
	}
	got, ok := s.diskHash(sb, path)
	return ok && got == hash
}

func (s *Server) writeSkillFile(sb *sandbox.Sandbox, rel string, content []byte, expect string) (string, error) {
	sum := sha256.Sum256(content)
	actual := hex.EncodeToString(sum[:])
	if expect != "" && canonHash(expect) != actual {
		return "", fmt.Errorf("哈希不符 %s", rel)
	}
	if err := sb.Files.WriteBytes(rel, content, ""); err != nil {
		return "", err
	}
	return actual, nil
}

func parseSHA256(h string) (string, error) {
	h = strings.ToLower(strings.TrimSpace(h))
	if len(h) != sha256.Size*2 {
		return "", simpleError("哈希格式无效")
	}
	if _, err := hex.DecodeString(h); err != nil {
		return "", simpleError("哈希格式无效")
	}
	return h, nil
}

func canonHash(h string) string {
	if parsed, err := parseSHA256(h); err == nil {
		return parsed
	}
	return strings.TrimSpace(h)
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
