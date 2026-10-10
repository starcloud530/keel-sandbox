package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CanonicalPath resolves real path, synthesizing parents that do not exist yet.
func CanonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	parent := filepath.Dir(abs)
	if parent == abs {
		return filepath.Clean(abs)
	}
	return filepath.Join(CanonicalPath(parent), filepath.Base(abs))
}

func resolveAbsolute(workspaceRoot, path string) string {
	abs := path
	if !filepath.IsAbs(path) {
		abs = filepath.Join(workspaceRoot, path)
	}
	return CanonicalPath(filepath.Clean(abs))
}

func isInside(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

// ResolveInWorkspace requires path under workspace.
func ResolveInWorkspace(workspaceRoot, path string) (string, error) {
	resolved := resolveAbsolute(workspaceRoot, path)
	if !isInside(resolved, workspaceRoot) {
		return "", fmt.Errorf("路径超出工作区 %s", path)
	}
	return resolved, nil
}

// ResolveSandboxPath applies paths policy.
func ResolveSandboxPath(paths Paths, workspaceRoot, path string) (string, error) {
	if paths == PathsAll {
		return resolveAbsolute(workspaceRoot, path), nil
	}
	return ResolveInWorkspace(workspaceRoot, path)
}

// AssertCanWrite rejects read-only writes.
func AssertCanWrite(mode Mode, paths Paths, workspaceRoot, path string) (string, error) {
	resolved, err := ResolveSandboxPath(paths, workspaceRoot, path)
	if err != nil {
		return "", err
	}
	if mode == ModeReadOnly {
		return "", fmt.Errorf("read-only 拒绝写入 %s", path)
	}
	return resolved, nil
}

// DisplayPath returns workspace-relative path when possible.
func DisplayPath(workspaceRoot, path string) string {
	rel, err := filepath.Rel(workspaceRoot, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return path
	}
	if rel == "" {
		return "."
	}
	return rel
}
