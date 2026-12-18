// Package agyhistory reads the Antigravity CLI's per-conversation SQLite files.
package agyhistory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"

	_ "modernc.org/sqlite"
)

const (
	maxFiles        = 2048
	maxHistoryBytes = 2 << 20
	maxMessageBytes = 64 << 10
	maxPayload      = 8 << 20
	maxSteps        = 16384
)

var (
	ErrNotFound    = errors.New("Antigravity conversation not found in the configured workspace")
	ErrUnavailable = errors.New("cannot read Antigravity conversation files (check permissions and agy SQLite format)")
	sessionID      = regexp.MustCompile(`^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)
)

type Store struct{ dir, workspace string }

type inspectMode uint8

const (
	inspectList inspectMode = iota
	inspectRead
	inspectEmptyProbe
	inspectIdentity
)

var errNotEmpty = errors.New("conversation has a title or steps")

// EmptyProbe fails closed unless the exact conversation is an untitled root
// in the configured workspace with no recorded steps (including pending ones).
func (s *Store) EmptyProbe(ctx context.Context, id string) (bool, error) {
	_, _, err := s.inspect(ctx, id, inspectEmptyProbe)
	if errors.Is(err, errNotEmpty) {
		return false, nil
	}
	return err == nil, err
}

func New(dir, workspace string) (*Store, error) {
	if !filepath.IsAbs(dir) || !filepath.IsAbs(workspace) {
		return nil, errors.New("Antigravity history directory and workspace must be absolute")
	}
	return &Store{dir: filepath.Clean(dir), workspace: filepath.Clean(workspace)}, nil
}

func (s *Store) List(ctx context.Context) ([]acp.SessionInfo, error) {
	return s.list(ctx, false)
}

// Catalog includes verified empty roots so the adapter can restore first-turn drafts.
func (s *Store) Catalog(ctx context.Context) ([]acp.SessionInfo, error) { return s.list(ctx, true) }

func (s *Store) list(ctx context.Context, includeEmpty bool) ([]acp.SessionInfo, error) {
	entries := []acp.SessionInfo{}
	if err := s.checkDir(); errors.Is(err, os.ErrNotExist) {
		return entries, nil
	} else if err != nil {
		return nil, ErrUnavailable
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer dir.Close()
	candidates, unreadable, recognized := 0, 0, 0
	for {
		files, err := dir.ReadDir(128)
		if len(files) == 0 {
			if err != nil && err != io.EOF {
				return nil, ErrUnavailable
			}
			break
		}
		for _, f := range files {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			id, ok := strings.CutSuffix(f.Name(), ".db")
			if !ok || !sessionID.MatchString(id) || f.IsDir() || f.Type()&os.ModeSymlink != 0 {
				continue
			}
			candidates++
			if candidates > maxFiles {
				return nil, errors.New("Antigravity history file limit exceeded")
			}
			v, _, err := s.inspect(ctx, id, inspectList)
			switch {
			case err == nil:
				recognized++
				if !v.Empty || includeEmpty {
					entries = append(entries, v)
				}
			case errors.Is(err, ErrNotFound): // Another workspace, unfinished or deleted.
			default:
				unreadable++
			}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if unreadable != 0 && recognized == 0 {
		return nil, ErrUnavailable
	}
	return entries, nil
}

func (s *Store) Read(ctx context.Context, id string) ([]acp.HistoryTurn, error) {
	_, turns, err := s.inspect(ctx, id, inspectRead)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return turns, err
}

func (s *Store) checkDir() error {
	info, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return ErrUnavailable
	}
	return nil
}

func (s *Store) inspect(ctx context.Context, id string, mode inspectMode) (out acp.SessionInfo, outTurns []acp.HistoryTurn, outErr error) {
	var v acp.SessionInfo
	if !sessionID.MatchString(id) {
		return v, nil, ErrNotFound
	}
	if err := s.checkDir(); errors.Is(err, os.ErrNotExist) {
		return v, nil, ErrNotFound
	} else if err != nil {
		return v, nil, ErrUnavailable
	}
	path := filepath.Join(s.dir, id+".db")
	tx, stable, closeDB, modified, err := openRead(ctx, path)
	if err != nil {
		return v, nil, err
	}
	defer closeDB()
	defer func() {
		if outErr == nil && !stable() {
			outErr = ErrUnavailable
		}
	}()
	var matches int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM trajectory_meta WHERE cascade_id = ? AND trajectory_type = 4`, id).Scan(&matches); err != nil {
		return v, nil, ErrUnavailable
	}
	if matches != 1 {
		return v, nil, ErrNotFound
	}
	var meta []byte
	err = tx.QueryRowContext(ctx, `SELECT substr(data, 1, 65537) FROM trajectory_metadata_blob WHERE id = 'main'`).Scan(&meta)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil, ErrNotFound
	}
	if err != nil || len(meta) > 65536 {
		return v, nil, ErrUnavailable
	}
	workspace, err := bytesField(meta, 1)
	if err != nil {
		return v, nil, ErrUnavailable
	}
	uri, err := bytesField(workspace, 1)
	if err != nil {
		return v, nil, ErrUnavailable
	}
	root, err := bytesField(meta, 6)
	if err != nil {
		return v, nil, ErrUnavailable
	}
	if len(root) > 0 && string(root) != id {
		return v, nil, ErrNotFound
	} // child trajectory
	if len(root) == 0 || !sameWorkspace(string(uri), s.workspace) {
		return v, nil, ErrNotFound
	}
	// The newer CLI has a second index which includes delegation and workspace
	// membership. If there is a row, require the same single workspace there.
	title, err := s.summary(ctx, id)
	if err != nil {
		return v, nil, err
	}
	v = acp.SessionInfo{ID: id, Cwd: s.workspace, UpdatedAt: modified, Title: title}
	if mode == inspectIdentity {
		return v, nil, nil
	}
	if mode != inspectRead {
		if title != "" {
			if mode == inspectEmptyProbe {
				return v, nil, errNotEmpty
			}
			return v, nil, nil
		}
		var hasSteps bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM steps)`).Scan(&hasSteps); err != nil {
			return v, nil, ErrUnavailable
		}
		if mode == inspectEmptyProbe {
			if hasSteps {
				return v, nil, errNotEmpty
			}
			return v, nil, nil
		}
		if !hasSteps {
			v.Empty = true
			return v, nil, nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT idx, step_type, status, step_format, CASE WHEN length(step_payload) <= ? THEN step_payload END, coalesce(length(step_payload),0) FROM steps WHERE step_type = 14 AND status = 3 AND NOT has_subtrajectory ORDER BY idx LIMIT 16`, maxPayload)
		if err != nil {
			return v, nil, ErrUnavailable
		}
		defer rows.Close()
		for rows.Next() {
			_, _, text, err := readStep(rows)
			if err != nil {
				return v, nil, ErrUnavailable
			}
			if text != "" {
				v.Title = clip(text, 256)
				break
			}
		}
		if rows.Err() != nil {
			return v, nil, ErrUnavailable
		}
		return v, nil, nil
	}
	turns, err := readTurns(ctx, tx)
	if err != nil {
		return v, nil, ErrUnavailable
	}
	return v, turns, nil
}

// Open in read-only SQLite mode. On a protected mount with no WAL or SHM,
// SQLite cannot create those files; an immutable view is safe only if the
// sidecars stay absent and the database has not changed during our snapshot.
func openRead(ctx context.Context, path string) (*sql.Tx, func() bool, func(), time.Time, error) {
	var modified time.Time
	var main os.FileInfo
	wal, shm, journal := false, false, false
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			if suffix == "" {
				return nil, nil, nil, modified, ErrNotFound
			}
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, nil, nil, modified, ErrUnavailable
		}
		switch suffix {
		case "":
			main = info
		case "-wal":
			wal = true
		case "-shm":
			shm = true
		case "-journal":
			journal = true
		}
		if (suffix == "" || suffix == "-wal") && info.ModTime().After(modified) {
			modified = info.ModTime()
		}
	}
	p := filepath.ToSlash(path)
	if runtime.GOOS == "windows" && filepath.VolumeName(path) != "" && !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	query := "mode=ro&_pragma=busy_timeout%28500%29&_pragma=query_only%281%29&_pragma=trusted_schema%280%29"
	immutable := !wal && !shm && !journal
	if immutable {
		query += "&immutable=1"
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: query}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, nil, nil, modified, ErrUnavailable
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		db.Close()
		return nil, nil, nil, modified, ErrUnavailable
	}
	stable := func() bool {
		if !immutable {
			return true
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		latest, err := os.Lstat(path)
		return err == nil && os.SameFile(main, latest) && main.Size() == latest.Size() && main.ModTime().Equal(latest.ModTime())
	}
	return tx, stable, func() { tx.Rollback(); db.Close() }, modified, nil
}

func (s *Store) summary(ctx context.Context, id string) (string, error) {
	tx, stable, closeDB, _, err := openRead(ctx, filepath.Join(filepath.Dir(s.dir), "conversation_summaries.db"))
	if errors.Is(err, ErrNotFound) {
		return "", nil
	} // older CLI layout
	if err != nil {
		return "", err
	}
	defer closeDB()
	var title, uris, parent string
	var depth int
	err = tx.QueryRowContext(ctx, `SELECT substr(title,1,256), substr(workspace_uris,1,16385), parent_conversation_id, nesting_depth FROM conversation_summaries WHERE conversation_id = ?`, id).Scan(&title, &uris, &parent, &depth)
	if !stable() {
		return "", ErrUnavailable
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	} // summary can lag the main DB
	if err != nil {
		return "", ErrUnavailable
	}
	var workspaces []string
	if parent != "" || depth != 0 || len(uris) > 16384 || json.Unmarshal([]byte(uris), &workspaces) != nil || len(workspaces) != 1 || !sameWorkspace(workspaces[0], s.workspace) {
		return "", ErrNotFound
	}
	if !utf8.ValidString(title) {
		return "", ErrUnavailable
	}
	return clip(strings.TrimSpace(title), 256), nil
}
func sameWorkspace(uri, workspace string) bool {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Host != "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsRune(u.Path, 0) {
		return false
	}
	path := u.Path
	if runtime.GOOS == "windows" && len(path) >= 4 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(path), workspace)
	}
	return filepath.Clean(path) == workspace
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n])
}

func readStep(rows *sql.Rows) (idx, kind int, text string, err error) {
	var status, format, size int
	var data []byte
	if err = rows.Scan(&idx, &kind, &status, &format, &data, &size); err != nil {
		return
	}
	if format != 0 || idx < 0 || size == 0 {
		return idx, kind, "", ErrUnavailable
	}
	if size > maxPayload {
		return idx, kind, "", nil
	} // e.g. an image-only step
	payload, field := 19, 2
	if kind == 15 {
		payload, field = 20, 1
	}
	var inner, value []byte
	var envelopeKind, envelopeStatus uint64
	// The table's step kind/status must agree with the wire envelope.
	if err = scanWire(data, func(f int, v uint64, b []byte) {
		switch {
		case f == 1:
			envelopeKind = v
		case f == 4:
			envelopeStatus = v
		case f == payload:
			inner = b
		}
	}); err != nil || envelopeKind != uint64(kind) || envelopeStatus != uint64(status) || inner == nil {
		return idx, kind, "", ErrUnavailable
	}
	if value, err = bytesField(inner, field); err != nil || !utf8.Valid(value) {
		return idx, kind, "", ErrUnavailable
	}
	text = strings.TrimSpace(string(value))

	return idx, kind, clip(text, maxMessageBytes), nil
}

func readTurns(ctx context.Context, tx *sql.Tx) ([]acp.HistoryTurn, error) {
	rows, err := tx.QueryContext(ctx, `SELECT idx, step_type, status, step_format, CASE WHEN length(step_payload) <= ? THEN step_payload END, coalesce(length(step_payload),0) FROM steps WHERE NOT has_subtrajectory AND ((step_type = 14 AND status = 3) OR (step_type = 15 AND status = 3)) ORDER BY idx DESC LIMIT ?`, maxPayload, maxSteps)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []acp.HistoryTurn{}
	replies := make([]string, 0, 4)
	replySize, total := 0, 0
	for rows.Next() {
		idx, kind, text, err := readStep(rows)
		if err != nil {
			return nil, err
		}
		if kind == 15 {
			if text != "" && replySize < maxMessageBytes {
				text = clip(text, maxMessageBytes-replySize)
				if text != "" {
					replies = append(replies, text)
					replySize += len(text) + 2
				}
			}
			continue
		}
		if len(text)+replySize+total > maxHistoryBytes {
			break
		}
		slices.Reverse(replies)
		if text != "" || len(replies) != 0 {
			turns = append(turns, acp.HistoryTurn{StepID: strconv.Itoa(idx), User: text, Assistant: strings.Join(replies, "\n\n")})
			total += len(text) + replySize
		}
		replies, replySize = replies[:0], 0
		if len(turns) >= acp.HistoryMaxTurns {
			break
		}
	}
	slices.Reverse(turns)
	return turns, rows.Err()
}
