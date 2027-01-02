package desktop

import (
	"embed"
	"io/fs"
)

// WebFS holds the runtime assets for CodexRM Desktop without test files.
//
//go:embed web/*.html web/*.css web/*.js web/assets/*.css web/assets/*.json web/assets/audio/*.wav
var embeddedWebFS embed.FS

// WebFS returns an fs.FS rooted at desktop/web.
func WebFS() (fs.FS, error) {
	return fs.Sub(embeddedWebFS, "web")
}
