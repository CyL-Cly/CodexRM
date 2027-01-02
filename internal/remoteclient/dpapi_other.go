//go:build !windows

package remoteclient

func protectSecret(plain []byte) ([]byte, error) { return append([]byte(nil), plain...), nil }
func unprotectSecret(enc []byte) ([]byte, error) { return append([]byte(nil), enc...), nil }
