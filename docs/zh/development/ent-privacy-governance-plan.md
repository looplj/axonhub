# Ent Privacy 授权

[English](../../en/development/ent-privacy-governance-plan.md)

Ent Privacy 是数据访问的最终边界。共享身份状态由 `internal/authz/identity` 定义，`internal/authz` 提供主体、scope、委托及受控宿主操作接口，`internal/scopes` 执行资源与项目策略。

## 当前契约

- 每个请求只有一个授权主体：System、User、APIKey、Plugin 或内部 Test。`WithPrincipal` 检查身份冲突；普通主体构造函数不能覆盖 Plugin 主体。
- `DelegatePlugin` 要求已认证的直接用户和服务端解析的安装/授权快照。委托用户视图取权限交集，清除 Owner 和角色捷径；可变请求容器更新后，收窄视图仍固定生效。
- `HasScope`、`RequireScope` 检查权限；`WithScopeDecision`、`RunWithScopeDecision` 只为已授权的内部读取设置 Ent decision。插件权限是安装授权与委托用户 scope 的交集。
- `WithBypassPrivacy`、`RunWithBypass` 要求内部特权主体及稳定审计原因。通用 System bypass 在执行闭包前拒绝 Plugin；返回 context 的形式保留 Plugin 主体并拒绝 Ent 访问。
- `RunAsHost` 使用脱离调用者身份的 System 权限执行固定、已授权的宿主操作，保留 Ent client、取消与 deadline。不能返回该 context，也不能在其中执行插件提供的回调。
- 个人账号操作要求直接用户，Owner-only 操作要求直接 Owner。拥有显式 scope 仍不能忽略项目过滤和资源归属策略。

## 维护要求

业务代码使用 authz 入口，不直接注入 `privacy.Allow`。后台任务明确创建 System context。需要显式 bypass 时变量名为 `bypassCtx`，审计原因描述固定操作，不含凭据或请求正文。

源码契约见 [internal/authz](../../../internal/authz/README.md)、[编码指南](authz-coding-guidelines.md) 和 [插件授权](../../solutions/plugin-system/permission.md)。过时的调用次数与迁移任务表不构成当前授权依据。
