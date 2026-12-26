// Package clipboard observes new plain text copies for one LAN subscription.
package clipboard

import (
	"context"
	"strings"
	"unicode/utf8"
)

const MaxBytes = 64 << 10

func Valid(text string) bool {
	return len(text) > 0 && len(text) <= MaxBytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// A single goroutine owns each Board. Next never returns pre-existing text or
// the result of its own Write.
type Board interface {
	Next(context.Context) string
	Write(context.Context, string)
}
