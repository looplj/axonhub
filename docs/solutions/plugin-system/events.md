# 插件事件

事件总线位于 `internal/server/events`，插件 dispatcher 位于 `internal/server/plugin/dispatcher.go`。它是进程内有界投递，不是持久消息队列；失败投递和进程退出不能依靠自动重试恢复。

## 5. 事件

| 当前开放名称 | 含义 |
|---|---|
| `channel.auto_enabled` | 自动恢复渠道 |
| `channel.credential_disabled` | 凭证停用 |
| `channel.credential_enabled` | 凭证启用 |
| `request.attempt_failed` | 上游尝试失败 |
| `request.failover` | 切换渠道 |
| `request.failed` | 请求失败 |
| `request.completed` | 请求完成 |
| `api_key.quota_exceeded` | API Key 配额拒绝 |

当前 payload 完整字段见 [开发文档事件](../../zh/development/plugins.md#事件-payload)。事件只包含白名单摘要，不提供请求/响应正文或认证原文；凭证字段是指纹和掩码。没有上下文的 subject 成员省略，不能把缺失 usage 推断为没有实际 token 消耗。

## 6. 发布

业务代码在存在订阅者时构造事件并发布；缺失总线或订阅者不影响原有业务操作。每个订阅者有有界队列和 worker，饱和、脚本失败或超时会丢弃对应投递并计数。插件不会再次收到自己引发的事件，嵌套深度有限制。

`channel.auto_disabled` 与三个 `provider.quota.*` 名称仍由 WebhookNotifier 直接发送，不接受 JS 订阅，见 [内置能力边界](builtin-plugins.md)。

## 7. JS 处置

导出 `onEvent(ctx, event)`，并在 manifest.events 声明订阅名称。普通返回值不改写事件或客户端响应；宿主 API 的成功副作用不因后续 JS 抛错自动撤销。`ctx.webhook.send` 使用已有通知目标，按宿主模板处理插件给出的 payload，不开放目标凭据。

事件执行、计数器、KV 和日志的作者接口见 [脚本契约](plugin.js.md)。内存计数和运行状态按实例观察，跨实例全局门限需核对当前缓存模式；事件投递不保证动作恰好一次。
