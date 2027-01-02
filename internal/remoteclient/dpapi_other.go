//go:build !windows

package remoteclient

import "errors"

func protectSecret([]byte) ([]byte, error) {
	return nil, errors.New("protected storage is unavailable on this platform")
}
func unprotectSecret([]byte) ([]byte, error) {
	return nil, errors.New("protected storage is unavailable on this platform")
}
