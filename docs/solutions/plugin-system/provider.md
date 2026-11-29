# 自定义 Provider 的当前边界

当前 manifest 不开放 `providers`；出现该字段时安装校验拒绝，包括空数组。插件不能安装新的渠道类型、替换完整 outbound transformer 或取得渠道认证密钥。

渠道类型、endpoint APIFormat 和出站构造由 `internal/server/biz/channel_llm.go` 及独立 `llm/transformer/` 模块管理。当前 `onRequest` 改写统一请求，`onAttempt` 改写既有供应商转换后的上游 JSON，二者均不注册 Provider。

网络请求只能使用已授权的宿主 fetch API；外发能力不改变网关的选路、重试、配额和计费责任。接口见 [开发文档](../../zh/development/plugins.md)、[请求钩子](request.md) 和 [Manifest](manifest.md)。
