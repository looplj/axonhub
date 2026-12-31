// 职责: 将标准测试入口接入既有 Node 测试套件，避免 Vite 应用插件影响测试运行。
// 关联文件:
//   frontend/tests/unit-suite.test.ts
//   frontend/package.json
//   frontend/src/features/apikeys/self-usage/usage-chart.test.tsx
// 注意事项: 既有 .test.mjs 使用 node:test，必须由 Node 执行；.test.tsx 由 Vitest 渲染，二者不能混用导入。
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  resolve: {
    alias: {
      '@': path.resolve(path.dirname(fileURLToPath(import.meta.url)), './src'),
    },
  },
  test: {
    include: ['tests/unit-suite.test.ts', 'src/**/*.test.tsx'],
    testTimeout: 120_000,
  },
})
