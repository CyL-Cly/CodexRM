package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/internal/desktop"
)

const closeCodexDesktopMethod = "codexrm/desktop/close"

const (
	codexRetryMaxDelay         = 30 * time.Second
	codexRetryLogEveryAttempts = 5
	codexRetryLogInterval      = 60 * time.Second
	codexHealthyRunDuration    = 30 * time.Second
	codexFallbackMaxCandidates = 4
)

// Keep the first retries fast so brief Microsoft Store updates recover in seconds,
// then back off to avoid hammering a missing or locked Codex installation.
var codexRetrySchedule = []time.Duration{
	3 * time.Second,
	3 * time.Second,
	6 * time.Second,
	12 * time.Second,
	20 * time.Second,
}

func codexRetryDelay(failures int) time.Duration {
	if failures <= 0 {
		return codexRetrySchedule[0]
	}
	if failures <= len(codexRetrySchedule) {
		return codexRetrySchedule[failures-1]
	}
	return codexRetryMaxDelay
}

type codexRetryTracker struct {
	failures        int
	lastKey         string
	suppressed      int
	totalSuppressed int
	sinceLog        int
	lastLogAt       time.Time
}

func (t *codexRetryTracker) reset() {
	*t = codexRetryTracker{}
}

// recordFailure advances the backoff and decides whether this failure should be
// logged now or suppressed as an identical consecutive repeat.
func (t *codexRetryTracker) recordFailure(key string, now time.Time) (delay time.Duration, emit, reminder bool) {
	t.failures++
	t.sinceLog++
	delay = codexRetryDelay(t.failures)
	if t.lastKey != key || t.lastLogAt.IsZero() {
		t.lastKey = key
		t.suppressed = 0
		t.sinceLog = 0
		t.lastLogAt = now
		return delay, true, false
	}
	t.suppressed++
	t.totalSuppressed++
	if t.sinceLog >= codexRetryLogEveryAttempts || now.Sub(t.lastLogAt) >= codexRetryLogInterval {
		t.suppressed = 0
		t.sinceLog = 0
		t.lastLogAt = now
		return delay, true, true
	}
	return delay, false, false
}

func (t *codexRetryTracker) recovered() (string, bool) {
	failures, suppressed := t.failures, t.totalSuppressed
	t.reset()
	if failures == 0 {
		return "", false
	}
	msg := fmt.Sprintf("Codex CLI recovered after %d retries", failures)
	if failures == 1 {
		msg = "Codex CLI recovered after 1 retry"
	}
	if suppressed > 0 {
		msg += fmt.Sprintf(" (%d duplicate errors suppressed)", suppressed)
	}
	return msg, true
}

// codexStartupError carries an actionable status message while preserving the
// underlying launch/init cause for logs and errors.Is / errors.As.
type codexStartupError struct {
	err     error
	message string
	advice  string
}

func (e *codexStartupError) Error() string { return e.message }
func (e *codexStartupError) Unwrap() error { return e.err }

func newCodexStartupError(err error) error {
	if err == nil {
		return nil
	}
	var existing *codexStartupError
	if errors.As(err, &existing) {
		return err
	}
	switch {
	case isFileSharingViolation(err):
		return &codexStartupError{
			err:     err,
			message: fmt.Sprintf("Codex desktop may be updating and Codex CLI is temporarily locked by another process; CodexRM will retry automatically: %v", err),
			advice:  "Codex 桌面版可能正在更新，Codex 组件暂时被占用；CodexRM 会自动重试，请稍候",
		}
	case strings.Contains(strings.ToLower(err.Error()), "codex cli not found"):
		return &codexStartupError{
			err:     err,
			message: err.Error(),
			advice:  "未找到 Codex CLI（Codex 桌面版可能正在安装或更新）；CodexRM 会自动重试，也可通过 --codex 指定路径",
		}
	default:
		return &codexStartupError{
			err:     err,
			message: err.Error(),
			advice:  "Codex 暂时不可用，CodexRM 将自动重试：" + truncateRunes(err.Error(), 180),
		}
	}
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func isFileSharingViolation(err error) bool {
	if err == nil {
		return false
	}
	if runtime.GOOS == "windows" {
		// ERROR_SHARING_VIOLATION (32) and ERROR_LOCK_VIOLATION (33).
		if errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.Errno(33)) {
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"being used by another process",
		"in use by another process",
		"in use by another program",
		"another process has locked a portion of the file",
		"another program is using this file",
		"sharing violation",
		"lock violation",
		"error_sharing_violation",
		"error_lock_violation",
		"text file busy",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func isDefaultCodexExecutable(executable string) bool {
	return executable == "" || strings.EqualFold(executable, "codex") || strings.EqualFold(executable, "codex.exe")
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

// launchCodexDesktopCLI launches Codex via the standard resolver first. During a
// Store update the resolver may pick a stale or locked OpenAI.Codex_* package that
// passes os.Stat but fails fork/exec; in that case try other accessible package
// candidates (newest version first) before giving up until the next backoff retry.
func launchCodexDesktopCLI(ctx context.Context, executable, cwd string) (*appserver.Client, error) {
	app, err := appserver.Launch(ctx, executable, cwd)
	if err == nil || !isDefaultCodexExecutable(executable) || ctx.Err() != nil {
		return app, err
	}

	exclude := map[string]bool{}
	var roots []string
	roots = append(roots, codexWindowsAppsRoots(os.Getenv)...)
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && pathErr.Path != "" {
		exclude[candidatePathKey(pathErr.Path)] = true
		if root := findWindowsAppsRoot(pathErr.Path); root != "" {
			roots = append(roots, root)
		}
	}

	candidates := findAccessibleCodexCLIs(roots, func(path string) bool {
		return exclude[candidatePathKey(path)]
	}, probeCodexCLIAccessible)
	for i, candidate := range candidates {
		if i >= codexFallbackMaxCandidates || ctx.Err() != nil {
			break
		}
		fallbackApp, fallbackErr := appserver.Launch(ctx, candidate, cwd)
		if fallbackErr == nil {
			log.Printf("Using accessible Codex CLI candidate during fallback: %s", candidate)
			return fallbackApp, nil
		}
	}
	return nil, err
}

func candidatePathKey(path string) string {
	clean := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func codexWindowsAppsRoots(getenv func(string) string) []string {
	var roots []string
	for _, name := range []string{"ProgramW6432", "ProgramFiles", "ProgramFiles(x86)"} {
		if base := getenv(name); base != "" {
			roots = append(roots, filepath.Join(base, "WindowsApps"))
		}
	}
	if systemDrive := getenv("SystemDrive"); systemDrive != "" {
		base := systemDrive + string(filepath.Separator)
		roots = append(roots, filepath.Join(base, "Program Files", "WindowsApps"), filepath.Join(base, "WindowsApps"))
	}
	return dedupeStrings(roots)
}

func findWindowsAppsRoot(path string) string {
	dir := filepath.Clean(path)
	for {
		if strings.EqualFold(filepath.Base(dir), "windowsapps") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" {
			continue
		}
		key := v
		if runtime.GOOS == "windows" {
			key = strings.ToLower(v)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	return out
}

func collectCodexPackageCLIPaths(roots []string) []string {
	var paths []string
	for _, root := range dedupeStrings(roots) {
		for _, relative := range []string{
			filepath.Join("app", "resources", "codex.exe"),
			filepath.Join("resources", "codex.exe"),
		} {
			matches, _ := filepath.Glob(filepath.Join(root, "OpenAI.Codex_*", relative))
			paths = append(paths, matches...)
		}
	}
	return paths
}

func probeCodexCLIAccessible(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && info.Mode().IsRegular()
}

type codexCLICandidate struct {
	path    string
	version []int
	modTime time.Time
}

// findAccessibleCodexCLIs returns regular, readable package CLIs ordered by newest
// package version first. Missing, locked or excluded packages are skipped so a
// half-installed WindowsApps folder does not mask a usable sibling package.
func findAccessibleCodexCLIs(roots []string, exclude func(string) bool, accessible func(string) bool) []string {
	paths := collectCodexPackageCLIPaths(roots)
	candidates := make([]codexCLICandidate, 0, len(paths))
	for _, path := range paths {
		if exclude != nil && exclude(path) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if accessible != nil && !accessible(path) {
			continue
		}
		candidates = append(candidates, codexCLICandidate{path: path, version: codexPackageVersion(path), modTime: info.ModTime()})
	}
	return rankCodexCLICandidates(candidates)
}

func rankCodexCLICandidates(candidates []codexCLICandidate) []string {
	sorted := append([]codexCLICandidate(nil), candidates...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if cmp := compareCodexVersions(sorted[i].version, sorted[j].version); cmp != 0 {
			return cmp > 0
		}
		if !sorted[i].modTime.Equal(sorted[j].modTime) {
			return sorted[i].modTime.After(sorted[j].modTime)
		}
		return sorted[i].path < sorted[j].path
	})
	seen := map[string]bool{}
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
			n, err := strconv.Atoi(seg)
			if err != nil || n < 0 {
				valid = false
				break
			}
			nums = append(nums, n)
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

func (a *Agent) supportsCodexDesktopClose() bool {
	return !a.cfg.Mock && a.cfg.AppServerURL == "" && desktop.CanCloseCodex()
}

func (a *Agent) closeCodexDesktop(ctx context.Context, params map[string]any) (result struct {
	Closed bool `json:"closed"`
}, err error) {
	if len(params) != 0 {
		return result, &appserver.RPCError{Code: -32602, Message: "关闭桌面 Codex 不接受参数"}
	}
	if !a.supportsCodexDesktopClose() {
		return result, &appserver.RPCError{Code: -32601, Message: "此 Agent 不支持关闭桌面 Codex"}
	}
	if !a.desktopCloseMu.TryLock() {
		return result, errors.New("正在关闭桌面 Codex，请稍候")
	}
	defer a.desktopCloseMu.Unlock()
	result.Closed, err = desktop.CloseCodex(ctx, a.cfg.CodexPath)
	return result, err
}
