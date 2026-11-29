package sandbox

import "time"

// Mode mirrors Keel SandboxMode.
type Mode string

const (
	ModeReadOnly         Mode = "read-only"
	ModeWorkspaceWrite   Mode = "workspace-write"
	ModeDangerFullAccess Mode = "danger-full-access"
)

// Paths mirrors Keel SandboxPaths.
type Paths string

const (
	PathsWorkspace Paths = "workspace"
	PathsAll       Paths = "all"
)

// ShellStatus is active or dead.
type ShellStatus string

const (
	ShellActive ShellStatus = "active"
	ShellDead   ShellStatus = "dead"
)

const (
	DefaultIdleTimeout = 30 * time.Minute
	CommandOutputLimit = 1024 * 1024
	OutputMark         = "\n…输出已截断\n"
	ShellsMetaDir      = ".agentos/shells"
)

// FileKind is file or directory.
type FileKind string

const (
	FileKindFile      FileKind = "file"
	FileKindDirectory FileKind = "directory"
)

// FileEntry is a list entry.
type FileEntry struct {
	Name string   `json:"name"`
	Path string   `json:"path"`
	Kind FileKind `json:"kind"`
}

// FileReplaceOptions for replace/edit.
type FileReplaceOptions struct {
	ReplaceAll bool
	Regex      bool
	ShellID    string
}

// FileReplaceResult is match count.
type FileReplaceResult struct {
	Matches int `json:"matches"`
}

// CommandResult is run outcome.
type CommandResult struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  int    `json:"exitCode"`
	Signal    string `json:"signal,omitempty"`
	Truncated bool   `json:"truncated"`
	ShellID   string `json:"shellId,omitempty"`
}

// CommandRunOptions for run.
type CommandRunOptions struct {
	Cwd            string
	TimeoutMs      *int
	QueueTimeout   *time.Duration
	MaxOutputChars *int
	ShellID        string
}

// CommandStartOptions for background jobs.
type CommandStartOptions struct {
	Cwd            string
	MaxOutputChars *int
}

// ShellCreateOptions for persistent shells.
type ShellCreateOptions struct {
	Path          string            // PATH override
	Export        map[string]string // extra env
	Init          string
	Cwd           string
	IdleTimeoutMs *int // nil = default 30m; 0 = disable
}

// ShellCreateResult from create.
type ShellCreateResult struct {
	ShellID string      `json:"shellId"`
	Status  ShellStatus `json:"status"`
	Logs    string      `json:"logs"`
	Cwd     string      `json:"cwd"`
}

// ShellInfo for list.
type ShellInfo struct {
	ShellID    string            `json:"shellId"`
	Status     ShellStatus       `json:"status"`
	Cwd        string            `json:"cwd"`
	CreatedAt  string            `json:"createdAt"`
	LastUsedAt string            `json:"lastUsedAt"`
	Path       string            `json:"path,omitempty"`
	Export     map[string]string `json:"export,omitempty"`
}

// PythonRuntime discovered interpreter.
type PythonRuntime struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // conda | venv | system
	Python    string `json:"python"`
	Activate  string `json:"activate,omitempty"`
	CondaRoot string `json:"condaRoot,omitempty"`
	Prefix    string `json:"prefix"`
}

// Info is GET /info body (Keel-compatible).
type Info struct {
	Mode           Mode            `json:"mode"`
	Paths          Paths           `json:"paths"`
	WorkspaceRoot  string          `json:"workspaceRoot"`
	PythonRuntimes []PythonRuntime `json:"pythonRuntimes"`
	DefaultPython  string          `json:"defaultPython,omitempty"`
	// Extra fields for operators (non-breaking for Keel clients).
	Name               string         `json:"name,omitempty"`
	Version            string         `json:"version,omitempty"`
	Runtime            string         `json:"runtime,omitempty"` // local | docker
	ConfineBackend     string         `json:"confineBackend,omitempty"`
	CgroupMode         string         `json:"cgroupMode,omitempty"`
	Quota              *QuotaSpec     `json:"quota,omitempty"`
	ReadOnlyMounts     []string       `json:"readOnlyMounts,omitempty"`
	EgressAllowDomains []string       `json:"egressAllowDomains,omitempty"`
	Runtimes           map[string]any `json:"runtimes,omitempty"`
	Capabilities       Capabilities   `json:"capabilities"`
	EnvKeyCount        int            `json:"envKeyCount"`
}

// Capabilities is the feature flags block on GET /info.
type Capabilities struct {
	EnvStore    bool `json:"envStore"`
	EgressProxy bool `json:"egressProxy,omitempty"`
	CgroupV2    bool `json:"cgroupV2,omitempty"`
	MultiRoom   bool `json:"multiRoom,omitempty"`
}

// CreateOptions for opening a sandbox room.
type CreateOptions struct {
	// RoomID optionally pins a stable room identifier (used when waking a hibernated lease).
	RoomID        string
	WorkspaceRoot string
	Mode          Mode
	Paths         Paths
	// ReadOnlyMounts lists additional host directories mounted read-only inside the sandbox.
	ReadOnlyMounts []string
	// DenyReadPaths lists host directory trees explicitly blocked from reading inside Seatbelt (except WorkspaceRoot itself).
	DenyReadPaths []string
	// EgressAllowDomains restricts outbound hosts via the controlled egress proxy when non-empty.
	EgressAllowDomains []string
	// Quota sets optional Linux cgroup v2 per-room ceilings when Cgroup is active.
	Quota QuotaSpec
	// Cgroup wraps room executions in transient systemd cgroup v2 scopes when available.
	Cgroup *CgroupRunner
	// HostGate bounds concurrent active executions across all rooms on this host.
	HostGate *ExecGate
	// BridgeBin overrides the executable used for Linux __netns-bridge (defaults to os.Executable).
	BridgeBin string
	// AllowFallback permits bare process when bubblewrap/seatbelt unavailable.
	// Docker containers typically set this true (container is the isolation).
	AllowFallback bool
	// Approve is optional. Nil = auto-approve (HTTP server default).
	Approve Approver
}
