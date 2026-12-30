// 职责: 读取 Windows 系统代理注册表设置，供插件市场客户端回退使用。
// 关联文件:
//   internal/server/plugin/market_proxy.go
//   internal/server/plugin/market_proxy_other.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

//go:build windows

package plugin

import (
	"golang.org/x/sys/windows/registry"
)

func readSystemProxy() (systemProxySettings, bool) {
	key, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		return systemProxySettings{}, false
	}
	defer key.Close()

	enabled, _, err := key.GetIntegerValue("ProxyEnable")
	if err != nil || enabled == 0 {
		return systemProxySettings{}, false
	}

	server, _, err := key.GetStringValue("ProxyServer")
	if err != nil || server == "" {
		return systemProxySettings{}, false
	}

	override, _, _ := key.GetStringValue("ProxyOverride")
	return systemProxySettings{
		Enabled:  true,
		Server:   server,
		Override: override,
	}, true
}
