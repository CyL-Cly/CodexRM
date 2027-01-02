package remoteclient

import "testing"

func TestIsSideEffectingMethodIncludesCreatePaths(t *testing.T) {
	for _, method := range []string{
		"codexrm/projects/create-paths",
		"codexrm/projectless/create-paths",
		"turn/start",
		"thread/start",
	} {
		if !isSideEffectingMethod(method) {
			t.Fatalf("expected %s to be side-effecting", method)
		}
	}
	for _, method := range []string{
		"codexrm/projects/list",
		"codexrm/projectless/default-root",
		"thread/read",
		"model/list",
	} {
		if isSideEffectingMethod(method) {
			t.Fatalf("read-only method %s marked side-effecting", method)
		}
	}
}
