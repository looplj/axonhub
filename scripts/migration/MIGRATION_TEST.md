# AxonHub 数据库升级测试

这些脚本使用指定 release 二进制初始化测试数据库，再用当前分支验证升级和可选 E2E。它们属于开发验证工具，不能对生产数据库执行，也不能把测试数据库当作可用生产备份。

## 入口与参数

- `scripts/migration/migration-test.sh`：必填的起始 release tag；`--db-type sqlite|mysql|postgres` 选择测试库，默认 SQLite。
- `--skip-download`：使用已有缓存二进制。
- `--skip-e2e`：不运行升级后的 E2E。
- `--keep-artifacts`：保留工作目录。
- `--keep-db`：保留数据库容器。
- `scripts/migration/migration-test-all.sh`：批量 tag；`--tags` 指定列表，`--db-type` 指定数据库类型，默认遍历支持类型。
- `scripts/migration/test-migration-all-dbs.sh`：针对调用者给定的起始 tag 检查三种数据库。

起始 tag 必须是实际要验证且可下载的 release，不将文档中的旧版本例子当作当前发布要求。运行前使用相应脚本 `--help` 核对参数。

## 环境与产物

Go 版本以根 `go.mod` 为准，当前 1.27.4。release 下载需要 curl/unzip；MySQL/PostgreSQL 需要 Docker 和可用测试端口，SQLite 使用本地文件。启用 E2E 时还需前端工具链和浏览器。

当前缓存路径为 `scripts/migration/migration-test/cache/`，工作路径为 `scripts/migration/migration-test/work/`。MySQL 测试端口 13306，PostgreSQL 15432。SQLite 和日志/计划位于工作目录，实际产物以运行输出为准。测试凭据在受控环境中提供，不在文档记录数据库密码或完整 DSN。

## 验证与故障处理

成功条件包含初始化、当前迁移命令和所选验证步骤的真实退出结果；跳过 E2E 的结果不能宣称验证完整应用行为。失败时先保留工作目录和独立测试库，核对起始二进制、当前源码、数据库方言、迁移日志和 schema；不要改指生产库来复现。

清理只针对已确认属于本次测试的缓存、产物和容器。升级兼容并不自动保证降级，生产恢复仍需独立核对版本兼容、备份及写入边界。本文档修改未运行迁移或 E2E。
