# E2E Testing / 测试快速开始

The E2E entry is `scripts/e2e/e2e-test.sh`. It starts the dedicated backend, forwards remaining arguments to Playwright and cleans up through its exit handler. It can create, reset and remove test databases; use a dedicated test environment.

E2E 入口是 `scripts/e2e/e2e-test.sh`。脚本启动专用后端，将其余参数传给 Playwright，并在退出时清理。它可能创建、重置或删除测试数据库，不用于生产健康检查或生产恢复。

## Commands / 命令

From the repository root / 从仓库根目录：

```sh
./scripts/e2e/e2e-test.sh
./scripts/e2e/e2e-test.sh --db-type mysql
./scripts/e2e/e2e-test.sh --db-type postgres --keep-db
./scripts/e2e/e2e-test.sh --headed
./scripts/e2e/e2e-backend.sh status
```

`-d` is the short form of `--db-type`; `--dbtype` is not the script's database option. `--keep-db` preserves the test database for investigation. Check script help for the current argument list.

`-d` 是 `--db-type` 的短形式，数据库参数不是 `--dbtype`。`--keep-db` 保留测试数据库以便排障，完整参数以脚本帮助为准。

## Environment / 环境

| Resource / 资源 | Current location / 当前位置 |
|---|---|
| Backend / 后端 | port 8099 |
| SQLite | `scripts/e2e/axonhub-e2e.db` |
| Backend binary / 二进制 | `scripts/e2e/axonhub-e2e` |
| Backend log / 日志 | `scripts/e2e/e2e-backend.log` |
| PID | `scripts/e2e/.e2e-backend.pid` |
| MySQL | test container, port 13306 |
| PostgreSQL | test container, port 15432 |

Go follows `go.mod` (currently 1.27.4). Frontend tests require Node.js, pnpm and the browser configured by Playwright. MySQL/PostgreSQL test containers require Docker. Frontend startup and port handling follow `frontend/playwright.config.ts`.

Go 版本跟随 `go.mod`（当前 1.27.4），前端需要 Node.js、pnpm 和 Playwright 配置的浏览器。MySQL/PostgreSQL 测试容器需要 Docker；前端启动和端口处理以 `frontend/playwright.config.ts` 为准。

`AXONHUB_E2E_DB_TYPE` selects the database. Existing-database mode uses `AXONHUB_E2E_USE_EXISTING_DB` and dedicated test configuration. Supply credentials through the environment without copying them into logs or documentation. Existing-database mode is not a promise of non-destructive tests.

`AXONHUB_E2E_DB_TYPE` 选择数据库；复用库模式使用 `AXONHUB_E2E_USE_EXISTING_DB` 和专用测试配置。凭据仅通过环境提供，不抄入日志或文档；复用库不代表测试无写入或无清理。

## Troubleshooting / 排障

Read the backend log and Playwright report before changing the environment. Verify port ownership and database type; a healthy production backend on 8090 does not replace the test backend on 8099. Preserve failed artifacts before explicit cleanup. This documentation check did not execute E2E, start a server or create an account.

先检查后端日志和 Playwright 报告，再核对端口与数据库类型。8090 的业务后端不能替代 8099 的测试后端。清理前保留失败产物；本文档核对未执行 E2E、启动服务或创建账号。
