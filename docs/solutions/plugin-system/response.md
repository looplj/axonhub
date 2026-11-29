# 响应钩子的当前边界

当前插件运行时不开放 `onResponse` 或 `onStreamChunk`。manifest 出现 `hooks.response` 或 `hooks.streamChunk` 时安装校验拒绝，不会静默忽略这些声明。

已开放的模型请求扩展点是 `onRequest` 和 `onAttempt`，见 [请求钩子](request.md)；它们不提供响应 chunk 改写。LLM pipeline 的响应中间件属于宿主 Go 实现，存在该接口不等于 JS 插件具有相同能力。

作者可使用当前事件中的完成/失败/用量摘要，但不能把事件返回值当作对客户端响应的替换。当前字段和校验由 `internal/objects/plugin.go`、`internal/server/plugin/manifest.go` 定义，完整作者 API 见 [开发文档](../../zh/development/plugins.md)。
