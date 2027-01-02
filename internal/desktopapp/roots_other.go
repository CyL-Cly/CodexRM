//go:build !windows

package desktopapp

func roots() []entry { return []entry{{Name: "/", Path: "/", IsDir: true}} }
