package appserver

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestResolveCodexExecutableFromDesktopInstall(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", filepath.Join(root, "empty-path"))
	t.Setenv("LOCALAPPDATA", filepath.Join(root, "local"))
	t.Setenv("ProgramFiles", filepath.Join(root, "program-files"))
	t.Setenv("ProgramW6432", "")
	t.Setenv("ProgramFiles(x86)", "")
	t.Setenv("SystemDrive", "")
	want := filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Codex", "resources", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(want), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("cli"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := resolveCodexExecutableFrom("", codexDesktopCandidates)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("resolved %q, want %q", got, want)
	}
}

func TestResolveCodexExecutableFromStorePackage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", filepath.Join(root, "empty-path"))
	t.Setenv("LOCALAPPDATA", filepath.Join(root, "local"))
	programFiles := filepath.Join(root, "program-files")
	t.Setenv("ProgramFiles", programFiles)
	t.Setenv("ProgramW6432", "")
	t.Setenv("ProgramFiles(x86)", "")
	t.Setenv("SystemDrive", "")
	want := filepath.Join(programFiles, "WindowsApps", "OpenAI.Codex_1.0_x64__test", "app", "resources", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(want), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("cli"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := resolveCodexExecutableFrom("codex", func() []string {
		return codexDesktopPackageCandidates([]string{filepath.Join(programFiles, "WindowsApps")})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("resolved %q, want %q", got, want)
	}
}

func TestResolveCodexExecutablePreservesExplicitPath(t *testing.T) {
	want := filepath.Join(t.TempDir(), "custom-codex.exe")
	got, err := resolveCodexExecutableFrom(want, func() []string {
		t.Fatal("desktop discovery must not override an explicit executable")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("resolved %q, want %q", got, want)
	}
}

func TestResolveCodexExecutablePrefersDesktopBeforePATH(t *testing.T) {
	root := t.TempDir()
	pathCLI := filepath.Join(root, "codex")
	if runtime.GOOS == "windows" {
		pathCLI += ".exe"
		t.Setenv("PATHEXT", ".EXE")
	}
	if err := os.WriteFile(pathCLI, []byte("cli on PATH"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	desktopCLI := filepath.Join(root, "resources", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(desktopCLI), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(desktopCLI, []byte("desktop cli"), 0700); err != nil {
		t.Fatal(err)
	}
	names := []string{"", "codex"}
	if runtime.GOOS == "windows" {
		names = append(names, "codex.exe", "Codex.EXE")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			got, err := resolveCodexExecutableFrom(name, func() []string { return []string{desktopCLI} })
			if err != nil || got != desktopCLI {
				t.Fatalf("resolved %q, %v; want desktop CLI %q", got, err, desktopCLI)
			}
		})
	}
	got, err := resolveCodexExecutableFrom("codex", func() []string { return []string{root, desktopCLI + ".missing"} })
	if err != nil || got != pathCLI {
		t.Fatalf("resolved %q, %v; want PATH fallback %q", got, err, pathCLI)
	}
}

func TestResolveCodexExecutableFromOtherStoreVolume(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"ProgramW6432", "ProgramFiles", "ProgramFiles(x86)", "SystemDrive"} {
		t.Setenv(name, "")
	}
	t.Setenv("PATH", filepath.Join(root, "empty-path"))
	oldCLI := filepath.Join(root, "WindowsApps", "OpenAI.Codex_1.0_x64__test", "app", "resources", "codex.exe")
	want := filepath.Join(root, "WindowsApps", "OpenAI.Codex_2.0_x64__test", "resources", "codex.exe")
	for i, path := range []string{oldCLI, want} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("cli"), 0700); err != nil {
			t.Fatal(err)
		}
		modified := time.Unix(int64(i+1), 0)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	got, err := resolveCodexExecutableFrom("", func() []string {
		return codexDesktopPackageCandidates(codexDesktopPackageRoots([]string{root}))
	})
	if err != nil || got != want {
		t.Fatalf("resolved %q, %v; want latest desktop CLI %q", got, err, want)
	}
}

func TestResolveCodexExecutableReportsMissingDesktop(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	got, err := resolveCodexExecutableFrom("")
	if got != "" || err == nil || !strings.Contains(err.Error(), "Codex desktop") || !strings.Contains(err.Error(), "--codex") {
		t.Fatalf("resolved %q, %v; want desktop installation guidance", got, err)
	}
}

func TestCodexPackageVersionAndCompare(t *testing.T) {
	cases := []struct {
		path string
		want []int
	}{
		{`D:\Program Files\WindowsApps\OpenAI.Codex_26.1218.6710.0_x64__2p2nqsd0c76g0\app\resources\codex.exe`, []int{26, 1218, 6710, 0}},
		{`/mnt/c/Program Files/WindowsApps/openai.codex_9.10.1_x86__abc/resources/codex.exe`, []int{9, 10, 1}},
		{`/opt/OpenAI.Codex_1.2_x64__test/app/resources/codex.exe`, []int{1, 2}},
		{`C:\tools\codex.exe`, nil},
		{`D:\WindowsApps\OpenAI.Codex_beta_x64__test\app\resources\codex.exe`, nil},
		{`D:\WindowsApps\OpenAI.Codex_1.2rc1_x64__test\app\resources\codex.exe`, nil},
		{`D:\WindowsApps\OpenAI.Codex__x64__test\app\resources\codex.exe`, nil},
		{`D:\WindowsApps\OpenAI.Codex_-1.0_x64__test\app\resources\codex.exe`, nil},
		{`D:\WindowsApps\OpenAI.Codex_99999999999999999999.1_x64__test\app\resources\codex.exe`, nil},
	}
	for _, tc := range cases {
		if got := codexPackageVersion(tc.path); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("codexPackageVersion(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	if compareCodexVersions([]int{26, 9, 0, 0}, []int{26, 1215, 5372, 0}) >= 0 {
		t.Fatal("numeric compare must order 26.9 below 26.1215 (not lexicographic)")
	}
	if compareCodexVersions([]int{1, 2}, []int{1, 2, 0, 0}) != 0 {
		t.Fatal("missing trailing segments should compare as zero")
	}
	if compareCodexVersions([]int{27}, []int{26, 1218}) <= 0 {
		t.Fatal("27 must exceed 26.1218")
	}
}

func writeFakePackageCLI(t *testing.T, root, pkg, rel string, mod time.Time) string {
	t.Helper()
	p := filepath.Join(root, pkg, rel, "codex.exe")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCodexDesktopPackageCandidatesRanksVersionOverModTime(t *testing.T) {
	root := filepath.Join(t.TempDir(), "WindowsApps")
	base := time.Unix(1_700_000_000, 0)
	// Newest version, oldest mtime.
	newest := writeFakePackageCLI(t, root, "OpenAI.Codex_26.1218.6710.0_x64__2p2nqsd0c76g0", filepath.Join("app", "resources"), base.Add(-10*time.Hour))
	// Older version, newest mtime.
	olderNewMtime := writeFakePackageCLI(t, root, "OpenAI.Codex_26.1215.5372.0_x64__2p2nqsd0c76g0", filepath.Join("app", "resources"), base.Add(2*time.Hour))
	// Version that sorts higher lexicographically ("26.9" > "26.1") but is numerically older, with fresh mtime.
	dotNine := writeFakePackageCLI(t, root, "OpenAI.Codex_26.9.0.0_x64__2p2nqsd0c76g0", "resources", base.Add(time.Hour))

	got := codexDesktopPackageCandidates([]string{root, root}) // duplicate roots must dedupe
	want := []string{newest, olderNewMtime, dotNine}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates =\n%q\nwant\n%q", got, want)
	}

	// Verify resolution end-to-end through resolveCodexExecutableFrom with inverted mtimes.
	t.Setenv("PATH", t.TempDir())
	resolved, err := resolveCodexExecutableFrom("", func() []string {
		return codexDesktopPackageCandidates([]string{root})
	})
	if err != nil || resolved != newest {
		t.Fatalf("resolved %q, %v; want %q", resolved, err, newest)
	}
}

func TestCodexDesktopPackageCandidatesTieAndParseFallbackUsesModTime(t *testing.T) {
	root := filepath.Join(t.TempDir(), "WindowsApps")
	base := time.Unix(1_700_000_000, 0)

	t.Run("tied numeric version uses mtime", func(t *testing.T) {
		sub := filepath.Join(root, "tie")
		older := writeFakePackageCLI(t, sub, "OpenAI.Codex_5.0.0_x64__a", filepath.Join("app", "resources"), base)
		newer := writeFakePackageCLI(t, sub, "OpenAI.Codex_5.0.0.0_x64__b", filepath.Join("app", "resources"), base.Add(time.Minute))
		got := codexDesktopPackageCandidates([]string{sub})
		want := []string{newer, older}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("tie candidates = %q, want %q", got, want)
		}
	})

	t.Run("unparseable versions fall back to mtime", func(t *testing.T) {
		sub := filepath.Join(root, "unparseable")
		older := writeFakePackageCLI(t, sub, "OpenAI.Codex_alpha_x64__a", filepath.Join("app", "resources"), base)
		newer := writeFakePackageCLI(t, sub, "OpenAI.Codex_beta_x64__b", filepath.Join("app", "resources"), base.Add(time.Minute))
		got := codexDesktopPackageCandidates([]string{sub})
		want := []string{newer, older}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("unparseable candidates = %q, want %q", got, want)
		}
	})
}

func TestCodexDesktopPackageCandidatesSkipInaccessibleAndNonRegular(t *testing.T) {
	root := filepath.Join(t.TempDir(), "WindowsApps")
	base := time.Unix(1_700_000_000, 0)

	// Newest package is a directory named codex.exe -> non-regular, skipped by real probe.
	dirPkg := filepath.Join(root, "OpenAI.Codex_26.1219.100.0_x64__test", "app", "resources", "codex.exe")
	if err := os.MkdirAll(dirPkg, 0o700); err != nil {
		t.Fatal(err)
	}
	// Second-newest package will be treated as exclusively locked by the Store installer.
	lockedPkg := writeFakePackageCLI(t, root, "OpenAI.Codex_26.1218.6710.0_x64__test", filepath.Join("app", "resources"), base.Add(time.Hour))
	// Older usable package, including its legacy resources\ layout on one entry.
	olderPkg := writeFakePackageCLI(t, root, "OpenAI.Codex_26.1215.5372.0_x64__test", "resources", base)

	// Real probe skips the directory package even without simulated locks.
	if got, want := codexDesktopPackageCandidates([]string{root}), []string{lockedPkg, olderPkg}; !reflect.DeepEqual(got, want) {
		t.Fatalf("real probe candidates = %q, want %q", got, want)
	}

	// Simulated exclusive sharing lock on the newest regular file skips it too.
	injectedProbe := func(path string) (os.FileInfo, bool) {
		if filepath.Clean(path) == filepath.Clean(lockedPkg) {
			return nil, false
		}
		return probeCodexExecutable(path)
	}
	got := codexDesktopPackageCandidatesWith([]string{root}, injectedProbe)
	if want := []string{olderPkg}; !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates with locked newest = %q, want %q", got, want)
	}

	// Desktop source resolution also skips non-regular and missing entries before a usable one.
	t.Setenv("PATH", t.TempDir())
	usable := writeFakePackageCLI(t, root, "OpenAI.Codex_1.0_x64__src", "resources", base)
	resolved, err := resolveCodexExecutableFrom("codex", func() []string {
		return []string{dirPkg, filepath.Join(root, "missing", "codex.exe"), usable}
	})
	if err != nil || resolved != usable {
		t.Fatalf("resolveCodexExecutableFrom = %q, %v; want %q", resolved, err, usable)
	}
}

func TestProbeCodexExecutablePermissionDeniedWhenSupported(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0000 does not deny owner reads on this platform/user")
	}
	root := filepath.Join(t.TempDir(), "WindowsApps")
	p := filepath.Join(root, "OpenAI.Codex_1.0_x64__test", "app", "resources", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, ok := probeCodexExecutable(p); ok {
		t.Fatal("unreadable file accepted by probeCodexExecutable")
	}
	if got := codexDesktopPackageCandidates([]string{root}); len(got) != 0 {
		t.Fatalf("unreadable package candidate listed: %v", got)
	}
}

func TestRankedRegisteredCodexDesktopCLIsOrder(t *testing.T) {
	// Pure ranking order check using the version comparator used for registered paths.
	base := time.Unix(1_700_000_000, 0)
	ranked := rankCodexPackageCandidates([]codexPackageCandidate{
		{path: `D:\WindowsApps\OpenAI.Codex_26.1215.5372.0_x64__a\app\resources\codex.exe`, version: []int{26, 1215, 5372, 0}, modTime: base.Add(time.Hour)},
		{path: `D:\WindowsApps\OpenAI.Codex_26.1218.6710.0_x64__a\app\resources\codex.exe`, version: []int{26, 1218, 6710, 0}, modTime: base},
		{path: `D:\WindowsApps\OpenAI.Codex_26.1218.6710.0_x64__a\resources\codex.exe`, version: []int{26, 1218, 6710, 0}, modTime: base},
	})
	want := []string{
		`D:\WindowsApps\OpenAI.Codex_26.1218.6710.0_x64__a\app\resources\codex.exe`,
		`D:\WindowsApps\OpenAI.Codex_26.1218.6710.0_x64__a\resources\codex.exe`,
		`D:\WindowsApps\OpenAI.Codex_26.1215.5372.0_x64__a\app\resources\codex.exe`,
	}
	if !reflect.DeepEqual(ranked, want) {
		t.Fatalf("ranked registered paths = %q, want %q", ranked, want)
	}
}

func TestResolveCodexExecutableOnHostDesktop(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("WindowsApps resolver only applies on Windows")
	}
	if len(runningCodexDesktopCLIs()) == 0 && len(registeredCodexDesktopCLIs()) == 0 {
		t.Skip("Codex desktop is not installed on this machine")
	}
	got, err := resolveCodexExecutable("")
	if err != nil {
		t.Fatalf("resolveCodexExecutable on installed desktop: %v", err)
	}
	if _, ok := probeCodexExecutable(got); !ok {
		t.Fatalf("resolved path is not an accessible regular executable: %q", got)
	}
	t.Logf("real resolveCodexExecutable() = %s", got)

	// Also exercise the package registry and package-directory sources directly.
	pkgResolved, pkgErr := resolveCodexExecutableFrom("codex",
		rankedRegisteredCodexDesktopCLIs,
		func() []string {
			return codexDesktopPackageCandidates(codexDesktopPackageRoots(codexDesktopDriveRoots()))
		},
	)
	t.Logf("package-source resolution = %q (err=%v)", pkgResolved, pkgErr)
	if pkgErr != nil {
		t.Fatalf("package source resolution failed on installed desktop: %v", pkgErr)
	}
	if !strings.Contains(strings.ToLower(pkgResolved), `openai.codex_`) || !strings.HasSuffix(strings.ToLower(pkgResolved), `app\resources\codex.exe`) {
		t.Fatalf("package source resolved unexpected path: %q", pkgResolved)
	}
	if _, ok := probeCodexExecutable(pkgResolved); !ok {
		t.Fatalf("package source resolved inaccessible path: %q", pkgResolved)
	}
}
