# 当前视频生成实现

视频生成是异步任务。宿主提供 OpenAI 风格的 `POST /v1/videos`、`GET /v1/videos/:id` 和 `DELETE /v1/videos/:id`，路由以 `internal/server/routes.go` 为准。任务创建、查询和删除经过现有鉴权与项目边界，供应商返回的任务 ID 不能作为跨项目查询凭据。

## 类型与供应商

统一类型位于 `llm/video.go`，OpenAI、Doubao 和 ZenMux 的视频转换实现分别位于各自 transformer 目录。创建参数和响应形状由所选渠道/APIFormat 决定；供应商模型、分辨率、时长和参考图约束不能从历史设计表推断。

`internal/server/biz/video.go` 的 VideoService 根据当前项目和外部任务 ID 查询本地 Request，加载对应渠道及视频 transformer，再构造供应商查询/删除请求。查询会更新本地任务响应快照和状态；最终结果仍需读取供应商返回。

## 持久化与运维

任务通过已有 Request/RequestExecution 和存储抽象关联业务状态。视频输出存储代码位于 `internal/server/video_storage/`。保留数据库记录不等于远端生成文件永久有效，删除本地任务也不能推断所有供应商对象已清理。

排查先核对项目、请求记录、渠道配置、外部任务 ID 和实际响应；不要输出认证凭据或含敏感签名的 URL。新任务会产生外部调用和费用，不属于只读健康检查。可用性需针对真实渠道核验，本文的源码核对不证明每个供应商在线可用。
