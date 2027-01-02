// Package remoteclient implements the pure remote CodexRM client backend:
// multi-device secure pairing, E2EE relay, LAN + QUIC P2P direct transports,
// offline queue, delivery receipts, remote files/transfers, and updates.
package remoteclient

import (
	"encoding/json"
	"io"
	"io/fs"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
)

const (
	TransportOffline    = "offline"
	TransportConnecting = "connecting"
	TransportRelay      = "relay"
	TransportLANDirect  = "lan-direct"
	TransportP2PDirect  = "p2p-direct"

	// Attachment and offline queue limits matching Android.
	AttachmentMaxSize  int64 = 20 << 20
	AttachmentChunk    int64 = 256 << 10
	AttachmentMaxCount       = 10
	AttachmentMaxTotal int64 = 50 << 20
	RelayImageMaxSize  int64 = 20 << 20
	StagingMaxSize     int64 = protocol.DirectFileMaxSize

	AttachmentMarker = "[CodexRM attachment] "

	// Agent RPC outcome code for ambiguous delivery; never auto-resend.
	RPCOutcomeUnknownCode = protocol.RPCOutcomeUnknownCode
)

type Options struct {
	StateDir      string
	DataDir       string
	Port          int
	EphemeralPort bool
	WebDir        string
	InstallDir    string
	ClientName    string
	Stdout        io.Writer
	VersionName   string
	VersionCode   int64
	EmbeddedWeb   fs.FS
}

type readyHandshake struct {
	Type        string `json:"type"`
	URL         string `json:"url"`
	Token       string `json:"token"`
	VersionName string `json:"versionName"`
	VersionCode int64  `json:"versionCode"`
}

type Preferences struct {
	Theme                string  `json:"theme"` // dark, light, system
	FontScale            float64 `json:"fontScale"`
	WallpaperURL         string  `json:"wallpaperUrl"`
	WallpaperOpacity     float64 `json:"wallpaperOpacity"`
	SoundEnabled         bool    `json:"soundEnabled"`
	SoundVolume          float64 `json:"soundVolume"`
	NotificationsEnabled bool    `json:"notificationsEnabled"`
	Language             string  `json:"language"`
	AutoReceiveFiles     bool    `json:"autoReceiveFiles"`
	LastDeviceID         string  `json:"lastDeviceId"`
}

func defaultPreferences() Preferences {
	return Preferences{
		Theme:                "dark",
		FontScale:            1,
		WallpaperOpacity:     0.16,
		SoundEnabled:         true,
		SoundVolume:          0.7,
		NotificationsEnabled: true,
		Language:             "zh-CN",
		AutoReceiveFiles:     true,
	}
}

// PairedDevice is the persisted metadata of one remote computer.
// Secrets (WS token and Noise key) are stored separately, DPAPI-protected on Windows.
type PairedDevice struct {
	ID              string `json:"id"` // local UUID
	Server          string `json:"server"`
	AgentID         string `json:"agentId"`
	AgentName       string `json:"agentName,omitempty"`
	EnvironmentID   string `json:"environmentId,omitempty"`
	OS              string `json:"os,omitempty"`
	Arch            string `json:"arch,omitempty"`
	ClientID        string `json:"clientId"`
	Secure          bool   `json:"secure"`
	Alias           string `json:"alias"`
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	Sandbox         string `json:"sandbox"`
	ApprovalPolicy  string `json:"approvalPolicy,omitempty"`
	ProviderID      string `json:"providerId,omitempty"`
	LastLANHost     string `json:"-"`
	LastModelSent   string `json:"lastModelSent,omitempty"`
	LastEffortSent  string `json:"lastEffortSent,omitempty"`
	CreatedAt       int64  `json:"createdAt"`
	LastConnectedAt int64  `json:"lastConnectedAt,omitempty"`
}

type deviceSecrets struct {
	Token string `json:"token"`
	Key   []byte `json:"key"` // 32-byte Noise key for secure devices
}

type Draft struct {
	DeviceID    string      `json:"deviceId"`
	Workspace   string      `json:"workspace"`
	ThreadID    string      `json:"threadId"`
	Text        string      `json:"text"`
	Attachments []DraftFile `json:"attachments,omitempty"`
	UpdatedAt   int64       `json:"updatedAt"`
}

type DraftFile struct {
	ID         string `json:"id,omitempty"`
	StagingID  string `json:"stagingId,omitempty"`
	LocalPath  string `json:"localPath,omitempty"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	MimeType   string `json:"mimeType"`
	RemotePath string `json:"remotePath,omitempty"`
}

type DeliveryReceipt struct {
	DeliveryID   string `json:"deliveryId"`  // sent as codexrmDeliveryId
	ClientMsgID  string `json:"clientMsgId"` // local idempotency key
	DeviceID     string `json:"deviceId"`
	ThreadID     string `json:"threadId,omitempty"`
	Workspace    string `json:"workspace,omitempty"`
	Kind         string `json:"kind"`                   // turn, thread-start, offline-flush
	Status       string `json:"status"`                 // pending, confirmed, queued, failed, unknown
	RemoteStatus string `json:"remoteStatus,omitempty"` // agent receipt status: accepted, created, queued
	TurnID       string `json:"turnId,omitempty"`
	Error        string `json:"error,omitempty"`
	AutoSent     bool   `json:"autoSent"`
	OfflineID    string `json:"offlineId,omitempty"`
	CreatedAt    int64  `json:"createdAt"`
	UpdatedAt    int64  `json:"updatedAt"`
	Preview      string `json:"preview,omitempty"`
}

type OfflineMessage struct {
	ID                string      `json:"id"`
	DeliveryID        string      `json:"deliveryId"`
	DeviceID          string      `json:"deviceId"`
	ThreadID          string      `json:"threadId,omitempty"`
	Workspace         string      `json:"workspace,omitempty"`
	Text              string      `json:"text"`
	Model             string      `json:"model,omitempty"`
	Effort            string      `json:"effort,omitempty"`
	Sandbox           string      `json:"sandbox,omitempty"`
	ApprovalPolicy    string      `json:"approvalPolicy,omitempty"`
	ProviderID        string      `json:"providerId,omitempty"`
	Mode              string      `json:"mode,omitempty"`
	CollaborationMode any         `json:"collaborationMode,omitempty"`
	QueueMode         any         `json:"queueMode,omitempty"`
	Raw               any         `json:"raw,omitempty"`
	Steer             bool        `json:"steer,omitempty"`
	ExpectedTurnID    string      `json:"expectedTurnId,omitempty"`
	Queue             bool        `json:"queue,omitempty"`
	ClientMsgID       string      `json:"clientMsgId,omitempty"`
	Attachments       []DraftFile `json:"attachments,omitempty"`
	Status            string      `json:"status"` // queued, sending, cancelled, failed
	Error             string      `json:"error,omitempty"`
	CreatedAt         int64       `json:"createdAt"`
	UpdatedAt         int64       `json:"updatedAt"`
}

type TransferItem struct {
	ID          string            `json:"id"`
	Direction   string            `json:"direction"` // send, receive, download
	Kind        string            `json:"kind"`      // assistant-send, assistant-recv, workspace-file, mentioned-file, chat-attachment, chat-image
	DeviceID    string            `json:"deviceId"`
	Name        string            `json:"name"`
	Size        int64             `json:"size"`
	Transferred int64             `json:"transferred"`
	SpeedBPS    float64           `json:"speedBps"`
	Progress    int               `json:"progress"`
	Status      string            `json:"status"` // queued, running, done, error, cancelled
	Error       string            `json:"error,omitempty"`
	LocalPath   string            `json:"localPath,omitempty"`
	RemotePath  string            `json:"remotePath,omitempty"`
	RemoteID    string            `json:"remoteId,omitempty"`
	MimeType    string            `json:"mimeType,omitempty"`
	Attachment  *RemoteAttachment `json:"attachment,omitempty"`
	CreatedAt   int64             `json:"createdAt"`
	UpdatedAt   int64             `json:"updatedAt"`
}

type RemoteAttachment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType"`
}

type TransportState struct {
	DeviceID         string         `json:"deviceId"`
	Transport        string         `json:"transport"` // offline, connecting, relay, lan-direct, p2p-direct
	RelayConnected   bool           `json:"relayConnected"`
	SecureReady      bool           `json:"secureReady"`
	RelayParked      bool           `json:"relayParked"`
	AgentOnline      bool           `json:"agentOnline"`
	Online           bool           `json:"online"` // RPC ready over at least one transport
	RTTMs            int64          `json:"rttMs"`
	Attempts         int            `json:"attempts"` // direct negotiation attempts
	DirectSuccesses  int            `json:"directSuccesses"`
	LastError        string         `json:"lastError,omitempty"`
	LastDirectReason string         `json:"lastDirectReason,omitempty"`
	DetachAt         *int64         `json:"detachAt,omitempty"`
	Mode             string         `json:"mode"` // auto, relay
	Info             map[string]any `json:"info,omitempty"`
	UpdatedAt        int64          `json:"updatedAt"`
}

type event struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
	Ts      int64  `json:"ts"`
}

type rpcRequest struct {
	ID     any            `json:"id"`
	Method string         `json:"method,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return e.Message }

func rawJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func nowMS() int64 { return time.Now().UnixMilli() }

// secureKeyOf converts a stored key slice to securechannel.Key.
func secureKeyOf(b []byte) (securechannel.Key, bool) {
	var k securechannel.Key
	if len(b) != securechannel.KeySize {
		return k, false
	}
	copy(k[:], b)
	return k, true
}
