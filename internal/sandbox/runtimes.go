package sandbox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
)

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func listCondaEnvs(condaRoot string) []PythonRuntime {
	if !dirExists(condaRoot) {
		return nil
	}
	var out []PythonRuntime
	basePython := filepath.Join(condaRoot, "bin", "python")
	if isExecutable(basePython) {
		out = append(out, PythonRuntime{
			Name: "base", Kind: "conda", Python: basePython,
			Activate:  filepath.Join(condaRoot, "bin", "activate"),
			CondaRoot: condaRoot, Prefix: condaRoot,
		})
	}
	envsDir := filepath.Join(condaRoot, "envs")
	if !dirExists(envsDir) {
		return out
	}
	entries, err := os.ReadDir(envsDir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		prefix := filepath.Join(envsDir, e.Name())
		python := filepath.Join(prefix, "bin", "python")
		if !isExecutable(python) {
			continue
		}
		out = append(out, PythonRuntime{
			Name: e.Name(), Kind: "conda", Python: python,
			Activate:  filepath.Join(condaRoot, "bin", "activate"),
			CondaRoot: condaRoot, Prefix: prefix,
		})
	}
	return out
}

func listWorkspaceVenv(workspaceRoot string) []PythonRuntime {
	prefix := filepath.Join(workspaceRoot, ".venv")
	python := filepath.Join(prefix, "bin", "python")
	if !isExecutable(python) {
		return nil
	}
	return []PythonRuntime{{
		Name: ".venv", Kind: "venv", Python: python,
		Activate: filepath.Join(prefix, "bin", "activate"),
		Prefix:   prefix,
	}}
}

func listSystemPython() []PythonRuntime {
	for _, name := range []string{"python3", "python"} {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		return []PythonRuntime{{
			Name: name, Kind: "system", Python: p, Prefix: filepath.Dir(filepath.Dir(p)),
		}}
	}
	return nil
}

// DiscoverPythonRuntimes scans conda/venv/system interpreters across workspace and extra read-only mounts.
func DiscoverPythonRuntimes(workspaceRoot string, extraRoots ...string) []PythonRuntime {
	candidates := []string{
		filepath.Join(workspaceRoot, "miniforge3"),
		filepath.Join(workspaceRoot, "miniconda3"),
		filepath.Join(workspaceRoot, "mambaforge"),
	}
	for _, r := range extraRoots {
		if r == "" {
			continue
		}
		candidates = append(candidates,
			r,
			filepath.Join(r, "miniforge3"),
			filepath.Join(r, "miniconda3"),
			filepath.Join(r, "mambaforge"),
		)
	}
	if v := os.Getenv("MAMBA_ROOT_PREFIX"); v != "" {
		candidates = append(candidates, v)
	}
	if v := os.Getenv("CONDA_ROOT"); v != "" {
		candidates = append(candidates, v)
	}
	seen := map[string]bool{}
	var runtimes []PythonRuntime
	for _, root := range candidates {
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		runtimes = append(runtimes, listCondaEnvs(root)...)
	}
	runtimes = append(runtimes, listWorkspaceVenv(workspaceRoot)...)

	manifestPath := filepath.Join(workspaceRoot, ".agentos", "python-runtimes.json")
	if b, err := os.ReadFile(manifestPath); err == nil {
		var parsed struct {
			Runtimes []PythonRuntime `json:"runtimes"`
		}
		if json.Unmarshal(b, &parsed) == nil {
			for _, item := range parsed.Runtimes {
				if item.Name == "" || item.Python == "" {
					continue
				}
				dup := false
				for _, r := range runtimes {
					if r.Python == item.Python {
						dup = true
						break
					}
				}
				if !dup {
					runtimes = append(runtimes, item)
				}
			}
		}
	}

	if len(runtimes) == 0 {
		runtimes = append(runtimes, listSystemPython()...)
	}
	if runtimes == nil {
		runtimes = []PythonRuntime{}
	}
	return runtimes
}

// DefaultPython picks preferred interpreter (quant conda > non-base conda > first).
func DefaultPython(runtimes []PythonRuntime) string {
	for _, r := range runtimes {
		if r.Name == "quant" {
			return r.Python
		}
	}
	for _, r := range runtimes {
		if r.Kind == "conda" && r.Name != "base" {
			return r.Python
		}
	}
	if len(runtimes) > 0 {
		return runtimes[0].Python
	}
	return ""
}

// DetectToolRuntimes returns node/go/python3/bash paths for /info extras.
func DetectToolRuntimes() map[string]any {
	out := map[string]any{}
	for _, name := range []string{"node", "go", "python3", "bash", "npm"} {
		if p, err := exec.LookPath(name); err == nil {
			out[name] = map[string]string{"path": p}
		}
	}
	return out
}
