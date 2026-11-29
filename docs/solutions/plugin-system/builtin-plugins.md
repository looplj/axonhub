# 内置能力与插件边界

当前没有通过插件注册表安装的内置 WebHook/Codex 插件。`axonhub.webhook` 是保留插件 ID，上传包不能占用；保留 ID 不表示存在可启停的安装实例。

## WebHook

`WebhookNotifier` 直接处理 `channel.auto_disabled` 与 `provider.quota.warning`、`provider.quota.exhausted`、`provider.quota.recovered`。这四个名称不能写入 JS 插件的 events 订阅。JS 插件使用 `ctx.webhook.send` 调用已配置目标，与直接通知路径并存。

实现位于 `internal/server/biz/webhook_notifier.go`、渠道自动禁用与 provider quota 代码；插件事件类型见 [事件](events.md)。配置、模板和目标凭据应按现有通知服务管理。

## Codex

Codex 兼容入口由宿主路由和兼容性设置管理，见 `internal/server/codex_routes.go` 和 [Codex 集成](../../zh/guides/codex-integration.md)。JS 插件的 fetch、请求 hooks 和页面扩展不会注册这组 HTTP/WebSocket 路由，也不会替代兼容性开关。

当前插件安装、权限与作者接口见 [插件总览](README.md) 和 [开发文档](../../zh/development/plugins.md)。
