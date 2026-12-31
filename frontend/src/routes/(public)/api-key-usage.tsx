// 职责: 注册无需用户会话的 API key 自助用量页面。
// 关联文件:
//   frontend/src/features/apikeys/self-usage/index.tsx
//   frontend/src/routes/__root.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
import { createFileRoute } from '@tanstack/react-router';
import APIKeyUsagePage from '@/features/apikeys/self-usage';

export const Route = createFileRoute('/(public)/api-key-usage')({
  component: APIKeyUsagePage,
});
