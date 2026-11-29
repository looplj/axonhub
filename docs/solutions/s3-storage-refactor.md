# 当前对象存储实现

`DataStorageService` 为请求、执行和其他载荷提供存储抽象。S3 使用原生 `ObjectStore`；Fs、WebDAV、GCS 使用现有 afero 路径，Database 在该层维持数据库内存储语义。当前分发由 `internal/server/biz/objectstore.go` 的 `objectStoreFor` 决定，不能把 GCS 原生 ObjectStore 当成已实现能力。

## S3 接口与键

`ObjectStore` 提供 `PutObject`、`PutObjectStream`、`GetObject`、`OpenObject` 和 `DeleteObject`。`normalizeObjectKey` 去除前导斜杠，使当前原生操作与既有对象键一致；恢复或运维不能自行重写生成的业务键。

`objectstore_s3.go` 使用原生读写删除。缺失键通过可判定的 not-exist 错误表达，删除缺失对象是幂等操作，不通过列举对象来猜测存在性。流式上传采用受控 multipart；客户端随存储 ID 缓存，并与存储配置失效机制配合。

## 数据和兼容性

`DataStorageService` 的外部方法仍负责 StoragePolicy、数据库哨兵和缓存约定。`GetFileSystem` 仍提供 afero 访问，不能把原生存储接口存在推断为所有下载/备份路径都已使用它。GC 的目录处理区分真正文件系统目录和对象键，不能通过删除目录标记假设级联删除所有对象。

备份、正文、请求执行和 chunk 的生命周期分别由对应服务管理。配置指向 S3 兼容后端并不证明凭据、bucket、路径风格或恢复数据可用；运维核对当前数据源，不输出密钥。性能和计费取决于实际访问路径、分片和后端，文档不把历史估算当作当前生产测量。

源码入口：`internal/server/biz/data_storage.go`、`objectstore.go`、`objectstore_s3.go`、`internal/server/gc/` 和 `internal/server/backup/`。对应单元测试保留在源码内；本文不声称执行了在线 S3 往返或恢复演练。
