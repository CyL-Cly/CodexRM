package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
)

func TestCodexDesktopCloseRPC(t *testing.T) {
	for _, test := range []struct {
		name          string
		agent         *Agent
		kind, request string
		errorCode     int
		noReply       bool
	}{
		{"mock", &Agent{cfg: Config{Mock: true}}, protocol.ClientKindFull, `{"id":7,"method":"codexrm/desktop/close"}`, -32601, false},
		{"external app server", &Agent{cfg: Config{AppServerURL: "ws://example.test"}}, protocol.ClientKindFull, `{"id":7,"method":"codexrm/desktop/close"}`, -32601, false},
		{"robot", &Agent{}, protocol.ClientKindRobot, `{"id":7,"method":"codexrm/desktop/close"}`, -32602, false},
		{"no client-defined target", &Agent{}, protocol.ClientKindFull, `{"id":7,"method":"codexrm/desktop/close","params":{"pid":100}}`, -32602, false},
		{"notification", &Agent{}, protocol.ClientKindFull, `{"method":"codexrm/desktop/close"}`, 0, true},
		{"null ID", &Agent{}, protocol.ClientKindFull, `{"id":null,"method":"codexrm/desktop/close"}`, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var reply json.RawMessage
			call := func(out protocol.Envelope) error { reply = out.Message; return nil }
			test.agent.handle(t.Context(), nil, call, protocol.Envelope{ClientID: "client", ClientKind: test.kind, Message: json.RawMessage(test.request)}, nil)
			if test.noReply {
				if reply != nil {
					t.Fatalf("notification got a reply: %s", reply)
				}
				return
			}
			var response struct {
				ID    int
				Error *appserver.RPCError
			}
			if json.Unmarshal(reply, &response) != nil || response.ID != 7 || response.Error == nil || response.Error.Code != test.errorCode {
				t.Fatalf("reply = %s, want error %d", reply, test.errorCode)
			}
			if test.errorCode == -32601 || test.kind == protocol.ClientKindRobot {
				test.agent.handle(t.Context(), nil, call, protocol.Envelope{ClientID: "client", ClientKind: test.kind,
					Message: json.RawMessage(`{"id":8,"method":"codexrm/info"}`)}, nil)
				var info struct {
					Result struct{ CloseCodexDesktop, ForceCloseCodexDesktop bool }
				}
				if json.Unmarshal(reply, &info) != nil || info.Result.CloseCodexDesktop || info.Result.ForceCloseCodexDesktop {
					t.Fatalf("unexpected desktop close capability: %s", reply)
				}
			}
		})
	}
}

func TestCodexRetryDelaySchedule(t *testing.T) {
	want := []time.Duration{3 * time.Second, 3 * time.Second, 6 * time.Second, 12 * time.Second, 20 * time.Second,
		30 * time.Second, 30 * time.Second, 30 * time.Second}
	for failures := 1; failures <= len(want); failures++ {
		if got := codexRetryDelay(failures); got != want[failures-1] {
			t.Fatalf("codexRetryDelay(%d) = %s, want %s", failures, got, want[failures-1])
		}
	}
	if got := codexRetryDelay(0); got != 3*time.Second {
		t.Fatalf("codexRetryDelay(0) = %s, want 3s", got)
	}
}

func TestCodexRetryTrackerDedupReminderAndRecovery(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	t.Run("dedup identical and remind every five attempts", func(t *testing.T) {
		tracker := &codexRetryTracker{}
		d, emit, reminder := tracker.recordFailure("same error", t0)
		if !emit || reminder || d != 3*time.Second {
			t.Fatalf("first failure: delay=%s emit=%v reminder=%v", d, emit, reminder)
		}
		offsets := []time.Duration{3 * time.Second, 6 * time.Second, 12 * time.Second, 24 * time.Second, 44 * time.Second}
		for i, offset := range offsets {
			d, emit, reminder = tracker.recordFailure("same error", t0.Add(offset))
			if i < 4 {
				if emit {
					t.Fatalf("attempt %d should be suppressed", i+2)
				}
			} else if !emit || !reminder || d != 30*time.Second {
				t.Fatalf("attempt 6 reminder: delay=%s emit=%v reminder=%v", d, emit, reminder)
			}
		}
		if _, emit, _ = tracker.recordFailure("same error", t0.Add(74*time.Second)); emit {
			t.Fatal("attempt 7 right after reminder must be suppressed")
		}
	})

	t.Run("time based reminder after 60s", func(t *testing.T) {
		tracker := &codexRetryTracker{}
		tracker.recordFailure("same error", t0)
		if _, emit, _ := tracker.recordFailure("same error", t0.Add(59*time.Second)); emit {
			t.Fatal("59s repeat before 5 attempts should be suppressed")
		}
		if _, emit, reminder := tracker.recordFailure("same error", t0.Add(60*time.Second)); !emit || !reminder {
			t.Fatalf("60s repeat should emit reminder: emit=%v reminder=%v", emit, reminder)
		}
	})

	t.Run("changed error logs immediately without resetting backoff", func(t *testing.T) {
		tracker := &codexRetryTracker{}
		tracker.recordFailure("error A", t0)
		tracker.recordFailure("error A", t0.Add(3*time.Second))
		d, emit, reminder := tracker.recordFailure("error B", t0.Add(6*time.Second))
		if !emit || reminder || d != 6*time.Second {
			t.Fatalf("changed error: delay=%s emit=%v reminder=%v, want 6s true false", d, emit, reminder)
		}
		if _, emit, _ := tracker.recordFailure("error B", t0.Add(18*time.Second)); emit {
			t.Fatal("repeat of new error B should be deduplicated")
		}
	})

	t.Run("recovery message and backoff reset", func(t *testing.T) {
		tracker := &codexRetryTracker{}
		for i := 0; i < 4; i++ {
			tracker.recordFailure("missing cli", t0.Add(time.Duration(i)*3*time.Second))
		}
		line, ok := tracker.recovered()
		if !ok || !strings.Contains(line, "Codex CLI recovered after 4 retries") || !strings.Contains(line, "duplicate errors suppressed") {
			t.Fatalf("recovery = %q, %v", line, ok)
		}
		if d, emit, _ := tracker.recordFailure("missing cli", t0.Add(time.Minute)); d != 3*time.Second || !emit {
			t.Fatalf("after recovery backoff not reset: delay=%s emit=%v", d, emit)
		}

		one := &codexRetryTracker{}
		one.recordFailure("missing cli", t0)
		if line, ok := one.recovered(); !ok || !strings.Contains(line, "Codex CLI recovered after 1 retry") {
			t.Fatalf("single retry recovery = %q, %v", line, ok)
		}
		if _, ok := one.recovered(); ok {
			t.Fatal("clean start with zero failures must not log recovery")
		}
	})
}

func TestFileSharingViolationClassificationAndFriendlyMessage(t *testing.T) {
	lockedPath := `D:\Program Files\WindowsApps\OpenAI.Codex_26.1215.5372.0_x64__2p2nqsd0c76g0\app\resources\codex.exe`
	var lockErr error = errors.New("The process cannot access the file because it is being used by another process.")
	if runtime.GOOS == "windows" {
		lockErr = syscall.Errno(32)
	}
	base := &os.PathError{Op: "fork/exec", Path: lockedPath, Err: lockErr}
	wrapped := fmt.Errorf("start Codex (install Codex desktop or pass --codex): %w", base)
	if !isFileSharingViolation(wrapped) {
		t.Fatalf("expected sharing violation for %v", wrapped)
	}

	friendly := newCodexStartupError(wrapped)
	msg := friendly.Error()
	for _, want := range []string{"Codex desktop may be updating", "CodexRM will retry automatically", "26.1215.5372.0", "being used by another process"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("friendly error %q missing %q", msg, want)
		}
	}
	var pathErr *os.PathError
	if !errors.As(friendly, &pathErr) || pathErr.Path != lockedPath {
		t.Fatalf("wrapped cause not preserved via Unwrap: %v", pathErr)
	}
	if advice := connectionAdvice(friendly); !strings.Contains(advice, "更新") || !strings.Contains(advice, "自动重试") ||
		strings.Contains(advice, "无法连接远程服务器") {
		t.Fatalf("connectionAdvice = %q, want Codex update retry guidance", advice)
	}
	if again := newCodexStartupError(friendly); again != friendly {
		t.Fatal("codexStartupError wrapping must be idempotent")
	}

	for _, text := range []string{
		"fork/exec codex.exe: The process cannot access the file because it is being used by another process.",
		"ERROR_SHARING_VIOLATION",
		"error_lock_violation",
		"The process cannot access the file because another process has locked a portion of the file.",
		"The file is in use by another program",
		"another program is using this file, process cannot access",
	} {
		if !isFileSharingViolation(errors.New(text)) {
			t.Errorf("expected sharing violation for %q", text)
		}
	}
	if runtime.GOOS == "windows" {
		if !isFileSharingViolation(syscall.Errno(32)) || !isFileSharingViolation(syscall.Errno(33)) {
			t.Error("expected syscall.Errno(32/33) to classify as sharing violation on Windows")
		}
	}

	for _, err := range []error{
		errors.New("Codex CLI not found in Codex desktop installation or PATH; install Codex desktop or pass --codex"),
		errors.New("dial tcp 127.0.0.1:8080: connect: connection refused"),
		errors.New("permission denied"),
		os.ErrNotExist,
	} {
		if isFileSharingViolation(err) {
			t.Errorf("unexpected sharing violation for %v", err)
		}
	}

	missingErr := newCodexStartupError(errors.New("Codex CLI not found in Codex desktop installation or PATH; install Codex desktop or pass --codex"))
	if !strings.Contains(missingErr.Error(), "--codex") || !strings.Contains(connectionAdvice(missingErr), "--codex") {
		t.Fatalf("missing CLI guidance lost: %q / %q", missingErr.Error(), connectionAdvice(missingErr))
	}
}

func TestCodexWindowsAppsRootsAndVersionParsing(t *testing.T) {
	base := t.TempDir()
	pf := filepath.Join(base, "Program Files")
	pf86 := filepath.Join(base, "Program Files (x86)")
	env := map[string]string{
		"ProgramW6432":      pf,
		"ProgramFiles":      pf,
		"ProgramFiles(x86)": pf86,
	}
	roots := codexWindowsAppsRoots(func(k string) string { return env[k] })
	wantRoots := []string{filepath.Join(pf, "WindowsApps"), filepath.Join(pf86, "WindowsApps")}
	if !reflect.DeepEqual(roots, wantRoots) {
		t.Fatalf("deduped WindowsApps roots = %v, want %v", roots, wantRoots)
	}

	localRoot := filepath.Join(base, "Program Files", "WindowsApps")
	localPkg := filepath.Join(localRoot, "OpenAI.Codex_26.1218.6710.0_x64__2p2nqsd0c76g0", "app", "resources", "codex.exe")
	if got := findWindowsAppsRoot(localPkg); !strings.EqualFold(got, localRoot) {
		t.Fatalf("findWindowsAppsRoot(%q) = %q, want %q", localPkg, got, localRoot)
	}
	if runtime.GOOS == "windows" {
		pkgDir := `D:\Program Files\WindowsApps\OpenAI.Codex_26.1218.6710.0_x64__2p2nqsd0c76g0`
		cliPath := filepath.Join(pkgDir, "app", "resources", "codex.exe")
		if got := findWindowsAppsRoot(cliPath); !strings.EqualFold(got, `D:\Program Files\WindowsApps`) {
			t.Fatalf("findWindowsAppsRoot = %q", got)
		}
		if got := findWindowsAppsRoot(`C:\tools\codex.exe`); got != "" {
			t.Fatalf("unexpected WindowsApps root %q", got)
		}
	}
	if got := findWindowsAppsRoot(filepath.Join(base, "tools", "codex.exe")); got != "" {
		t.Fatalf("unexpected WindowsApps root %q", got)
	}
	cliPath := localPkg
	if got := codexPackageVersion(cliPath); !reflect.DeepEqual(got, []int{26, 1218, 6710, 0}) {
		t.Fatalf("codexPackageVersion = %v", got)
	}
	if got := codexPackageVersion(`C:\tools\codex.exe`); got != nil {
		t.Fatalf("non-package version = %v, want nil", got)
	}
	if compareCodexVersions([]int{26, 9, 0, 0}, []int{26, 1215, 5372, 0}) >= 0 ||
		compareCodexVersions([]int{26, 1218, 6710, 0}, []int{26, 1218, 6710}) != 0 ||
		compareCodexVersions([]int{27}, []int{26, 1218}) <= 0 {
		t.Fatal("numeric package version comparison failed")
	}
}

func TestRankCodexCLICandidatesPrefersNewestVersionOverModTime(t *testing.T) {
	root := filepath.Join(t.TempDir(), "WindowsApps")
	oldPath := filepath.Join(root, "OpenAI.Codex_26.1215.5372.0_x64__2p2nqsd0c76g0", "app", "resources", "codex.exe")
	newPath := filepath.Join(root, "OpenAI.Codex_26.1218.6710.0_x64__2p2nqsd0c76g0", "app", "resources", "codex.exe")
	got := rankCodexCLICandidates([]codexCLICandidate{
		{path: oldPath, version: codexPackageVersion(oldPath), modTime: time.Unix(2000, 0)},
		{path: newPath, version: codexPackageVersion(newPath), modTime: time.Unix(1000, 0)},
		{path: newPath, version: codexPackageVersion(newPath), modTime: time.Unix(1000, 0)},
	})
	if !reflect.DeepEqual(got, []string{newPath, oldPath}) {
		t.Fatalf("ranked candidates = %v, want newest version first and deduped", got)
	}
}

func TestFindAccessibleCodexCLIsSkipsMissingAndLockedPackages(t *testing.T) {
	root := filepath.Join(t.TempDir(), "WindowsApps")
	cliIn := func(pkg, rel string) string { return filepath.Join(root, pkg, rel, "codex.exe") }

	olderPkg := "OpenAI.Codex_26.1215.5372.0_x64__2p2nqsd0c76g0"
	newerPkg := "OpenAI.Codex_26.1218.6710.0_x64__2p2nqsd0c76g0"
	stagingPkg := "OpenAI.Codex_26.1219.100.0_x64__2p2nqsd0c76g0"
	fallbackPkg := "OpenAI.Codex_26.1214.100.0_x64__2p2nqsd0c76g0"

	olderCLI := cliIn(olderPkg, filepath.Join("app", "resources"))
	newerCLI := cliIn(newerPkg, filepath.Join("app", "resources"))
	fallbackCLI := cliIn(fallbackPkg, filepath.Join("resources"))
	missingCLI := cliIn(stagingPkg, filepath.Join("app", "resources"))

	for _, path := range []string{olderCLI, newerCLI, fallbackCLI} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("cli"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Give the older locked package a newer mtime to prove version ranking and lock probing win.
	future := time.Now().Add(24 * time.Hour)
	if err := os.Chtimes(olderCLI, future, future); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(missingCLI, 0o700); err != nil { // directory named codex.exe: not a regular file
		t.Fatal(err)
	}

	if !probeCodexCLIAccessible(newerCLI) || probeCodexCLIAccessible(missingCLI) || probeCodexCLIAccessible(missingCLI+".absent") {
		t.Fatal("probeCodexCLIAccessible did not classify regular vs missing/directory paths")
	}

	t.Run("accessible newest wins", func(t *testing.T) {
		got := findAccessibleCodexCLIs([]string{root}, nil, probeCodexCLIAccessible)
		want := []string{newerCLI, olderCLI, fallbackCLI}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("candidates = %v, want %v", got, want)
		}
	})

	t.Run("locked newest and excluded old are skipped", func(t *testing.T) {
		exclude := func(p string) bool { return filepath.Clean(p) == filepath.Clean(olderCLI) }
		accessible := func(p string) bool {
			// Simulate an exclusive installer lock on the newest package's exe.
			return filepath.Clean(p) != filepath.Clean(newerCLI) && probeCodexCLIAccessible(p)
		}
		got := findAccessibleCodexCLIs([]string{root}, exclude, accessible)
		if !reflect.DeepEqual(got, []string{fallbackCLI}) {
			t.Fatalf("fallback candidates = %v, want only %v", got, fallbackCLI)
		}
	})

	t.Run("all candidates inaccessible yields none", func(t *testing.T) {
		got := findAccessibleCodexCLIs([]string{root}, nil, func(string) bool { return false })
		if len(got) != 0 {
			t.Fatalf("expected no candidates when all locked, got %v", got)
		}
	})
}

func TestLaunchCodexDesktopCLIExplicitMissingPathPreservesCause(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-codex.exe")
	app, err := launchCodexDesktopCLI(t.Context(), missing, t.TempDir())
	if app != nil || err == nil {
		t.Fatalf("launch with missing explicit CLI = %v, %v; want error", app, err)
	}
	friendly := newCodexStartupError(err)
	var pathErr *os.PathError
	if !errors.As(friendly, &pathErr) {
		t.Fatalf("expected wrapped PathError cause, got %v", friendly)
	}
}
