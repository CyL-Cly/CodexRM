package release

// Server releases have their own monotonically increasing code, independent of the clients.
const ServerVersionCode int64 = 10
const ServerVersionName = "1.7.9"

const ServerManifestName = "server-update.json"

type ServerHealth struct {
	OK              bool   `json:"ok"`
	Service         string `json:"service"`
	ProtocolVersion string `json:"version"`
	VersionCode     int64  `json:"serverVersionCode"`
	VersionName     string `json:"serverVersionName"`
}
