package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Files API bound to a sandbox room.
type Files struct {
	mode          Mode
	paths         Paths
	workspaceRoot string
	assertAlive   func() error
	cwdOf         func(shellID string) (string, bool)
	approve       Approver
}

func newFiles(mode Mode, paths Paths, workspaceRoot string, assertAlive func() error, cwdOf func(string) (string, bool), approve Approver) *Files {
	return &Files{
		mode: mode, paths: paths, workspaceRoot: workspaceRoot,
		assertAlive: assertAlive, cwdOf: cwdOf, approve: approve,
	}
}

func (f *Files) resolvePath(path string, shellID string) (string, error) {
	if shellID != "" {
		base, ok := f.cwdOf(shellID)
		if !ok {
			return "", fmt.Errorf("没有活着的 shell %s", shellID)
		}
		if !filepath.IsAbs(path) {
			// Relative paths are resolved against the shell's live cwd (Keel parity).
			joined := filepath.Join(base, filepath.FromSlash(path))
			return ResolveSandboxPath(f.paths, f.workspaceRoot, joined)
		}
	}
	return ResolveSandboxPath(f.paths, f.workspaceRoot, path)
}

func (f *Files) resolveWritable(path string, shellID string) (string, error) {
	target := path
	if shellID != "" {
		base, ok := f.cwdOf(shellID)
		if !ok {
			return "", fmt.Errorf("没有活着的 shell %s", shellID)
		}
		if !filepath.IsAbs(path) {
			target = filepath.Join(base, filepath.FromSlash(path))
		}
	}
	return AssertCanWrite(f.mode, f.paths, f.workspaceRoot, target)
}

func (f *Files) rejectReservedVaultPath(resolved string) error {
	if f.workspaceRoot == "" {
		return nil
	}
	rel, err := filepath.Rel(f.workspaceRoot, resolved)
	if err != nil {
		return nil
	}
	slash := filepath.ToSlash(rel)
	if slash == EnvStoreFile || slash == ".agentos/credentials.json" {
		return fmt.Errorf("禁止通过工作区文件接口访问受保护的机密存储路径 %s", slash)
	}
	return nil
}

// Read file as UTF-8 text (raw bytes decoded as string).
func (f *Files) Read(path string, shellID string) (string, error) {
	if err := f.assertAlive(); err != nil {
		return "", err
	}
	resolved, err := f.resolvePath(path, shellID)
	if err != nil {
		return "", err
	}
	if err := f.rejectReservedVaultPath(resolved); err != nil {
		return "", err
	}
	b, err := os.ReadFile(resolved)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Write overwrites file contents (string / UTF-8).
func (f *Files) Write(path string, content string, shellID string) error {
	return f.WriteBytes(path, []byte(content), shellID)
}

// WriteBytes overwrites file with raw bytes (used by /commands/skill).
func (f *Files) WriteBytes(path string, content []byte, shellID string) error {
	if err := f.assertAlive(); err != nil {
		return err
	}
	resolved, err := f.resolveWritable(path, shellID)
	if err != nil {
		return err
	}
	if err := f.rejectReservedVaultPath(resolved); err != nil {
		return err
	}
	if err := AssertApproved(context.Background(), f.approve, ApprovalRequest{Type: ApprovalWrite, Path: path}); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return err
	}
	return os.WriteFile(resolved, content, 0o644)
}

// Replace edits matching fragments.
func (f *Files) Replace(path, oldText, newText string, opts FileReplaceOptions) (FileReplaceResult, error) {
	if err := f.assertAlive(); err != nil {
		return FileReplaceResult{}, err
	}
	resolved, err := f.resolveWritable(path, opts.ShellID)
	if err != nil {
		return FileReplaceResult{}, err
	}
	if err := f.rejectReservedVaultPath(resolved); err != nil {
		return FileReplaceResult{}, err
	}
	if err := AssertApproved(context.Background(), f.approve, ApprovalRequest{
		Type: ApprovalEdit, Path: path, OldText: oldText, NewText: newText,
	}); err != nil {
		return FileReplaceResult{}, err
	}
	current, err := os.ReadFile(resolved)
	if err != nil {
		return FileReplaceResult{}, err
	}
	next, matches, err := applyReplace(string(current), oldText, newText, opts)
	if err != nil {
		return FileReplaceResult{}, err
	}
	if err := os.WriteFile(resolved, []byte(next), 0o644); err != nil {
		return FileReplaceResult{}, err
	}
	return FileReplaceResult{Matches: matches}, nil
}

// List directory or single file.
func (f *Files) List(path string, shellID string) ([]FileEntry, error) {
	if err := f.assertAlive(); err != nil {
		return nil, err
	}
	resolved, err := f.resolvePath(path, shellID)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []FileEntry{{
			Name: filepath.Base(resolved),
			Path: DisplayPath(f.workspaceRoot, resolved),
			Kind: FileKindFile,
		}}, nil
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return nil, err
	}
	out := make([]FileEntry, 0, len(entries))
	for _, e := range entries {
		child, err := ResolveSandboxPath(f.paths, f.workspaceRoot, filepath.Join(resolved, e.Name()))
		if err != nil {
			continue
		}
		kind := FileKindFile
		if e.IsDir() {
			kind = FileKindDirectory
		}
		out = append(out, FileEntry{
			Name: e.Name(),
			Path: DisplayPath(f.workspaceRoot, child),
			Kind: kind,
		})
	}
	return out, nil
}

func applyReplace(current, oldText, newText string, opts FileReplaceOptions) (string, int, error) {
	if oldText == "" {
		return "", 0, fmt.Errorf("edit 的匹配内容不能为空")
	}
	if opts.Regex {
		pattern, err := regexp.Compile(oldText)
		if err != nil {
			return "", 0, fmt.Errorf("edit 的正则无效: %v", err)
		}
		matches := len(pattern.FindAllStringIndex(current, -1))
		if err := assertMatchCount(matches, opts.ReplaceAll); err != nil {
			return "", 0, err
		}
		if opts.ReplaceAll {
			return pattern.ReplaceAllString(current, newText), matches, nil
		}
		loc := pattern.FindStringIndex(current)
		if loc == nil {
			return "", 0, assertMatchCount(0, false)
		}
		return current[:loc[0]] + newText + current[loc[1]:], matches, nil
	}
	matches := strings.Count(current, oldText)
	if err := assertMatchCount(matches, opts.ReplaceAll); err != nil {
		return "", 0, err
	}
	if opts.ReplaceAll {
		return strings.ReplaceAll(current, oldText, newText), matches, nil
	}
	return strings.Replace(current, oldText, newText, 1), matches, nil
}

func assertMatchCount(matches int, replaceAll bool) error {
	if replaceAll {
		if matches < 1 {
			return fmt.Errorf("edit 需要至少命中 1 处，实际 %d", matches)
		}
		return nil
	}
	if matches != 1 {
		return fmt.Errorf("edit 需要恰好命中 1 处，实际 %d", matches)
	}
	return nil
}
