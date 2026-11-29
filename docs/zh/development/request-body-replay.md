# 请求正文存储回放

[English](../../en/development/request-body-replay.md)

## 当前方法

`TestRequestBodyPayloadReplayFile` 将按顺序记录的 request/execution JSON 对送入 `CreateRequest` 和 `CreateRequestExecution`，报告字节复用、新增唯一块正文、清单、引用、input 条目变化和持久化耗时。计时包含两次提交及分块/哈希，输入读取、初始化、指标计算和往返校验不计时；不调用上游 API。

`TestRequestBodyPayloadReplayAppendOnly` 使用确定性增长正文和临时 SQLite 文件。私有回放通过 `AXONHUB_TEST_PAYLOAD_REPLAY_FILE` 显式启用；JSONL 每行包含原始 `request_body`、`execution_body` 对象。保留原始字节和时间顺序，不解析后重序列化。测试输出指标及输入 SHA-256，不输出正文。

可选 PostgreSQL fixture 通过 `AXONHUB_TEST_PAYLOAD_PG_DSN` 只接受回环地址上的专用 `axonhub_payload_test` 库，并创建/删除独立 schema；未设置时使用 `synchronous=FULL` 的临时持久化 SQLite。不得指向业务数据库。

## 分块策略与测量

当前策略将原始 input 数组内容与外围字段分离，保留粗内容边界，在达到配置最小长度后按条目尾部切分尚未封口的尾片。块仍为原始字节切片，最大 64KiB；清单 version 1 保持可读。无效 JSON、重复 input key 或非数组输入使用整正文 CDC 路径。

回放分别统计原始变化跨度、input 条目变化和外围字段变化。新增逻辑块字节、数据库空间、WAL/网络流量是不同指标；PostgreSQL 规范化内联 JSON，因此内联值按 JSONB 等价性检查，分块重建逐字节检查。

## 验证边界

回放结果只对应所选 fixture、数据库及并发条件，不代表生产延迟、所有供应商、网络成本或 WAL 写放大。私有输入可用性及历史性能数字不是当前验证结论。当前策略以 `internal/server/biz/` 的源码和测试为准；本文档修改未执行回放。
