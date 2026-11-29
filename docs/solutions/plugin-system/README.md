# 插件系统

当前插件是 Owner 安装、授权和启用的 `.axplugin` ZIP。后端运行时位于 `internal/server/plugin/`，JS 引擎依赖为 `github.com/MoeForge/moejs v0.1.1`。完整作者接口、参数与示例见 [中文开发文档](../../zh/development/plugins.md) 和 [English](../../en/development/plugins.md)。

## 当前能力

| 模块 | 说明 |
|---|---|
| [Manifest](manifest.md) | 版本、权限、网络、配置、任务、托管表、hooks、server 和 UI 声明 |
| [脚本入口](plugin.js.md) | 事件、请求、定时任务及宿主 API |
| [权限](permission.md) | Plugin 主体、授权交集与固定宿主操作 |
| [事件](events.md) | 八种进程内事件与已有 WebHook 通知 |
| [请求](request.md) | `onRequest` / `onAttempt` |
| [页面](pages.md) | 独立 iframe 页面、GraphQL、KV、表数据 |
| [UI Bridge](ui-bridge.md) | 宿主与 sandbox iframe 之间的消息协议 |
| [操作插槽](slots.md) | 全局工具栏操作及 Dialog |
| [响应边界](response.md) | 响应 hooks 当前关闭 |
| [Provider 边界](provider.md) | 自定义渠道 provider 当前关闭 |
| [作用范围](scope.md) | 已有协议匹配与未开放的宿主业务范围过滤 |
| [内置能力边界](builtin-plugins.md) | WebHook/Codex 的实际归属 |

定时任务、动态 SQL、托管表、服务端中间件和导航徽标的当前接口也在双语开发文档中。不能从旧设计的任务编号判断能力是否可用。

## 运行时

### Plugin

安装行由 `internal/ent/schema/plugin.go` 定义，保存 manifest、原始包、包 SHA-256、启用状态、优先级、配置以及 Owner 授予的权限/网络子集。新安装默认停用。同 manifest ID 升级保留安装身份；删除再安装产生新安装 ID。升级扩大能力时先返回确认预览，授权收敛和配置校验与包替换在同一事务内执行。

### 包

包包含 `manifest.json`、可选的 `plugin.js` 和 `ui/`。只有 UI 的包可以不带后端脚本。ESM 只允许包内相对静态 import；npm 依赖由作者预先打包。绝对路径、符号链接、路径逃逸和裸模块导入均被拒绝。数据库保存原始 ZIP，UI 解压到进程私有临时目录，按引用释放；不要求共享文件系统。

### 资源加载与释放

管理器在 `manager.go` 中维护不可变代际。一次请求使用固定代际；停用、删除和升级不使正在执行的调用取得新安装权限。后端脚本编译结果和 VM 池按包/安装复用，页面文件由当前代际持有。模块级 JS 变量会跨调用保留，只能保存常量或明确的缓存；请求状态使用 `ctx.state`。

### 运行限制

安装、运行和页面限制的完整当前列表见 [开发文档限制](../../zh/development/plugins.md#限制)。包大小 5MiB，解压总量 20MiB、最多 200 文件；后端 JS 入口上限 1MiB，配置上限 64KiB。VM、队列、超时、宿主 API 和 SQL 限制由运行时执行；这些限制不构成恶意插件的进程隔离或内存沙箱。

### PluginStorage

`plugin_storages` 由安装 ID、namespace、key 唯一标识。升级和启停保留 KV，同名重装不继承旧 KV。TTL 清理和分页按宿主接口处理，不能把计数器或插件自己的进程缓存当作持久 KV。旧调用绑定旧安装 ID，不能写入重装后的新安装。

### 市场

`market.go` 使用配置在代码中的索引地址、HTTPS 和包 SHA-256 校验；市场包与本地上传共用安装校验。索引哈希一致只证明内容与索引一致，不验证发布者身份。插件外发请求必须匹配 Owner 授权的 network 规则，页面通过宿主 Bridge 代发。

### 安装与同步

`/plugins` 提供上传、市场安装、配置、启停和运行状态。read/write 管理 scope 与 Owner-only 授权操作分别校验；配置敏感字段掩码不意味着数据库字段已加密。状态和内存计数按当前实例观察，多实例同步由现有缓存通知及管理器刷新负责。

## 数据与操作边界

Ent schema、GraphQL、运行时和前端共同决定契约。数据表由现有迁移机制维护，不手写一次性生产 SQL。插件包、KV、托管表和配置属于状态数据；恢复前核对备份与安装身份，不能只恢复 UI 文件。

授权、外发网络、超时和资源检查失败时遵循各宿主 API 的明确错误契约。事件不是持久 MQ，页面入口可见不代表具备业务数据权限，VM 就绪也不代表所有插件行为已验收。
