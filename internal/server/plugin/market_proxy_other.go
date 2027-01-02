// 职责: 非 Windows 平台的系统代理读取占位实现。
// 关联文件:
//   internal/server/plugin/market_proxy.go
//   internal/server/plugin/market_proxy_windows.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

//go:build !windows

package plugin

func readSystemProxy() (systemProxySettings, bool) {
	return systemProxySettings{}, false
}
