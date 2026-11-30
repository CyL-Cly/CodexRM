//go:build android

package main

import (
	"os"
	"syscall"
)

func execLocalCodex(path string, args []string) error {
	// Replace the wrapper so the Agent can reap and signal Codex directly.
	return syscall.Exec(path, append([]string{path}, args...), os.Environ())
}
