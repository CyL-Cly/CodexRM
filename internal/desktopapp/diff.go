package desktopapp

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
)

func (s *server) diff(w http.ResponseWriter, r *http.Request) {
	cwd, err := localDir(r.URL.Query().Get("cwd"))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	d, err := gitDiff(r.Context(), cwd)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	if !d.IsGitRepo && s.opts.Mock {
		d = sampleDiff(cwd)
	}
	respond(w, d)
}

func gitDiff(ctx context.Context, cwd string) (diffResult, error) {
	d := diffResult{Cwd: cwd, Files: []diffFile{}}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	// The existing runner uses exec.CommandContext, bounded output and Windows job objects.
	git := func(args ...string) (string, error) {
		flags := []string{"--no-pager", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.quotePath=false", "-c", "core.safecrlf=false"}
		out, err := appserver.RunBoundedCommand(ctx, "git", append(flags, args...), cwd, append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"), 8<<20)
		return string(out), err
	}
	status, err := git("status", "--porcelain=v1", "--branch", "-z", "--no-renames", "--", ".")
	if err != nil {
		if ctx.Err() != nil {
			return d, ctx.Err()
		}
		if strings.Contains(status, "not a git repository") {
			return d, nil
		}
		if errors.Is(err, appserver.ErrCommandOutputLimit) {
			return d, err
		}
		if status == "" {
			return d, nil
		}
		return d, errors.New("git status failed")
	}
	d.IsGitRepo = true
	records := strings.Split(status, "\x00")
	header := strings.TrimPrefix(records[0], "## ")
	unborn := strings.HasPrefix(header, "No commits yet on ") || strings.HasPrefix(header, "Initial commit on ")
	header = strings.TrimPrefix(strings.TrimPrefix(header, "No commits yet on "), "Initial commit on ")
	d.Branch, _, _ = strings.Cut(header, "...")
	for _, record := range records[1:] {
		if len(record) < 4 {
			continue
		}
		file := diffFile{Path: record[3:], Status: strings.TrimSpace(record[:2])}
		if file.Status == "??" {
			// Untracked paths may be directories, links or sensitive files.
			file.Patch = "Untracked path. Stage the file to preview its changes."
		}
		d.Files = append(d.Files, file)
	}
	if len(d.Files) == 0 {
		return d, nil
	}
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", "--patch"}
	revision := "HEAD"
	if unborn {
		// Compare the working tree once against Git's empty tree. Resolve its
		// ID in this repository's object format without writing an object.
		empty, err := git("hash-object", "-t", "tree", "--stdin")
		if err != nil {
			return d, errors.New("cannot determine the empty Git tree")
		}
		revision = strings.TrimSpace(empty)
	}
	byPath := make(map[string]*diffFile)
	for i := range d.Files {
		byPath[d.Files[i].Path] = &d.Files[i]
	}
	patch, err := git(append(args, revision, "--", ".")...)
	if err != nil {
		return d, errors.New("git diff failed or exceeded the 8 MiB limit")
	}
	for _, part := range strings.Split("\n"+patch, "\ndiff --git ")[1:] {
		header, _, _ := strings.Cut(part, "\n")
		// With renames disabled both sides have the same path, even for additions/deletions.
		var path string
		if strings.HasPrefix(header, `"`) {
			quoted, err := strconv.QuotedPrefix(header)
			if err != nil {
				continue
			}
			path, _ = strconv.Unquote(quoted)
		} else if len(header) > 1 {
			path = header[:(len(header)-1)/2]
		}
		f := byPath[strings.TrimPrefix(path, "a/")]
		if f == nil {
			continue
		}
		f.Patch = "diff --git " + part
		f.Additions, f.Deletions = lineCounts(part)
	}
	return d, nil
}

func lineCounts(patch string) (added, removed int) {
	inHunk := false
	for line := range strings.SplitSeq(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case inHunk && strings.HasPrefix(line, "+"):
			added++
		case inHunk && strings.HasPrefix(line, "-"):
			removed++
		}
	}
	return
}

func sampleDiff(cwd string) diffResult {
	files := []diffFile{
		{Path: "src/welcome.ts", Status: "M", Patch: `diff --git a/src/welcome.ts b/src/welcome.ts
--- a/src/welcome.ts
+++ b/src/welcome.ts
@@ -1,3 +1,5 @@
-export function welcome() {
-  return "Hello";
+export function welcome(name: string) {
+  const user = name.trim();
+  if (!user) return "Welcome to CodexRM";
+  return "Welcome back, " + user;
 }
`},
		{Path: "tests/welcome.test.ts", Status: "A", Patch: `diff --git a/tests/welcome.test.ts b/tests/welcome.test.ts
new file mode 100644
--- /dev/null
+++ b/tests/welcome.test.ts
@@ -0,0 +1,6 @@
+import { welcome } from "../src/welcome";
+
+test("greets the current user", () => {
+  expect(welcome("Ada")).toBe("Welcome back, Ada");
+  expect(welcome(" ")).toBe("Welcome to CodexRM");
+});
`},
	}
	for i := range files {
		files[i].Additions, files[i].Deletions = lineCounts(files[i].Patch)
	}
	return diffResult{Cwd: cwd, IsGitRepo: true, Branch: "demo/welcome", Files: files}
}
