//go:build !windows && !linux

package clipboard

import "context"

func Available() bool            { return false }
func Open(context.Context) Board { return nil }
