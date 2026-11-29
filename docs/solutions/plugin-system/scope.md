# 插件执行范围

当前 `hooks.request` 使用 enabled 与 RequestType 列表，`hooks.attempt` 使用 enabled 与 APIFormat 列表。匹配逻辑由 `internal/server/plugin/hooks.go` 和 `attempt_hook.go` 执行，完整参数见 [请求钩子](request.md)。

宿主没有开放按 project、API Key 或模型定义安装级 `match` 的作者接口。插件可以检查宿主提供的 `ctx.request` 信息并提前返回，但这发生在调用插件之后，不能宣称已经省去 VM 借用或输入序列化。

执行范围与数据权限不同。即使插件选择处理某项目，也只能使用安装 grants 与用户权限交集允许的资源。请求钩子的业务过滤不能授予 GraphQL 权限；参见 [权限](permission.md) 和 [开发文档](../../zh/development/plugins.md)。
