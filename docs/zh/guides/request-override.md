# 请求重写 (Request Override) 指南

请求重写是 AxonHub 的一项强大功能，允许你在请求发送到 AI 提供商之前，动态地修改请求体 (Body) 和请求头 (Headers)。这在处理特定模型的参数调整、功能映射（如 `reasoning_effort`）或注入自定义元数据时非常有用。

## 核心概念

重写是在 **渠道 (Channel)** 级别配置的。主要分为两种类型：
1. **重写参数 (Override Parameters)**：修改 JSON 请求体。
2. **重写请求头 (Override Headers)**：修改 HTTP 请求头。

### 模板渲染

AxonHub 使用 Go 模板 (Go templates) 进行动态值渲染。你可以在模板中使用以下变量：

| 变量 | 描述 | 示例 |
| :--- | :--- | :--- |
| `.RequestModel` | 来自客户端原始请求的模型名称。 | `{{.RequestModel}}` |
| `.Model` | 当前请求中的模型名称（可能经过了模型映射）。 | `{{.Model}}` |
| `.ReasoningEffort` | 统一思考等级值 (none, minimal, low, medium, high, xhigh, max)。 | `{{.ReasoningEffort}}` |
| `.Metadata` | 请求中传递的自定义元数据 Map。 | `{{index .Metadata "user_id"}}` |
| `.RequestHeader` | 过滤后的客户端入站请求头。支持规范写法/小写查找，并返回第一个值。 | `{{index .RequestHeader "X-Trace-Id"}}` |
| `.PromptCacheKey` | 入站请求中的 `prompt_cache_key`；未提供时为空字符串。 | `{{.PromptCacheKey}}` |

在 JSON 中嵌入模板值时，请使用 `toJSON`，以正确转义引号等特殊字符。例如：`{"session_id":{{toJSON .PromptCacheKey}}}`。

## 重写操作类型

AxonHub 支持以下重写操作：

| 操作类型 | 描述 | 适用场景 |
| :--- | :--- | :--- |
| `set` | 设置字段值，如果字段不存在则创建 | 修改或添加参数 |
| `set_if_absent` | 仅当目标路径不存在时设置字段值 | 提供可由客户端覆盖的默认值 |
| `delete` | 删除指定字段 | 移除不需要的参数 |
| `rename` | 重命名字段（从 `from` 移动到 `to`） | 字段名映射转换 |
| `copy` | 复制字段值（从 `from` 复制到 `to`） | 参数复用 |
| `array_append` | 把值追加到 `path` 数组的末尾 | 在原有数组内容之后注入 |
| `array_prepend` | 把值追加到 `path` 数组的开头 | 在原有数组内容之前注入 |
| `array_insert` | 把值插入到 `path` 数组的指定位置 | 在任意位置插入元素 |
| `array_remove` | 从 `path` 数组中移除匹配项 | 按数组项内的字段值过滤工具或消息 |

> `set_if_absent` 和数组操作仅适用于请求体。请求头只支持 `set`、`delete`、`rename`、`copy`。

## 重写参数 (Override Parameters)

重写参数定义为一个操作数组，每个操作包含以下字段：

| 字段 | 类型 | 必需 | 描述 |
| :--- | :--- | :--- | :--- |
| `op` | string | 是 | 操作类型：`set`、`set_if_absent`、`delete`、`rename`、`copy`、`array_append`、`array_prepend`、`array_insert`、`array_remove` |
| `path` | string | 条件 | 目标字段路径（`set`、`set_if_absent`、`delete` 以及所有数组操作必需） |
| `from` | string | 条件 | 源字段路径（`rename` 和 `copy` 必需） |
| `to` | string | 条件 | 目标字段路径（`rename` 和 `copy` 必需） |
| `value` | string | 条件 | 字段值（`set`、`array_append`、`array_prepend`、`array_insert` 必需；`set_if_absent` 不能是空值或仅包含空白字符），支持模板 |
| `condition` | string | 否 | 条件表达式，结果为 `"true"` 时执行 |
| `match` | object | 条件 | 匹配规则（`array_remove` 必需），格式为 `{"path":"function.name","eq":"web_search"}` |
| `index` | number | 条件 | 插入位置（`array_insert` 必需），支持负数表示从末尾倒数；越界会被夹紧到 `[0, len]` |
| `splat` | bool | 否 | 当渲染后的值是 JSON 数组时，是否将其元素展开插入到目标数组。默认 `true`。设为 `false` 则把整个数组作为单个嵌套元素插入。仅对数组操作生效。 |

### 基础示例

```json
[
  {
    "op": "set",
    "path": "temperature",
    "value": "0.7"
  },
  {
    "op": "set",
    "path": "max_tokens",
    "value": "2000"
  },
  {
    "op": "delete",
    "path": "frequency_penalty"
  }
]
```

### 提供可由客户端覆盖的默认值

当渠道需要提供默认值，同时保留下游客户端的覆盖权时，使用 `set_if_absent`：

```json
[
  {
    "op": "set_if_absent",
    "path": "max_output_tokens",
    "value": "32000"
  }
]
```

当请求未携带 `max_output_tokens` 时，AxonHub 会追加 `"max_output_tokens": 32000`；客户端已提供该字段时则保留原值。是否存在按 JSON path 判断，因此 `0`、`false`、空字符串和显式 `null` 都视为已存在。

### 使用模板

你可以使用模板使参数根据输入请求动态变化：

```json
[
  {
    "op": "set",
    "path": "custom_field",
    "value": "model-{{.Model}}"
  },
  {
    "op": "set",
    "path": "effort_level",
    "value": "effort-{{.ReasoningEffort}}"
  },
  {
    "op": "set",
    "path": "user_context",
    "value": "user-{{index .Metadata \"user_id\"}}"
  },
  {
    "op": "set",
    "path": "trace_id",
    "value": "{{index .RequestHeader \"x-trace-id\"}}"
  }
]
```

### 条件执行

使用 `condition` 字段实现条件逻辑：

```json
[
  {
    "op": "set",
    "path": "top_k",
    "value": "40",
    "condition": "{{eq .Model \"claude-3-opus-20240229\"}}"
  },
  {
    "op": "set",
    "path": "logic_field",
    "value": "premium-mode",
    "condition": "{{eq .Model \"gpt-4o\"}}"
  },
  {
    "op": "set",
    "path": "logic_field",
    "value": "standard-mode",
    "condition": "{{ne .Model \"gpt-4o\"}}"
  }
]
```

除 Go 模板内置函数外，AxonHub 还提供：

| 函数 | 说明 | 示例 |
| :--- | :--- | :--- |
| `contains` | 值是否包含给定子串，区分大小写。 | `{{contains "claude" .Model}}` |
| `regexMatch` | 值是否匹配给定的 [Go 正则表达式](https://pkg.go.dev/regexp/syntax)，不做首尾锚定。 | `{{regexMatch "^anthropic/claude-" .Model}}` |
| `globMatch` | 值是否匹配 glob 模式，只有 `/` 作为分段分隔符：`*` 和 `?` 不跨段，独占一段的 `**/` 匹配零个或多个段。 | `{{globMatch "**/claude-*" .Model}}` |

被匹配的值是最后一个参数，因此也可以写成管道：`{{.Model | regexMatch "(?i)sonnet"}}`。

条件渲染失败（例如正则非法）按 `false` 处理：跳过该操作并记录一条 warning。

### 字段重命名与复制

```json
[
  {
    "op": "rename",
    "from": "old_field_name",
    "to": "new_field_name"
  },
  {
    "op": "copy",
    "from": "model",
    "to": "custom_model_header"
  }
]
```

### 数组操作

数组操作允许你向已有数组（如 `system`、`messages`、`tools`）注入或移除元素，**不会替换整个数组**。当你想保留客户端原有的内容、同时在前后插入网关侧的内容，或过滤某些数组项时，使用这些操作。

**行为说明：**
- 对 `array_append`、`array_prepend`、`array_insert`，如果 `path` 不存在，会以提供的值创建一个新数组。
- 如果 `path` 存在但不是数组，操作会被跳过并记录警告日志。
- 对插入类数组操作，如果渲染后的 `value` 是一个 JSON 数组，并且 `splat` 为 `true`（默认值），其中的元素会被展开插入到目标数组；将 `splat` 设为 `false` 可把整个数组作为单个嵌套元素插入。
- 对 `array_insert`，`index` 支持负数（从末尾倒数）。`index = -1` 表示插入到最后一个元素之前。越界值会被夹紧到 `[0, len]`。
- 对 `array_remove`，`match.path` 相对于数组中的每个元素解析；当该路径的字符串值等于 `match.eq` 时，该元素会被移除。如果目标数组不存在，操作不会修改请求体；如果目标路径不是数组，操作会被跳过并记录警告日志。

**追加单个对象到末尾：**

```json
[
  {
    "op": "array_append",
    "path": "messages",
    "value": "{\"role\":\"system\",\"content\":\"appended note\"}"
  }
]
```

**在数组开头注入多个 system 项（保留用户原有内容）：**

```json
[
  {
    "op": "array_prepend",
    "path": "system",
    "value": "[{\"type\":\"text\",\"text\":\"x-anthropic-billing-header: ...\"},{\"type\":\"text\",\"text\":\"You are Claude Code...\",\"cache_control\":{\"type\":\"ephemeral\"}}]"
  }
]
```

假设原始请求是 `system: [{"type":"text","text":"<user>"}]`，最终结果：

```json
{
  "system": [
    {"type": "text", "text": "x-anthropic-billing-header: ..."},
    {"type": "text", "text": "You are Claude Code...", "cache_control": {"type": "ephemeral"}},
    {"type": "text", "text": "<user>"}
  ]
}
```

**插入到指定位置：**

```json
[
  {
    "op": "array_insert",
    "path": "messages",
    "index": 1,
    "value": "{\"role\":\"system\",\"content\":\"inserted between message 0 and 1\"}"
  }
]
```

**把数组作为单个嵌套元素插入（关闭 splat）：**

```json
[
  {
    "op": "array_prepend",
    "path": "tags",
    "value": "[\"a\",\"b\"]",
    "splat": false
  }
]
```

对 `{"tags": ["x"]}` 执行后结果为：`{"tags": [["a","b"], "x"]}`。

**按工具名称移除某个 tool：**

```json
[
  {
    "op": "array_remove",
    "path": "tools",
    "match": {
      "path": "function.name",
      "eq": "web_search"
    }
  }
]
```

对 `{"tools":[{"function":{"name":"get_weather"}},{"function":{"name":"web_search"}}]}` 执行后，`web_search` 这个工具会从 `tools` 数组中移除。

### 动态 JSON 对象

如果渲染后的模板字符串是一个有效的 JSON 对象或数组，AxonHub 会自动解析它，并将其作为结构化的 JSON 对象插入，而不是作为字符串：

```json
[
  {
    "op": "set",
    "path": "settings",
    "value": "{\"id\": \"{{.Model}}\", \"enabled\": true}"
  }
]
```

*结果 Body:* `{"settings": {"id": "gpt-4o", "enabled": true}}`

### 删除字段

使用 `delete` 操作删除指定字段：

```json
[
  {
    "op": "delete",
    "path": "frequency_penalty"
  }
]
```

请求体的 `delete` 操作中，`array.*.field` 与 `array[*].field` 等价，都会遍历数组中的每个元素，删除字段并保留元素本身：

```json
[
  {
    "op": "delete",
    "path": "messages.*.reasoning_content"
  }
]
```

此配置可以删除每条消息中动态生成的 `reasoning_content`，无需预先知道字段的值。同一路径也可写成 `messages[*].reasoning_content`。如需清理 Codex 请求元数据，可使用 `input[*].internal_chat_message_metadata_passthrough` 或 `input.*.internal_chat_message_metadata_passthrough`。

通配符支持嵌套和混用，例如 `messages[*].content[*].cache_control` 或 `messages.*.content.*.cache_control`。字段不存在、数组为空或目标不是数组时，保持原值不变。数组通配符仅适用于请求体 `delete`；其他操作和请求头路径继续使用原有语法。

## 重写请求头 (Override Headers)

重写请求头使用与重写参数相同的操作格式：

```json
[
  {
    "op": "set",
    "path": "X-Custom-Model",
    "value": "{{.Model}}"
  },
  {
    "op": "set",
    "path": "X-User-ID",
    "value": "{{index .Metadata \"user_id\"}}"
  },
  {
    "op": "set",
    "path": "X-Trace-Id",
    "value": "{{index .RequestHeader \"x-trace-id\"}}"
  },
  {
    "op": "set",
    "path": "Extra",
    "value": "{\"session_id\":{{toJSON .PromptCacheKey}}}",
    "condition": "{{if .PromptCacheKey}}true{{end}}"
  },
  {
    "op": "delete",
    "path": "X-Internal-Header"
  },
  {
    "op": "rename",
    "from": "Old-Header",
    "to": "New-Header"
  }
]
```

## 常见用例

### 1. 映射推理强度 (Reasoning Effort)

如果提供商使用不同的字段名或值来表示推理强度：

```json
[
  {
    "op": "set",
    "path": "provider_specific_effort",
    "value": "max",
    "condition": "{{eq .ReasoningEffort \"high\"}}"
  },
  {
    "op": "set",
    "path": "provider_specific_effort",
    "value": "normal",
    "condition": "{{ne .ReasoningEffort \"high\"}}"
  }
]
```

### 2. 特定模型参数

某些模型可能需要 OpenAI/Anthropic 标准 API 之外的特定参数：

```json
[
  {
    "op": "set",
    "path": "top_k",
    "value": "40",
    "condition": "{{eq .Model \"claude-3-opus-20240229\"}}"
  }
]
```

### 3. 在请求头中注入元数据

将内部追踪 ID 传递给提供商以便调试：

```json
[
  {
    "op": "set",
    "path": "X-Request-Source",
    "value": "axonhub-gateway"
  },
  {
    "op": "set",
    "path": "X-Internal-User",
    "value": "{{index .Metadata \"internal_id\"}}"
  }
]
```

## 向后兼容

AxonHub 仍然支持旧版的重写参数格式（JSON 对象），系统会自动将其转换为新的操作格式：

**旧版格式（仍支持）：**
```json
{
  "temperature": 0.7,
  "max_tokens": 2000
}
```

这会等效转换为：
```json
[
  {"op": "set", "path": "temperature", "value": "0.7"},
  {"op": "set", "path": "max_tokens", "value": "2000"}
]
```

## 注意事项与限制

- **Stream 参数**: 请求体中的 `stream` 参数无法被重写，因为它由 AxonHub 的流水线统一管理。
- **请求头安全**: 在重写 `Authorization` 等安全敏感的请求头时请务必小心。
- **无效模板**: 如果模板解析或执行失败，将使用原始值，并记录警告日志。
- **执行顺序**: 操作按数组顺序执行，后续操作可以覆盖前面的操作结果。
