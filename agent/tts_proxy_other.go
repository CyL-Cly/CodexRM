//go:build !windows

package agent

import "net/url"

func systemProxyForScheme(scheme string) (*url.URL, error) {
	return nil, nil
}
