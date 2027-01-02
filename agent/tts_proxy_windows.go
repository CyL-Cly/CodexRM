//go:build windows

package agent

import (
	"net/url"

	"golang.org/x/sys/windows/registry"
)

// systemProxyForScheme 读取当前用户的 IE/WinINET 系统代理设置（不修改 TLS 校验）。
func systemProxyForScheme(scheme string) (*url.URL, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil, nil
	}
	defer k.Close()
	enable, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enable == 0 {
		return nil, nil
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || server == "" {
		return nil, nil
	}
	return parseWindowsProxyServer(server, scheme)
}
