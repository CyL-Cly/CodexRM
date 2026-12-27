package agyhistory

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	first = "0a000000-0000-0000-0000-000000000001"
	other = "0a000000-0000-0000-0000-000000000002"
	child = "0a000000-0000-0000-0000-000000000003"
)

func fileURI(path string) string {
	n := filepath.ToSlash(path)
	if !strings.HasPrefix(n, "/") {
		n = "/" + n
	}
	return (&url.URL{Scheme: "file", Path: n}).String()
}
func packed(field uint64, value []byte) []byte {
	var b []byte
	b = binary.AppendUvarint(b, field<<3|2)
	b = binary.AppendUvarint(b, uint64(len(value)))
	return append(b, value...)
}
func statement(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}
func fixture(t *testing.T, dir, id, workspace string) *sql.DB {
	t.Helper()
	path := filepath.Join(dir, id+".db")
	db, err := sql.Open("sqlite", fileURI(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	statement(t, db, `PRAGMA journal_mode=WAL;
 CREATE TABLE trajectory_meta(trajectory_id text primary key,cascade_id text,trajectory_type integer,source integer);
 CREATE TABLE steps(idx integer primary key,step_type integer,status integer,has_subtrajectory integer,step_format integer,step_payload blob);
 CREATE TABLE trajectory_metadata_blob(id text primary key,data blob);
 `)
	statement(t, db, `INSERT INTO trajectory_meta VALUES('trajectory',?,4,1)`, id)
	meta := append(packed(1, packed(1, []byte(fileURI(workspace)))), packed(6, []byte(id))...)
	statement(t, db, `INSERT INTO trajectory_metadata_blob VALUES('main',?)`, meta)
	return db
}
func step(t *testing.T, db *sql.DB, idx, kind, status int, message string) {
	t.Helper()
	field, body := uint64(19), packed(2, []byte(message))
	if kind == 15 {
		field = 20
		body = append(packed(1, []byte(message)), packed(3, []byte("DO NOT IMPORT THINKING"))...)
	}
	p := []byte{1 << 3, byte(kind), 4 << 3, byte(status)}
	p = append(p, packed(field, body)...)
	statement(t, db, `INSERT INTO steps VALUES(?,?,?,0,0,?)`, idx, kind, status, p)
}

func TestReadWorkspaceWALAndSocket(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "conversations")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(parent, "workspace with # and hanzi")
	store, _ := New(root, workspace)
	db := fixture(t, root, first, workspace)
	foreign := fixture(t, root, other, workspace+"-neighbor")
	delegated := fixture(t, root, child, workspace)
	step(t, foreign, 0, 14, 3, "not allowed")
	step(t, delegated, 0, 14, 3, "not allowed")
	step(t, db, 0, 14, 3, "question")
	step(t, db, 1, 15, 3, "answer one")
	step(t, db, 3, 15, 3, "answer two")
	step(t, db, 4, 15, 1, "do not include pending answer")
	step(t, db, 5, 14, 3, "next question")
	// All inserted rows are still visible through the active WAL.
	if _, err := os.Stat(filepath.Join(root, first+".db-wal")); err != nil {
		t.Fatal(err)
	}
	summary, err := sql.Open("sqlite", fileURI(filepath.Join(parent, "conversation_summaries.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer summary.Close()
	statement(t, summary, `CREATE TABLE conversation_summaries(conversation_id text primary key,title text,workspace_uris text,parent_conversation_id text,nesting_depth integer)`)
	uris, _ := json.Marshal([]string{fileURI(workspace)})
	statement(t, summary, `INSERT INTO conversation_summaries VALUES(?,'Native title',?,'',0),(?,'Delegated',?,?,1)`, first, string(uris), child, string(uris), first)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entries, err := store.List(ctx)
	if err != nil || len(entries) != 1 || entries[0].ID != first || entries[0].Title != "Native title" {
		t.Fatalf("bad list: %v %v", entries, err)
	}
	for _, id := range []string{other, child, "../conversation_summaries"} {
		if _, err := store.Read(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("out-of-scope read %q: %v", id, err)
		}
	}
	turns, err := store.Read(ctx, first)
	if err != nil || len(turns) != 2 || turns[0].StepID != "0" || turns[0].User != "question" || turns[0].Assistant != "answer one\n\nanswer two" || turns[1].Assistant != "" {
		t.Fatalf("wrong turns: %v %v", turns, err)
	}

	sock := filepath.Join(parent, "history.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Logf("Unix sockets unavailable: %v", err)
		return
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(3 * time.Second))
			err = Serve(ctx, store, c, c)
		}
		done <- err
	}()
	result, err := Socket(sock).Read(ctx, first)
	if err != nil || len(result) != len(turns) {
		t.Fatal("history helper failed", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBoundsAndStableStepID(t *testing.T) {
	root := t.TempDir()
	store, _ := New(root, root)
	db := fixture(t, root, first, root)
	for i := 0; i < 145; i++ {
		step(t, db, i, 14, 3, fmt.Sprintf("question %d", i))
	}
	turns, err := store.Read(context.Background(), first)
	if err != nil || len(turns) != 128 || turns[0].StepID != "17" || turns[127].StepID != "144" {
		t.Fatal("turns not bounded or stable", err, len(turns))
	}
	step(t, db, 145, 15, 3, strings.Repeat("\u4f60", maxMessageBytes))
	turns, err = store.Read(context.Background(), first)
	if err != nil || len(turns) == 0 {
		t.Fatal(err)
	}
	last := turns[len(turns)-1]
	if last.StepID != "144" || len(last.Assistant) > maxMessageBytes || !utf8.ValidString(last.Assistant) {
		t.Fatal("text bound must preserve rune boundaries")
	}
}

func TestListSkipsOnlyUntitledConversationsWithoutSteps(t *testing.T) {
	root := t.TempDir()
	store, _ := New(root, root)
	blank := fixture(t, root, first, root)
	pending := fixture(t, root, other, root)
	step(t, pending, 0, 14, 1, "not completed")
	fixture(t, root, child, root+"-foreign")
	ctx := context.Background()
	entries, err := store.List(ctx)
	if err != nil || len(entries) != 1 || entries[0].ID != other {
		t.Fatalf("unexpected history catalog: %v %v", entries, err)
	}
	all, err := store.Catalog(ctx)
	if err != nil || len(all) != 2 {
		t.Fatal("wrong catalog", all, err)
	}
	for _, entry := range all {
		if entry.Empty != (entry.ID == first) {
			t.Fatal("draft marker mismatch", entry)
		}
	}
	if empty, err := store.EmptyProbe(ctx, first); !empty || err != nil {
		t.Fatalf("probe session not recognized: %v %v", empty, err)
	}
	if empty, err := store.EmptyProbe(ctx, other); empty || err != nil {
		t.Fatalf("a pending user message must prevent cleanup: %v %v", empty, err)
	}
	if empty, err := store.EmptyProbe(ctx, child); empty || !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign session must not qualify: %v %v", empty, err)
	}
	step(t, blank, 0, 14, 3, "first user message")
	entries, err = store.List(ctx)
	if err != nil || len(entries) != 2 {
		t.Fatalf("conversation did not appear after the first message: %v %v", entries, err)
	}
}

func varintField(field, value uint64) []byte {
	b := binary.AppendUvarint(nil, field<<3)
	return binary.AppendUvarint(b, value)
}

func usageFixture(t *testing.T, dir, id, rootID, workspace string) *sql.DB {
	t.Helper()
	path := filepath.Join(dir, id+".db")
	db, err := sql.Open("sqlite", fileURI(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	statement(t, db, `PRAGMA journal_mode=WAL;
 CREATE TABLE trajectory_meta(trajectory_id text primary key,cascade_id text,trajectory_type integer,source integer);
 CREATE TABLE steps(idx integer primary key,step_type integer,status integer,has_subtrajectory integer,step_format integer,step_payload blob,metadata blob);
 CREATE TABLE trajectory_metadata_blob(id text primary key,data blob);
 `)
	statement(t, db, `INSERT INTO trajectory_meta VALUES('trajectory',?,4,1)`, id)
	var meta []byte
	if workspace != "" {
		meta = append(meta, packed(1, packed(1, []byte(fileURI(workspace))))...)
	}
	meta = append(meta, packed(6, []byte(rootID))...)
	statement(t, db, `INSERT INTO trajectory_metadata_blob VALUES('main',?)`, meta)
	return db
}

func stepUsage(t *testing.T, db *sql.DB, idx, kind, status int, input, output, cached, thinking, response uint64) {
	t.Helper()
	var usage []byte
	for _, pair := range [][2]uint64{{2, input}, {3, output}, {5, cached}, {9, thinking}, {10, response}} {
		if pair[1] != 0 {
			usage = append(usage, varintField(pair[0], pair[1])...)
		}
	}
	meta := packed(9, usage)
	statement(t, db, `INSERT INTO steps VALUES(?,?,?,0,0,NULL,?)`, idx, kind, status, meta)
}

func TestUsageAndSocket(t *testing.T) {
	parent := t.TempDir()
	rootDir := filepath.Join(parent, "conversations")
	if err := os.Mkdir(rootDir, 0700); err != nil {
		t.Fatal(err)
	}
	emptyStore, _ := New(filepath.Join(parent, "missing"), parent)
	if empty, err := emptyStore.Usage(context.Background()); err != nil || len(empty) != 0 {
		t.Fatalf("missing history dir must return empty usage: %v %v", empty, err)
	}

	const (
		rootWithChild = "0b000000-0000-0000-0000-000000000001"
		rootZeroChild = "0b000000-0000-0000-0000-000000000002"
		childSameWS   = "0b000000-0000-0000-0000-000000000003"
		childNoURI    = "0b000000-0000-0000-0000-000000000004"
		foreignRoot   = "0b000000-0000-0000-0000-000000000005"
		foreignChild  = "0b000000-0000-0000-0000-000000000006"
		orphanChild   = "0b000000-0000-0000-0000-000000000007"
		missingRoot   = "0b000000-0000-0000-0000-000000000099"
	)
	workspace := filepath.Join(parent, "ws")
	store, _ := New(rootDir, workspace)

	r1 := usageFixture(t, rootDir, rootWithChild, rootWithChild, workspace)
	// f3 == f9 + f10: verify thinking/response are not double-counted.
	stepUsage(t, r1, 1, 15, 3, 1000, 300, 2000, 100, 200)
	// status=7 cancelled/failed step and step_type=23 compaction step both count.
	stepUsage(t, r1, 2, 15, 7, 10, 0, 20, 0, 0)
	stepUsage(t, r1, 3, 23, 3, 50, 25, 100, 5, 20)
	// Unrelated tool step must be ignored.
	stepUsage(t, r1, 4, 132, 3, 99999, 99999, 99999, 0, 0)

	// Root with zero own tokens still receives its verified child's tokens.
	usageFixture(t, rootDir, rootZeroChild, rootZeroChild, workspace)

	// Child with matching URI and >64 KiB metadata blob rolls into rootWithChild.
	c1 := usageFixture(t, rootDir, childSameWS, rootWithChild, workspace)
	largeMeta := append(packed(1, packed(1, []byte(fileURI(workspace)))), packed(4, make([]byte, 80<<10))...)
	largeMeta = append(largeMeta, packed(6, []byte(rootWithChild))...)
	statement(t, c1, `UPDATE trajectory_metadata_blob SET data = ? WHERE id = 'main'`, largeMeta)
	stepUsage(t, c1, 1, 15, 3, 7, 3, 10, 1, 2)

	// Child without URI rolls into rootZeroChild (matches newer AGY behavior).
	c2 := usageFixture(t, rootDir, childNoURI, rootZeroChild, "")
	stepUsage(t, c2, 1, 15, 3, 40, 5, 55, 0, 5)

	// Foreign root, child claiming foreign URI, and orphan child are excluded.
	fr := usageFixture(t, rootDir, foreignRoot, foreignRoot, workspace+"-other")
	stepUsage(t, fr, 1, 15, 3, 500, 500, 500, 0, 0)
	fc := usageFixture(t, rootDir, foreignChild, rootWithChild, workspace+"-other")
	stepUsage(t, fc, 1, 15, 3, 600, 600, 600, 0, 0)
	oc := usageFixture(t, rootDir, orphanChild, missingRoot, workspace)
	stepUsage(t, oc, 1, 15, 3, 700, 700, 700, 0, 0)

	summary, err := sql.Open("sqlite", fileURI(filepath.Join(parent, "conversation_summaries.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer summary.Close()
	statement(t, summary, `CREATE TABLE conversation_summaries(conversation_id text primary key,title text,workspace_uris text,parent_conversation_id text,nesting_depth integer)`)
	uris, _ := json.Marshal([]string{fileURI(workspace)})
	foreignURIs, _ := json.Marshal([]string{fileURI(workspace + "-other")})
	statement(t, summary, `INSERT INTO conversation_summaries VALUES(?,'r1',?,'',0),(?,'r2',?,'',0),(?,'c1',?,?,1),(?,'c2','',?,1),(?,'fr',?,'',0)`,
		rootWithChild, string(uris), rootZeroChild, string(uris),
		childSameWS, string(uris), rootWithChild,
		childNoURI, rootZeroChild,
		foreignRoot, string(foreignURIs))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := store.Usage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[rootWithChild] != 3525 || got[rootZeroChild] != 100 {
		t.Fatalf("unexpected usage map: %+v", got)
	}

	// Verify Unix socket round-trip for usage command.
	sock := filepath.Join(parent, "history-usage.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Logf("Unix sockets unavailable: %v", err)
	} else {
		defer ln.Close()
		done := make(chan error, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(3 * time.Second))
				err = Serve(ctx, store, c, c)
			}
			done <- err
		}()
		sockGot, err := Socket(sock).Usage(ctx)
		if err != nil || len(sockGot) != 2 || sockGot[rootWithChild] != 3525 || sockGot[rootZeroChild] != 100 {
			t.Fatalf("socket usage mismatch: %+v %v", sockGot, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	// Older socket without "usage" returns not_found and must fail closed.
	oldSock := filepath.Join(parent, "history-old.sock")
	if ln2, err := net.Listen("unix", oldSock); err == nil {
		defer ln2.Close()
		go func() {
			c, err := ln2.Accept()
			if err == nil {
				defer c.Close()
				_, _ = c.Write([]byte(`{"error":"not_found"}` + "\n"))
			}
		}()
		if _, err := Socket(oldSock).Usage(ctx); !errors.Is(err, ErrNotFound) {
			t.Fatalf("old history socket must fail with ErrNotFound, got %v", err)
		}
	}

	// Overflow and malformed wire payloads must return ErrUnavailable.
	if _, err := parseStepUsageTokens(packed(9, varintField(2, math.MaxInt64+1))); !errors.Is(err, ErrUnavailable) {
		t.Fatal("overflow token varint must fail")
	}
	if _, err := parseStepUsageTokens(packed(9, append(varintField(2, math.MaxInt64), varintField(3, 1)...))); !errors.Is(err, ErrUnavailable) {
		t.Fatal("overflow token sum must fail")
	}
	if _, err := parseStepUsageTokens([]byte{0xff}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("corrupt metadata must fail")
	}

	// Database without metadata column must fail closed instead of reporting zero.
	oldDir := filepath.Join(parent, "old-schema")
	if err := os.Mkdir(oldDir, 0700); err != nil {
		t.Fatal(err)
	}
	oldDB := fixture(t, oldDir, first, oldDir)
	step(t, oldDB, 0, 15, 3, "legacy")
	oldStore, _ := New(oldDir, oldDir)
	if _, err := oldStore.Usage(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("schema missing metadata must return ErrUnavailable, got %v", err)
	}
}
