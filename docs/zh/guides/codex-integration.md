# Codex 集成指南

---

## 概览
AxonHub 可以作为 OpenAI 接口的直接替代方案，使 Codex 能够通过您自己的基础设施连接。本文将介绍配置方法，并说明如何结合 AxonHub 的模型配置文件功能实现灵活路由。

### 关键点
- AxonHub 支持多种 AI 协议/格式转换。你可以配置多个上游渠道（provider/channel），对外提供统一的 OpenAI 兼容接口，供 Codex 使用。
- 你可以开启 `server.trace.codex_trace_enabled`（使用 `Session_id`）或配置 `server.trace.extra_trace_headers` 将 Codex 同一次对话的请求聚合到同一条 Trace。

### 前置要求与 AxonHub 设置
- 开发机可以访问 AxonHub 实例。
- 拥有项目访问权限的 AxonHub API Key。
- 可以使用 Codex（OpenAI 兼容工具）。
- AxonHub 中已有一个 Codex 渠道。该渠道提供上游地址、凭据和 HTTP 传输配置。

配置 Codex 前，请在 AxonHub 的 **Codex 兼容**设置页中：

1. 开启兼容开关。
2. 选择用于原生模型目录的 Codex 渠道。
3. 点击渠道的**测试**按钮，确认其 `/models` 接口可访问。测试不会保存设置、启用渠道或修改渠道状态。

兼容开关默认关闭。保存开启的配置时必须选择一个现存 Codex 渠道。即使开关关闭，也可以执行目录测试；测试失败不会阻止保存。目录结果只会过滤为当前调用者可见的模型；这不等于允许手工指定该模型，推理请求仍由现有权限链路检查。

### 选择模型目录使用的客户端版本

在 Codex 渠道的请求头覆盖中，添加一条无条件的 `set` 操作，把 `Version` 设为 `0.160.0` 之类的版本号，即可固定目录查询所用的版本。没有合法的 `Version` 覆盖时，AxonHub 依次尝试从可识别的 Codex `User-Agent` 覆盖提取版本，再使用自动版本。客户端访问 `/codex/models` 时，如果显式传入合法的 `client_version`，本次请求优先使用该值。

AxonHub 启动时会访问 `registry.npmjs.org`，查询 `@openai/codex` 的 `latest` 元数据，即使尚未配置 Codex 渠道也是如此。对可以查询目录的渠道，点击**获取模型**或手动发起模型同步时会再次检查。npm 请求仅读取包元数据，不携带渠道凭据。npm 不可用时，AxonHub 仍可用缓存中的稳定版本或内置版本查询上游账号目录。

### 配置 Codex 认证与路由
1. 编辑 `${HOME}/.codex/auth.json`，在两个支持的字段中都填入 AxonHub API Key。保留双字段可以兼容不同 Codex 客户端版本，避免认证字段变化导致不可预期的问题：
   ```json
   {
     "personal_access_token": "ah-***",
     "OPENAI_API_KEY": "ah-***"
   }
   ```
2. 编辑 `${HOME}/.codex/config.toml`，让 provider 和认证 API 都指向同一个 `/codex` 兼容入口：
   ```toml
   model = "gpt-6.1-sol"
   model_provider = "openai"
   openai_base_url = "https://your-axonhub-host/codex"
   chatgpt_base_url = "https://your-axonhub-host/codex"
   web_search = "live"

   [features]
   fast_mode = true
   context_management = true
   ```
3. 在 macOS/Linux 启动 Codex 的同一个 shell 中设置必需的认证 API 地址：
   ```bash
   export CODEX_AUTHAPI_BASE_URL=https://your-axonhub-host/codex
   ```
   Windows 用户请在**系统环境变量**中添加 `CODEX_AUTHAPI_BASE_URL=https://your-axonhub-host/codex`。不要设置独立的目录 URL；whoami、models 和 Responses 请求都使用 `/codex` 入口。
4. 重启 Codex 以加载配置。

本指南使用的兼容入口如下：

- `GET /codex/v1/user-auth-credential/whoami`：本地 API Key 身份信息。
- `GET /codex/api/codex/accounts/check`：Codex 账户选择所需的账户元数据。
- `GET /codex/models`：选定渠道的原生目录与调用者可见模型 ID 的交集。
- `POST /codex/images/generations`：通过普通模型/渠道路由调用原生图片生成接口。
- `POST /codex/images/edits`：通过普通模型/渠道路由调用原生图片编辑接口。
- `POST /codex/responses`：Responses HTTP/SSE 推理。
- `GET /codex/responses`：Responses WebSocket 推理。

#### 按对话聚合 Trace（重要）
开启内置 Codex 追踪提取后，AxonHub 会将 `Session_id` header 作为 trace ID 使用：

```yaml
server:
  trace:
    codex_trace_enabled: true
```

若 Codex 还会携带其他稳定的对话标识 header（例如 `Conversation_id`），可在 `config.yml` 中将其加入 `extra_trace_headers`，用于在主 trace header 缺失时进行聚合：

```yaml
server: 
  trace:
    extra_trace_headers:
      - Conversation_id
```

**提示**：开启此功能后，AxonHub 会将同一个 Trace 的请求优先转发到同一个上游渠道，从而大幅提高提供商端的缓存命中率（例如 Anthropic 的 Prompt Caching）。

#### 验证
- 启动 Codex 并发送测试 Prompt，AxonHub 日志中应出现 `/codex/responses`。
- 确认模型列表从 `/codex/models` 加载，且选定渠道仍可用于推理。
- 如果 Codex 客户端使用账户发现功能，请确认使用同一 API Key 可以访问 `/codex/api/codex/accounts/check`。
- 图片生成和编辑分别使用 `/codex/images/generations` 与 `/codex/images/edits`；实际路由到的推理渠道不一定是目录渠道，但必须提供对应的原生图片端点和模型。
- 启用 AxonHub 的追踪功能可查看提示词、回复及延迟信息。

当前版本的远程 compaction-v2 复用普通 Responses 路径：向 `/codex/responses` 发送 `compaction_trigger`，再把返回的压缩项用于后续 Responses 请求。不实现 history/notes API，也不新增独立的 `/codex/responses/compact` 路由；这些未支持路径返回 JSON 404。`context_management` 会启用 Codex 的 Responses 压缩流程，history notes 仍属于后续兼容工作范围。`fast_mode` 会让客户端请求 Responses 的 `service_tier`；该等级是否可用由上游模型目录和响应决定。当前没有独立的 `ultrafast` 接口或本地能力探测。既有 `/v1` 路由保持不变。

### 使用模型配置文件
AxonHub 的模型配置文件支持将请求模型映射到具体提供商模型：
- 在 AxonHub 控制台创建配置文件并添加映射规则（精确名称或正则）。
- 将配置文件绑定到 API Key。
- 切换活动配置文件即可更改 Codex 的行为，无需调整本地工具设置。

<table>
  <tr align="center">
    <td align="center">
      <a href="../../screenshots/axonhub-profiles.png">
        <img src="../../screenshots/axonhub-profiles.png" alt="Model Profiles" width="250"/>
      </a>
      <br/>
      Model Profiles
    </td>
  </tr>
</table>

#### 示例
- 请求 `gpt-4` → 映射到 `deepseek-reasoner` 以获取更准确的回复。
- 请求 `gpt-3.5-turbo` → 映射到 `deepseek-chat` 以降低成本。

### 套餐耗尽后如何使用积分

编辑通过 OAuth 或 `auth.json` 登录的 Codex 渠道，在**限额调度模式**下选择**积分使用策略**。套餐还有额度时，原有限额调度规则继续生效。新建、复制和未配置策略的渠道默认禁止使用积分。

| 策略 | 检测到套餐耗尽后的自动调度 |
| --- | --- |
| 禁止使用 | 摘除渠道，即使仍有积分。 |
| 仅作备用 | 能处理本次请求的其他渠道优先，包括软限流和按量付费渠道。切换仍受重试次数限制。 |
| 仅续接已有会话 | 只允许已验证的会话继续使用原渠道。即使没有其他候选，也不接收新会话。 |
| 正常使用 | 与普通渠道一起参与负载均衡，其他账号尚有套餐额度时也可能使用积分。 |

普通会话须命中有效的 trace 或 thread 粘性绑定，且同项目、同 API Key 的上一轮请求已在该渠道成功完成。绑定有效期为 30 分钟。原生 WebSocket 也可通过同一连接、同一流上最近一次成功响应的 `previous_response_id` 精确续接。

配额弹窗分别显示套餐状态、积分余额和调度策略。套餐耗尽仍会触发原有通知。有限积分须同时有可用标记和正余额，无限积分须有明确标记。余额按原始精度判断。采集失败、信息冲突、切换账号或超过两次基础采集间隔（默认 10 分钟）后，旧余额不能用于放行已耗尽的渠道。

服务重启后仍会显示上次采集的套餐状态和积分余额。套餐已耗尽的渠道需等当前实例重新采集并成功保存可用积分后，才能按策略使用积分。可在配额弹窗手动刷新，或等待下次定时采集。

使用积分时，出站请求的 `Authorization` 和 `Chatgpt-Account-Id` 必须各有一个值，且都指向采集积分时的账号。若覆盖请求头后任一字段缺失、有多个值或指向其他账号，AxonHub 会跳过该渠道。同一账号正常刷新令牌不受影响。

**费用提示**  选择「忽略限额状态」（包括继承全局设置）或关闭配额采集时，积分策略不生效。套餐状态未知时仍按原规则调度。两次采集之间套餐可能耗尽，管理员手动测试渠道、凭证或检测端点也可能消耗积分。

### 常见问题
- **Codex 认证失败**：确认 `${HOME}/.codex/auth.json` 的 `personal_access_token` 是有效的 AxonHub API Key，并确认 `CODEX_AUTHAPI_BASE_URL`、`openai_base_url` 和 `chatgpt_base_url` 指向同一个 `/codex` 入口。
- **模型列表为空或不可用**：确认兼容开关已开启、已选择 Codex 渠道，且该渠道的 `/models` 接口通过设置页测试。目录过滤不代替推理授权。
- **模型结果异常**：检查 AxonHub 控制台中当前启用的配置文件映射，必要时禁用或调整规则。

### 相关文档
- [追踪指南](tracing.md)
- [OpenAI API 文档](../api-reference/openai-api.md)
- README 中的 [使用指南](../../../README.md#使用指南--usage-guide)
