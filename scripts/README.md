# AxonHub Scripts

本目录包含开发测试、数据库升级验证、版本维护和日志分析工具。生产部署由独立 GitOps 仓库管理，测试脚本的临时数据库不用于生产恢复。

## 当前入口

| 路径 | 用途 |
|---|---|
| `e2e/e2e-test.sh` | E2E 测试入口，启动测试后端并运行 Playwright |
| `e2e/e2e-backend.sh` | 测试后端 start/stop/status/restart/clean |
| `e2e/E2E_QUICK_START.md` | E2E 参数、环境与排障说明 |
| `migration/migration-test.sh` | 从指定 release tag 验证数据库升级 |
| `migration/migration-test-all.sh` | 批量 release tag 升级验证 |
| `migration/test-migration-all-dbs.sh` | SQLite/MySQL/PostgreSQL 升级验证入口 |
| `migration/MIGRATION_TEST.md` | 迁移测试参数和保留产物说明 |
| `utils/filter-load-balance-logs.sh` | 过滤负载均衡日志并输出统计 |
| `bump-go-version.sh` | 同步维护项目 Go 版本引用 |
| `lint/` | 静态检查辅助脚本 |
| `sync/` | 文档和数据同步辅助脚本 |
| `realtime-smoke/`、`realtime-proxy-check/` | Realtime 相关验证工具 |

## 开发测试环境

Go 版本跟随根 `go.mod`，当前为 1.27.4。前端测试需要 Node.js、pnpm 和 Playwright；MySQL/PostgreSQL 测试需要运行中的 Docker。release 下载还需要 curl/unzip，其他要求以相应脚本帮助为准。

E2E 后端监听 8099，SQLite 文件、二进制、日志和 PID 文件位于 `scripts/e2e/`。MySQL 测试端口为 13306，PostgreSQL 为 15432。`AXONHUB_E2E_DB_TYPE` 选择数据库类型；`AXONHUB_E2E_USE_EXISTING_DB` 控制是否复用测试数据库。不得把生产 DSN 传给创建、重置或清理测试数据的脚本。

从仓库根目录使用：

```sh
./scripts/e2e/e2e-backend.sh status
./scripts/e2e/e2e-test.sh
./scripts/utils/filter-load-balance-logs.sh --since 10m server.log
```

升级测试的起始 release tag 是调用者的实际输入；使用 [迁移测试说明](migration/MIGRATION_TEST.md) 的参数。失败时按 `--keep-artifacts` 保留产物，日志位置以脚本输出为准。测试产物和缓存可以清理，生产数据和运行服务不属于这些清理命令的范围。

## 文档

- [E2E 快速开始](e2e/E2E_QUICK_START.md)
- [数据库迁移测试](migration/MIGRATION_TEST.md)
- [开发指南](../docs/zh/development/development.md)
