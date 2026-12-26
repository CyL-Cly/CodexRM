package clipboard

import (
	"strings"
	"testing"
)

func TestValid(t *testing.T) {
	for _, text := range []string{"", "\x00", "a\x00b", "\xff", strings.Repeat("a", MaxBytes+1), strings.Repeat("字", MaxBytes/3+1)} {
		if Valid(text) {
			t.Fatalf("accepted invalid text of %d bytes", len(text))
		}
	}
	for _, text := range []string{" \r\n", "📋同步", strings.Repeat("x", MaxBytes)} {
		if !Valid(text) {
			t.Fatalf("rejected valid text of %d bytes", len(text))
		}
	}
}
