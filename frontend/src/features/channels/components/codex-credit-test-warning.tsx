// 职责: 在手动测试或检测已耗尽套餐的 Codex 渠道前提示积分消耗风险。
// 关联文件:
//   frontend/src/features/channels/utils/quota-routing-status.ts
//   frontend/src/features/channels/data/schema.ts
//   frontend/src/locales/en.json
//   frontend/src/locales/zh.json
//   frontend/src/locales/en/channels.json
//   frontend/src/locales/zh-CN/channels.json
// 注意事项:
//   管理端测试和端点检测会直接请求上游，即使禁止自动使用积分也需提示。

import { useTranslation } from 'react-i18next';
import type { Channel } from '../data/schema';
import { isCodexPlanExhausted } from '../utils/quota-routing-status';

export function CodexCreditTestWarning({ channels }: { channels: readonly Channel[] }) {
  const { t } = useTranslation();
  if (!channels.some(isCodexPlanExhausted)) return null;

  return (
    <p role='note' className='text-xs text-amber-700 dark:text-amber-400'>
      {t('channels.dialogs.test.codexCreditWarning')}
    </p>
  );
}
