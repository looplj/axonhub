# Manifest

当前 `manifest.json` 的解析、字段白名单和验证由 `internal/objects/plugin.go`、`internal/server/plugin/manifest.go` 及 table/task manifest 文件实现。完整格式与可运行示例见 [中文开发文档](../../zh/development/plugins.md#manifestjson) 和 [English](../../en/development/plugins.md#manifestjson)。

## 1. 命名

manifest ID 使用 `^[a-z0-9]+(\.[a-z0-9-]+)+$`，最长 64 字符，不能占用保留 ID。安装 ID 是数据库行身份，不能用 manifest ID 代替安装权限或数据归属。

## 2. 示例

示例包位于 `plugins/examples/`。安装时使用完整、与所需能力一致的声明，不能将开发计划中的示意字段当作已开放结构。

## 3. 字段

| 字段 | 当前用途 |
|---|---|
| `schemaVersion`、`pluginApiVersion` | 当前均为 1，安装时校验兼容性 |
| `id`、`name`、`version`、`description` | 插件身份与显示信息，version 按 semver 校验 |
| `axonhubVersion` | 支持的宿主版本范围 |
| `permissions` | 声明所需权限，Owner 实际 grants 必须为其子集 |
| `network` | 精确 HTTPS URL 或受限正则，Owner 授权后由宿主代发 |
| `events` | 八种已开放业务事件 |
| `tasks` | 定时任务及 schedule |
| `tables` | 插件托管表声明 |
| `hooks.request`、`hooks.attempt` | 显式 enabled 与精确协议范围 |
| `server.middleware` | 服务端中间件 |
| `configSchema` | 配置类型、默认值、必填和 secret 属性 |
| `ui.pages`、`ui.actions` | 页面和全局工具栏操作 |

`providers`、`hooks.response`、`hooks.streamChunk` 和 `ui.panels` 当前被拒绝，包含空声明也不能启用。未知字段拒绝，不能依赖 JSON 解码忽略错误拼写。

### title

UI 标题可使用非空字符串或语言到非空标题的映射。页面/action key、entry、effect 和 slot 分别按固定字段规则校验；入口必须存在于包内允许的 `ui/` 路径。

### 版本兼容

`axonhubVersion` 使用现有 semver 约束匹配宿主构建版本；`pluginApiVersion` 表达作者接口代际。兼容检查失败拒绝安装，不能通过页面代码绕过。

### hooks

request 使用 `enabled` 与 `requestTypes`，attempt 使用 `enabled` 与 `apiFormats`；enabled=true 要求非空范围及同名函数导出。省略表示未声明，enabled=false 不调度。列表元素须为精确枚举且不能重复，空列表不是全部匹配。完整执行和保护字段规则见 [请求钩子](request.md)。

### configSchema

顶层是 object，受支持属性包含字符串、整数、数值、布尔和受限数组类型。具体支持的 items、枚举、范围、默认值与 required 规则以验证器和双语开发文档为准。`format: secret` 的值在管理查询中掩码，在 UI init 中排除；掩码不代表底层存储已加密。停用时允许保存不完整配置，启用或更新已启用插件时检查必填。

## 4. 安装校验

包结构、大小、路径、声明、版本、配置与后端导出均在安装入口检查；失败不写入有效安装。后端只识别命名导出；events/tasks/启用 hooks/server middleware 的声明必须有相应脚本入口。顶层 await 和动态代码生成被拒绝，导出可以是 async。

## 5. 权限词表

当前业务权限为 `read_channels`、`read_requests`、`read_dashboard`、`read_api_keys`、`read_projects`、`read_settings` 和 `write_channels`；除 channels 外不接受对应的业务写权限。业务权限授予不绕过项目或直接用户边界；其他插件能力仍须使用验证器开放的权限。`network` 独立授权，`fetch` permission 当前未开放，不能通过声明它获得外发能力。详见 [插件授权](permission.md) 与作者文档的 grants 章节。

## 6. 升级比较

升级扩大权限、网络、订阅、任务、hooks 或 UI 能力时返回预览，Owner 确认前旧安装继续运行。新 grants 是显式完整集合，或旧 grants 与新声明的交集；不自动赋予新增权限。配置按新 schema 收敛，不能将同名 secret 字段降级为普通字段。包、manifest、配置和 grants 在同一事务中更新。

## 7. 源码入口

数据类型和验证在 `internal/objects/plugin.go`，包、manifest 与升级流程在 `internal/server/plugin/`，持久实体在 `internal/ent/schema/plugin*.go`，管理 API 在 `internal/server/gql/plugin.graphql`。托管表和任务有独立解析器，不能按旧字段表推断未声明能力。

## 8. 验证边界

manifest、包、升级、任务与托管表测试位于对应实现目录。文档核对不等于执行了安装、migration 或 E2E；生产安装与授权是独立有副作用的操作。
