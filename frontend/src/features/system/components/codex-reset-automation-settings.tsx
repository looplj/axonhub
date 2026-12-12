// 职责: 在系统限额页面显示 Codex 自动重置兑换策略、账号开关和最近结果。
// 关联文件:
//   frontend/src/features/system/components/quota-settings.tsx
//   frontend/src/features/system/data/codex-reset-automation.ts
//   internal/server/biz/codex_reset_automation_settings.go
//   frontend/src/locales/en.json
//   frontend/src/locales/zh.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   提前量上限与后端的 Go time.Duration 上限一致。
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { usePermissions } from '@/hooks/usePermissions';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Separator } from '@/components/ui/separator';
import { Switch } from '@/components/ui/switch';
import { useCodexResetAutomationSettings, useUpdateCodexResetAutomationSettings } from '../data/codex-reset-automation';

const MAX_HEADROOM_MINUTES = 153_722_867;

export function CodexResetAutomationSettings({ paused }: { paused: boolean }) {
  const { t, i18n } = useTranslation();
  const { hasSystemScope } = usePermissions();
  const { data, canRead, isError, isLoading } = useCodexResetAutomationSettings({ refetchInterval: 60_000 });
  const update = useUpdateCodexResetAutomationSettings();
  const [headroomDraft, setHeadroomDraft] = useState<string | null>(null);
  const headroomInput = headroomDraft ?? data?.headroomMinutes.toString() ?? '';
  const headroomMinutes = Number(headroomInput);
  const canWrite = hasSystemScope('write_settings') && hasSystemScope('write_channels');
  const editable = canWrite && !update.isPending;
  const canSaveHeadroom =
    editable &&
    Number.isInteger(headroomMinutes) &&
    headroomMinutes >= 1 &&
    headroomMinutes <= MAX_HEADROOM_MINUTES &&
    headroomMinutes !== data?.headroomMinutes;

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('system.quota.codexResetAutomation.title')}</CardTitle>
        <CardDescription>{t('system.quota.codexResetAutomation.description')}</CardDescription>
      </CardHeader>
      <CardContent className='space-y-4' aria-busy={isLoading || update.isPending}>
        {!canRead && <p className='text-muted-foreground text-sm'>{t('common.errors.forbidden')}</p>}
        {isLoading && <p className='text-muted-foreground text-sm'>{t('common.loading')}</p>}
        {isError && <p className='text-destructive text-sm'>{t('system.quota.codexResetAutomation.loadError')}</p>}
        {canRead && !isError && data && (
          <>
            {paused && <p className='text-muted-foreground text-sm'>{t('system.quota.codexResetAutomation.paused')}</p>}
            <form
              className='space-y-2'
              onSubmit={(event) => {
                event.preventDefault();
                if (canSaveHeadroom) {
                  update.mutate({ headroomMinutes }, { onSuccess: () => setHeadroomDraft(null) });
                }
              }}
            >
              <Label htmlFor='codex-reset-headroom'>{t('system.quota.codexResetAutomation.headroom')}</Label>
              <div className='flex items-center gap-2'>
                <Input
                  id='codex-reset-headroom'
                  type='number'
                  min={1}
                  max={MAX_HEADROOM_MINUTES}
                  step={1}
                  required
                  value={headroomInput}
                  onChange={(event) => setHeadroomDraft(event.target.value)}
                  disabled={!editable}
                  className='w-36'
                />
                {canWrite && (
                  <Button type='submit' disabled={!canSaveHeadroom}>
                    {t('common.buttons.save')}
                  </Button>
                )}
              </div>
            </form>

            <Separator />

            {data.accounts.length === 0 ? (
              <p className='text-muted-foreground text-sm'>{t('system.quota.codexResetAutomation.noAccounts')}</p>
            ) : (
              <ul className='divide-y'>
                {data.accounts.map((account, index) => {
                  const switchId = `codex-reset-account-${index}`;
                  const outcome =
                    !account.lastOutcome && !account.lastAttemptAt
                      ? t('system.quota.codexResetAutomation.noAttempts')
                      : t('system.quota.codexResetAutomation.lastAttempt', {
                          outcome: t(`system.quota.codexResetAutomation.outcome.${account.lastOutcome ?? 'unknown'}`, {
                            defaultValue: t('system.quota.codexResetAutomation.outcome.unknown'),
                          }),
                        });

                  return (
                    <li key={account.key} className='flex items-start justify-between gap-4 py-3 first:pt-0 last:pb-0'>
                      <div className='min-w-0 space-y-1'>
                        <Label htmlFor={switchId} className='wrap-break-word'>
                          {account.channels.map((channel) => channel.name).join(', ')}
                        </Label>
                        <p className='text-muted-foreground text-sm'>
                          {outcome}
                          {account.lastAttemptAt && (
                            <>
                              {' · '}
                              <time dateTime={account.lastAttemptAt}>
                                {new Date(account.lastAttemptAt).toLocaleString(i18n.resolvedLanguage)}
                              </time>
                            </>
                          )}
                        </p>
                      </div>
                      <Switch
                        id={switchId}
                        checked={account.enabled}
                        disabled={!editable}
                        onCheckedChange={(enabled) => update.mutate({ accountKey: account.key, enabled })}
                      />
                    </li>
                  );
                })}
              </ul>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}
