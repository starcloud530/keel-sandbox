package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// EnvStoreFile is the room-level env map, relative to the workspace root.
const EnvStoreFile = ".agentos/env.json"

// EnvRedacted is the placeholder returned for secret values.
const EnvRedacted = "***"

// envKeyMaxLen matches common POSIX name limits without accepting empty or punctuation.
const envKeyMaxLen = 256

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// EnvView is the redacted GET/PUT /env body.
type EnvView struct {
	Vars    map[string]string `json:"vars"`
	Secrets []string          `json:"secrets"`
}

// EnvKeyResult is the PUT /env/{key} body. Values are never echoed.
type EnvKeyResult struct {
	Key    string `json:"key"`
	Secret bool   `json:"secret"`
}

// EnvNotFoundError is a missing key on DELETE /env/{key}.
type EnvNotFoundError struct {
	Key string
}

func (e *EnvNotFoundError) Error() string {
	return "没有环境变量 " + e.Key
}

type envDoc struct {
	Vars    map[string]string `json:"vars"`
	Secrets []string          `json:"secrets"`
}

// EnvStore persists a room-wide KEY=VALUE map inside an out-of-sandbox host vault directory
// (mode 0600) so sandboxed processes cannot read raw secret files from the workspace.
type EnvStore struct {
	filePath string
	mu       sync.Mutex
}

func newEnvStore(workspaceRoot string) *EnvStore {
	return newEnvStoreWithVault("", workspaceRoot)
}

func newEnvStoreWithVault(vaultDir, workspaceRoot string) *EnvStore {
	targetPath := filepath.Join(workspaceRoot, filepath.FromSlash(EnvStoreFile))
	if strings.TrimSpace(vaultDir) != "" {
		targetPath = filepath.Join(vaultDir, "env.json")
		migrateLegacyWorkspaceEnv(workspaceRoot, targetPath)
	}
	return &EnvStore{filePath: targetPath}
}

func migrateLegacyWorkspaceEnv(workspaceRoot, vaultEnvPath string) {
	if strings.TrimSpace(workspaceRoot) == "" {
		return
	}
	legacyPath := filepath.Join(workspaceRoot, filepath.FromSlash(EnvStoreFile))
	if CanonicalPath(legacyPath) == CanonicalPath(vaultEnvPath) {
		return
	}
	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		return
	}
	if _, statErr := os.Stat(vaultEnvPath); os.IsNotExist(statErr) {
		if mkErr := os.MkdirAll(filepath.Dir(vaultEnvPath), 0o700); mkErr == nil {
			_ = os.WriteFile(vaultEnvPath, raw, 0o600)
		}
	}
	_ = os.Remove(legacyPath)
}

func (e *EnvStore) path() string {
	return e.filePath
}

// Get returns the map with secret values replaced by EnvRedacted.
func (e *EnvStore) Get() (EnvView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := e.load()
	if err != nil {
		return EnvView{}, err
	}
	return doc.view(), nil
}

// Count returns how many keys are stored. Unreadable stores count as 0.
func (e *EnvStore) Count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := e.load()
	if err != nil {
		return 0
	}
	return len(doc.Vars)
}

// Snapshot returns a copy of the raw values for process injection.
func (e *EnvStore) Snapshot() (map[string]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := e.load()
	if err != nil {
		return nil, err
	}
	return copyMap(doc.Vars), nil
}

// Upsert merges vars into the store.
// Keys present in vars are written. When hasSecrets is true, those keys are
// secret iff listed in secrets; otherwise they are stored as non-secret.
// A secrets entry that is not in vars marks an existing key secret without
// changing its value. Unknown secret keys are rejected.
// Keys absent from both maps are left unchanged.
func (e *EnvStore) Upsert(vars map[string]string, secrets []string, hasSecrets bool) (EnvView, error) {
	if vars == nil {
		vars = map[string]string{}
	}
	for k, v := range vars {
		if err := validateEnvEntry(k, v); err != nil {
			return EnvView{}, err
		}
	}
	for _, k := range secrets {
		if err := validateEnvKey(k); err != nil {
			return EnvView{}, err
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := e.load()
	if err != nil {
		return EnvView{}, err
	}
	for _, k := range secrets {
		if _, inVars := vars[k]; inVars {
			continue
		}
		if _, exists := doc.Vars[k]; !exists {
			return EnvView{}, fmt.Errorf("secrets 中的键 %s 不存在", k)
		}
	}

	secretSet := secretSetOf(doc.Secrets)
	mark := secretSetOf(secrets)
	for k, v := range vars {
		doc.Vars[k] = v
		if hasSecrets && mark[k] {
			secretSet[k] = true
		} else {
			secretSet[k] = false
		}
	}
	if hasSecrets {
		for k := range mark {
			if _, inVars := vars[k]; !inVars {
				secretSet[k] = true
			}
		}
	}
	doc.Secrets = keysWith(secretSet, doc.Vars)
	if err := e.save(doc); err != nil {
		return EnvView{}, err
	}
	return doc.view(), nil
}

// Set writes one key. secret replaces any previous flag.
func (e *EnvStore) Set(key, value string, secret bool) (EnvKeyResult, error) {
	if err := validateEnvEntry(key, value); err != nil {
		return EnvKeyResult{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := e.load()
	if err != nil {
		return EnvKeyResult{}, err
	}
	doc.Vars[key] = value
	secretSet := secretSetOf(doc.Secrets)
	if secret {
		secretSet[key] = true
	} else {
		delete(secretSet, key)
	}
	doc.Secrets = keysWith(secretSet, doc.Vars)
	if err := e.save(doc); err != nil {
		return EnvKeyResult{}, err
	}
	return EnvKeyResult{Key: key, Secret: secret}, nil
}

// Delete removes one key.
func (e *EnvStore) Delete(key string) error {
	if err := validateEnvKey(key); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := e.load()
	if err != nil {
		return err
	}
	if _, ok := doc.Vars[key]; !ok {
		return &EnvNotFoundError{Key: key}
	}
	delete(doc.Vars, key)
	secretSet := secretSetOf(doc.Secrets)
	delete(secretSet, key)
	doc.Secrets = keysWith(secretSet, doc.Vars)
	return e.save(doc)
}

func (e *EnvStore) load() (envDoc, error) {
	b, err := os.ReadFile(e.path())
	if err != nil {
		if os.IsNotExist(err) {
			return envDoc{Vars: map[string]string{}, Secrets: []string{}}, nil
		}
		return envDoc{}, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return envDoc{Vars: map[string]string{}, Secrets: []string{}}, nil
	}
	var doc envDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return envDoc{}, fmt.Errorf("环境变量存储损坏")
	}
	if doc.Vars == nil {
		doc.Vars = map[string]string{}
	}
	for k, v := range doc.Vars {
		if err := validateEnvEntry(k, v); err != nil {
			return envDoc{}, fmt.Errorf("环境变量存储损坏")
		}
	}
	doc.Secrets = keysWith(secretSetOf(doc.Secrets), doc.Vars)
	return doc, nil
}

func (e *EnvStore) save(doc envDoc) error {
	dir := filepath.Dir(e.path())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if doc.Vars == nil {
		doc.Vars = map[string]string{}
	}
	if doc.Secrets == nil {
		doc.Secrets = []string{}
	}
	sort.Strings(doc.Secrets)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')

	tmp, err := os.CreateTemp(dir, ".env-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, e.path()); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(e.path(), 0o600)
}

func (d envDoc) view() EnvView {
	secretSet := secretSetOf(d.Secrets)
	vars := make(map[string]string, len(d.Vars))
	for k, v := range d.Vars {
		if secretSet[k] {
			vars[k] = EnvRedacted
		} else {
			vars[k] = v
		}
	}
	secrets := keysWith(secretSet, d.Vars)
	if secrets == nil {
		secrets = []string{}
	}
	return EnvView{Vars: vars, Secrets: secrets}
}

func validateEnvEntry(key, value string) error {
	if err := validateEnvKey(key); err != nil {
		return err
	}
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("环境变量值不能包含空字节")
	}
	return nil
}

func validateEnvKey(key string) error {
	if key == "" || len(key) > envKeyMaxLen || !envKeyRe.MatchString(key) {
		return fmt.Errorf("环境变量名不合法")
	}
	return nil
}

func secretSetOf(keys []string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k != "" {
			out[k] = true
		}
	}
	return out
}

func keysWith(flags map[string]bool, vars map[string]string) []string {
	out := make([]string, 0)
	for k, on := range flags {
		if !on {
			continue
		}
		if _, ok := vars[k]; !ok {
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
