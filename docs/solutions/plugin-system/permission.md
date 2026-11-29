# 插件权限

页面入口 `POST /admin/plugins/:pluginId/graphql` 复用宿主 schema，并绑定已启用安装、用户和授权快照。共享身份位于 `internal/authz/identity`，受控委托入口为 `authz.DelegatePlugin`；源码说明见 [Authz](../../../internal/authz/README.md)。

## 主体与用户视图

Plugin 主体固定安装 ID、委托用户和不可变 grants。`scopes.DelegatedUserView` 分别将系统/项目权限与 grants 取交集，清除用户及成员 Owner 标记和角色边。`contexts.GetUser` 返回固定收窄视图，重新加载或修改可变容器不能恢复真实用户的完整权限。

委托只接受已认证的直接 User，不接受 API Key/System 转换、嵌套插件、身份不一致或继承 privacy Allow/bypass 的 context。相同用户名或 manifest ID 不能替代精确的安装身份。

## 权限计算

```text
系统 scope = 插件 grants ∩ 用户系统权限
项目 scope = 插件 grants ∩ 用户在该项目的权限
```

Project 过滤与资源归属校验继续执行。Owner-only 入口要求直接 Owner；个人账号操作要求 `RequireDirectUser`。`me` 仅暴露允许的个人资料，不能透传 Owner、角色或完整 scope。Plugin context 上覆盖主体属于宿主编程不变量错误，普通权限不足返回拒绝。

## 内部操作

通用 System bypass 默认拒绝 Plugin：闭包形式返回错误且不调用闭包，context 形式保留 Plugin 主体并设置 Ent Deny。`WithBypassPrivacy` 保持受限内部主体契约。

`RunAsHost` 仅执行固定、已授权的宿主操作，隔离调用者身份并保留事务 client、取消和 deadline；不能把它返回的特权 context 交给插件回调。KV、内部设置读取和数据存储查找使用固定宿主操作；内部 `SecretKey` 访问器仍要求 System。

后台定时任务持有安装授权而没有伪造用户；事件和请求 hooks 仅使用各自宿主 API 所赋予的能力。安装、启停和 grants 仍由管理接口授权，不由插件自行提升。

## 数据和副作用

插件 GraphQL 的字段拒绝发生在执行阶段。数据库事务可回滚本事务写入，不能撤销已经产生的外部网络副作用。凭据、私有模板、个人账号与项目边界必须在业务入口和 Ent 规则中保护，不依赖字段名 denylist 或隐藏 UI。

完整权限词表见 [Manifest](manifest.md)，作者接口见 [开发文档](../../zh/development/plugins.md)。新增宿主操作须明确直接用户、显式 scope 或固定宿主能力，并保持审计原因不含凭据与业务正文。
