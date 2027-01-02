package desktopapp

import (
	"encoding/json"
	"io"
	"time"
)

type Options struct {
	ConfigPath, StateDir, DataDir, Name, Server string
	CodexPath, Cwd, WebDir, InstallDir          string
	Port                                        int
	Mock                                        bool
	Stdout                                      io.Writer
}

type ready struct {
	Type        string `json:"type"`
	URL         string `json:"url"`
	Token       string `json:"token"`
	VersionName string `json:"versionName"`
	VersionCode int64  `json:"versionCode"`
	Mock        bool   `json:"mock"`
	CodexFound  bool   `json:"codexFound"`
	CodexPath   string `json:"codexPath"`
}

type appInfo struct {
	VersionName string `json:"versionName"`
	VersionCode int64  `json:"versionCode"`
	Mock        bool   `json:"mock"`
	Platform    string `json:"platform"`
	Arch        string `json:"arch"`
}

type codexInfo struct {
	Found   bool   `json:"found"`
	Path    string `json:"path"`
	Version string `json:"version"`
	Status  string `json:"status"`
	Error   string `json:"error"`
}

type relayInfo struct {
	Configured          bool       `json:"configured"`
	Server              string     `json:"server"`
	State               string     `json:"state"`
	Error               string     `json:"error"`
	LastConnectedAt     *time.Time `json:"lastConnectedAt"`
	AllowFileManagement bool       `json:"allowFileManagement"`
	DevicesCount        int        `json:"devicesCount"`
}

type updateInfo struct {
	Status      string `json:"status"`
	Available   bool   `json:"available"`
	VersionName string `json:"versionName"`
	Error       string `json:"error"`
}

type bootstrap struct {
	App          appInfo     `json:"app"`
	Codex        codexInfo   `json:"codex"`
	Preferences  preferences `json:"preferences"`
	Workspaces   []workspace `json:"workspaces"`
	Threads      []thread    `json:"threads"`
	Models       []model     `json:"models"`
	Relay        relayInfo   `json:"relay"`
	DevicesCount int         `json:"devicesCount"`
	Update       updateInfo  `json:"update"`
}

type preferences struct {
	Theme            string  `json:"theme"`
	Language         string  `json:"language"`
	SoundsEnabled    bool    `json:"soundsEnabled"`
	SoundVolume      float64 `json:"soundVolume"`
	SidebarWidth     int     `json:"sidebarWidth"`
	SidebarCollapsed bool    `json:"sidebarCollapsed"`
	InspectorOpen    bool    `json:"inspectorOpen"`
	InspectorTab     string  `json:"inspectorTab"`
	MinimizeToTray   bool    `json:"minimizeToTray"`
	DefaultModel     string  `json:"defaultModel"`
	DefaultEffort    string  `json:"defaultEffort"`
	DefaultSandbox   string  `json:"defaultSandbox"`
	FontScale        float64 `json:"fontScale"`
}

type workspace struct {
	Path         string `json:"path"`
	Name         string `json:"name"`
	Pinned       bool   `json:"pinned"`
	LastOpenedAt int64  `json:"lastOpenedAt"`
	ThreadCount  int    `json:"threadCount"`
	Exists       bool   `json:"exists"`
}

type entry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
}

type model struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	Provider      string   `json:"provider"`
	Group         string   `json:"group"`
	Description   string   `json:"description"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"defaultEffort"`
	IsDefault     bool     `json:"isDefault"`
}

type thread struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Cwd          string `json:"cwd"`
	Model        string `json:"model"`
	Effort       string `json:"effort"`
	Sandbox      string `json:"sandbox"`
	Status       string `json:"status"`
	Running      bool   `json:"running"`
	Unread       bool   `json:"unread"`
	HasApproval  bool   `json:"hasApproval"`
	HasUserInput bool   `json:"hasUserInput"`
	Pinned       bool   `json:"pinned"`
	Archived     bool   `json:"archived"`
	UpdatedAt    int64  `json:"updatedAt"`
	CreatedAt    int64  `json:"createdAt"`
	Preview      string `json:"preview"`
}

type threadOptions struct {
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	Sandbox string `json:"sandbox"`
}
type createRequest struct {
	threadOptions
	Cwd   string `json:"cwd"`
	Title string `json:"title"`
}
type sendRequest struct {
	threadOptions
	Text        string       `json:"text"`
	Attachments []attachment `json:"attachments"`
}
type attachment struct {
	Name       string `json:"name"`
	MimeType   string `json:"mimeType"`
	DataBase64 string `json:"dataBase64,omitempty"`
}

type message struct {
	ID          string       `json:"id"`
	Role        string       `json:"role"`
	Text        string       `json:"text"`
	CreatedAt   int64        `json:"createdAt"`
	Status      string       `json:"status"`
	Attachments []attachment `json:"attachments"`
	Items       []item       `json:"items"`
}
type item struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	Command    string `json:"command,omitempty"`
	Output     string `json:"output,omitempty"`
	ExitCode   *int   `json:"exitCode,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
	Diff       string `json:"diff,omitempty"`
	Path       string `json:"path,omitempty"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	HTML       string `json:"html,omitempty"`
}

type diffFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
}
type diffResult struct {
	Cwd       string     `json:"cwd"`
	IsGitRepo bool       `json:"isGitRepo"`
	Branch    string     `json:"branch"`
	Files     []diffFile `json:"files"`
}
type event struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
	Ts      int64  `json:"ts"`
}

type notification struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ThreadID   string          `json:"threadId"`
		TurnID     string          `json:"turnId"`
		ItemID     string          `json:"itemId"`
		ThreadName string          `json:"threadName"`
		Delta      string          `json:"delta"`
		RequestID  json.RawMessage `json:"requestId"`
		Thread     rpcThread       `json:"thread"`
		Turn       rpcTurn         `json:"turn"`
		Item       rpcItem         `json:"item"`
		Status     rpcStatus       `json:"status"`
		Diff       string          `json:"diff"`
	} `json:"params"`
}
