package agymodels

import (
	"context"
	"errors"
	"testing"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyhistory"
)

type fakeProbe struct {
	closed, waited bool
	state          acp.ModelState
}

func (s *fakeProbe) Models() acp.ModelState { return s.state }
func (*fakeProbe) SessionID() string        { return "933b9a00-592b-4c18-a032-38455a9953f9" }
func (s *fakeProbe) Close()                 { s.closed = true }
func (s *fakeProbe) WaitClosed(context.Context) error {
	if !s.closed {
		return errors.New("still open")
	}
	s.waited = true
	return nil
}

func TestProbeOnlyCleansItsOwnVerifiedEmptySession(t *testing.T) {
	for _, tc := range []struct {
		name           string
		empty, catalog bool
		checkErr       error
	}{
		{name: "normal", empty: true, catalog: true},
		{name: "no selectors", empty: true},
		{name: "not empty", catalog: true},
		{name: "unreadable", catalog: true, checkErr: agyhistory.ErrUnavailable},
		{name: "not persisted", catalog: true, checkErr: agyhistory.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &fakeProbe{}
			if tc.catalog {
				a.state.Choices = []acp.ModelChoice{{ID: "one"}}
			}
			deleted := false
			_, err := probe(context.Background(), func(context.Context) (probeSession, error) { return a, nil }, func(_ context.Context, id string) (bool, error) {
				if id != a.SessionID() || !a.waited {
					t.Fatal("unsafe emptiness check")
				}
				if deleted {
					return false, agyhistory.ErrNotFound
				}
				return tc.empty, tc.checkErr
			}, func(_ context.Context, id string) error {
				if id != a.SessionID() || !tc.empty || tc.checkErr != nil {
					t.Fatal("unsafe deletion")
				}
				deleted = true
				return nil
			})
			if (err == nil) != tc.catalog || deleted != tc.empty {
				t.Fatalf("probe error=%v deleted=%v", err, deleted)
			}
		})
	}
}
