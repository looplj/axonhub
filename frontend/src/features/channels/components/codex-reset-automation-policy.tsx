// 职责: 在 Codex 渠道编辑器中显示已保存 OAuth 登录的自动重置兑换策略。
// 关联文件:
//   frontend/src/features/channels/components/channels-action-dialog.tsx
//   frontend/src/features/system/data/codex-reset-automation.ts
//   frontend/src/locales/en.json
//   frontend/src/locales/zh.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   更换凭据后须先保存，才可读取新登录的账号策略。
import { useTranslation } from 'react-i18next';
import { useCodexResetAutomationSettings } from '@/features/system/data/codex-reset-automation';

interface Props {
  channelId?: string;
  thirdParty: boolean;
}

export function CodexResetAutomationPolicy({ channelId, thirdParty }: Props) {
  const { t } = useTranslation();
  const { data, canRead, isLoading, isError } = useCodexResetAutomationSettings({ enabled: !!channelId && !thirdParty });
  const account = data?.accounts.find((candidate) => candidate.channels.some((channel) => channel.id === channelId));
  let status: string;

  if (thirdParty) {
    status = t('channels.dialogs.codexResetAutomation.oauthOnly');
  } else if (!channelId) {
    status = t('channels.dialogs.codexResetAutomation.saveFirst');
  } else if (isLoading) {
    status = t('common.loading');
  } else if (!canRead || isError || !data || !account) {
    status = t('channels.dialogs.codexResetAutomation.unavailable');
  } else if (account.enabled) {
    status = t('channels.dialogs.codexResetAutomation.enabled', { minutes: data.headroomMinutes });
  } else {
    status = t('channels.dialogs.codexResetAutomation.disabled');
  }

  return (
    <div className='space-y-1 rounded-md border p-3 text-sm'>
      <p className='font-medium'>{t('system.quota.codexResetAutomation.title')}</p>
      <p aria-live='polite'>{status}</p>
      {!thirdParty && <p className='text-muted-foreground text-xs'>{t('channels.dialogs.codexResetAutomation.description')}</p>}
    </div>
  );
}
