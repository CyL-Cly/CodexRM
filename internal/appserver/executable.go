package appserver

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

func resolveCodexExecutable(executable string) (string, error) {
	if runtime.GOOS != "windows" {
		return resolveCodexExecutableFrom(executable)
	}
	return resolveCodexExecutableFrom(executable,
		runningCodexDesktopCLIs, rankedRegisteredCodexDesktopCLIs, codexDesktopCandidates,
		func() []string {
			return codexDesktopPackageCandidates(codexDesktopPackageRoots(codexDesktopDriveRoots()))
		},
	)
}

// Query each desktop source only when the preceding source has no usable CLI.
// Explicit paths and custom command names always take precedence.
func resolveCodexExecutableFrom(executable string, desktopSources ...func() []string) (string, error) {
	if executable == "" {
		executable = "codex"
	}
	isDefault := strings.EqualFold(executable, "codex") ||
		(runtime.GOOS == "windows" && strings.EqualFold(executable, "codex.exe"))
	if isDefault {
		for _, source := range desktopSources {
			for _, candidate := range source() {
				if _, ok := probeCodexExecutable(candidate); ok {
					return candidate, nil
				}
			}
		}
	}
	if path, err := exec.LookPath(executable); err == nil {
		return path, nil
	}
	if !isDefault {
		return executable, nil
	}
	return "", fmt.Errorf("Codex CLI not found in Codex desktop installation or PATH; install Codex desktop or pass --codex")
}

// probeCodexExecutable verifies a regular, readable file. Opening with Go's
// default share flags does not block installers or launchers, while an exclusive
// Store-update lock (ERROR_SHARING_VIOLATION) or deny-read ACL makes it fail so a
// stale or half-updated package is skipped.
func probeCodexExecutable(path string) (os.FileInfo, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	return info, true
}

func codexDesktopCandidates() []string {
	var candidates []string
	for _, base := range []string{os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramW6432"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
		if base == "" {
			continue
		}
		for _, relative := range []string{
			filepath.Join("Programs", "Codex", "resources", "codex.exe"),
			filepath.Join("Programs", "Codex", "app", "resources", "codex.exe"),
			filepath.Join("Codex", "resources", "codex.exe"),
			filepath.Join("Codex", "app", "resources", "codex.exe"),
		} {
			candidates = append(candidates, filepath.Join(base, relative))
		}
	}
	return candidates
}

func codexDesktopPackageRoots(drives []string) []string {
	var roots []string
	for _, name := range []string{"ProgramW6432", "ProgramFiles", "ProgramFiles(x86)"} {
		if base := os.Getenv(name); base != "" {
			roots = append(roots, filepath.Join(base, "WindowsApps"))
		}
	}
	if systemDrive := os.Getenv("SystemDrive"); systemDrive != "" {
		drives = append(drives, systemDrive+string(filepath.Separator))
	}
	for _, drive := range drives {
		roots = append(roots, filepath.Join(drive, "Program Files", "WindowsApps"), filepath.Join(drive, "WindowsApps"))
	}
	return roots
}

func rankedRegisteredCodexDesktopCLIs() []string {
	paths := registeredCodexDesktopCLIs()
	found := make([]codexPackageCandidate, 0, len(paths))
	for _, path := range paths {
		if info, ok := probeCodexExecutable(path); ok {
			found = append(found, codexPackageCandidate{path: path, version: codexPackageVersion(path), modTime: info.ModTime()})
		}
	}
	return rankCodexPackageCandidates(found)
}

func codexDesktopPackageCandidates(roots []string) []string {
	return codexDesktopPackageCandidatesWith(roots, probeCodexExecutable)
}

func codexDesktopPackageCandidatesWith(roots []string, probe func(string) (os.FileInfo, bool)) []string {
	seen := make(map[string]bool)
	var found []codexPackageCandidate
	for _, root := range roots {
		if root == "" {
			continue
		}
		for _, relative := range []string{filepath.Join("app", "resources", "codex.exe"), filepath.Join("resources", "codex.exe")} {
			matches, _ := filepath.Glob(filepath.Join(root, "OpenAI.Codex_*", relative))
			for _, path := range matches {
				key := candidatePathKey(path)
				if seen[key] {
					continue
				}
				info, ok := probe(path)
				if !ok {
					continue
				}
				seen[key] = true
				found = append(found, codexPackageCandidate{path: path, version: codexPackageVersion(path), modTime: info.ModTime()})
			}
		}
	}
	return rankCodexPackageCandidates(found)
}

type codexPackageCandidate struct {
	path    string
	version []int
	modTime time.Time
}

// rankCodexPackageCandidates orders newest package version first, falling back
// to ModTime when versions tie or fail to parse, and deduplicating paths.
func rankCodexPackageCandidates(candidates []codexPackageCandidate) []string {
	sorted := append([]codexPackageCandidate(nil), candidates...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if len(a.version) > 0 && len(b.version) > 0 {
			if cmp := compareCodexVersions(a.version, b.version); cmp != 0 {
				return cmp > 0
			}
		}
		if !a.modTime.Equal(b.modTime) {
			return a.modTime.After(b.modTime)
		}
		return a.path < b.path
	})
	seen := make(map[string]bool, len(sorted))
	paths := make([]string, 0, len(sorted))
	for _, c := range sorted {
		key := candidatePathKey(c.path)
		if seen[key] {
			continue
		}
		seen[key] = true
		paths = append(paths, c.path)
	}
	return paths
}

func candidatePathKey(path string) string {
	clean := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

// codexPackageVersion extracts numeric segments from OpenAI.Codex_<version>_...
// It returns nil when no path component carries a fully numeric dotted version.
func codexPackageVersion(path string) []int {
	const prefix = "openai.codex_"
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if len(part) <= len(prefix) || !strings.EqualFold(part[:len(prefix)], prefix) {
			continue
		}
		rest := part[len(prefix):]
		if i := strings.IndexByte(rest, '_'); i >= 0 {
			rest = rest[:i]
		}
		segments := strings.Split(rest, ".")
		nums := make([]int, 0, len(segments))
		valid := len(segments) > 0
		for _, seg := range segments {
			n, err := strconv.ParseUint(seg, 10, 31)
			if err != nil {
				valid = false
				break
			}
			nums = append(nums, int(n))
		}
		if valid {
			return nums
		}
	}
	return nil
}

func compareCodexVersions(a, b []int) int {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			if av > bv {
				return 1
			}
			return -1
		}
	}
	return 0
}
