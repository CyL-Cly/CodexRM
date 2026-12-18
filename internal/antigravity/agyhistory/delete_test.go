package agyhistory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeleteRequiresExactRootAndChecksRemoval(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, _ := New(root, root)
	db := fixture(t, root, first, root)
	step(t, db, 0, 14, 3, "saved")
	db.Close()
	fixture(t, root, other, root+"-other").Close()
	for _, id := range []string{first[:8], other, "../" + first, "", child, "--yes"} {
		if err := s.delete(ctx, id, func() error { t.Fatal("unverified ID reached CLI"); return nil }); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unsafe ID %s: %v", id, err)
		}
	}
	if err := s.delete(ctx, first, func() error { return nil }); !errors.Is(err, errDelete) {
		t.Fatal("CLI skipped active conversation but reported success")
	}
	if err := s.delete(ctx, first, func() error { return os.Remove(filepath.Join(root, first+".db")) }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, other+".db")); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteWorkerOnlyAcceptsOneUUID(t *testing.T) {
	for _, cmd := range []string{"list", "delete ", "delete " + first + " " + other, "delete " + first[:8], "delete " + first} {
		var out strings.Builder
		called := false
		err := ServeDelete(context.Background(), func(_ context.Context, id string) error {
			called = true
			if id != first {
				t.Error(id)
			}
			return nil
		}, strings.NewReader(cmd+"\n"), &out)
		if err != nil || called != (cmd == "delete "+first) || called != strings.Contains(out.String(), `"deleted":true`) {
			t.Fatal(cmd, out.String(), err)
		}
	}
}
