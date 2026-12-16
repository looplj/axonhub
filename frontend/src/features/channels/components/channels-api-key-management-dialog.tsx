'use client';

import { useEffect, useMemo, useRef, useState } from 'react';
import {
  IconAlertTriangle,
  IconCopy,
  IconKey,
  IconLoader2,
  IconPencil,
  IconPlayerPlay,
  IconRefresh,
  IconTrash,
  IconUpload,
} from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { copyTextToClipboard } from '@/lib/clipboard';
import { useErrorHandler } from '@/hooks/use-error-handler';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Textarea } from '@/components/ui/textarea';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { useChannels } from '../context/channels-context';
import {
  fetchLatestChannel,
  useChannelDisabledAPIKeys,
  useDeleteDisabledChannelAPIKeys,
  useDisableChannelAPIKey,
  useEnableChannelAPIKey,
  useTestChannelAPIKey,
  useUpdateChannel,
} from '../data/channels';
import { Channel, ChannelAPIKey, ChannelCredentials, TestAPIKeyResult, UpdateChannelInput } from '../data/schema';
import { getVertexServiceAccountIdentity, maskVertexCredentialRef, toVertexServiceAccountInputs } from '../data/vertex-service-account';

interface ChannelsAPIKeyManagementDialogProps {
  currentRow: Channel;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}

function maskAPIKey(key: string) {
  if (key.length <= 8) {
    return '****';
  }
  return `${key.slice(0, 4)}****${key.slice(-4)}`;
}

function buildCredentialsInput(credentials: ChannelCredentials): NonNullable<UpdateChannelInput['credentials']> {
  return {
    apiKey: credentials.apiKey ?? undefined,
    apiKeys: credentials.apiKeys ?? undefined,
    vertexApiKeys: credentials.vertexApiKeys ?? undefined,
    vertexServiceAccounts: credentials.vertexServiceAccounts ? toVertexServiceAccountInputs(credentials.vertexServiceAccounts) : undefined,
    managementApiKey: credentials.managementApiKey ?? undefined,
    gcp: credentials.gcp ?? undefined,
  };
}

function countEnabledCredentials(credentials: ChannelCredentials, disabledKeys: ReadonlySet<string>) {
  const keys = new Set(credentials.apiKeys?.map(({ key }) => key.trim()));
  for (const { apiKey } of credentials.vertexApiKeys ?? []) {
    keys.add(apiKey.trim());
  }
  for (const { credentialRef } of credentials.vertexServiceAccounts ?? []) {
    if (credentialRef) keys.add(credentialRef);
  }
  keys.delete('');
  for (const key of disabledKeys) {
    keys.delete(key);
  }
  return keys.size;
}

function countUsableCredentials(credentials: ChannelCredentials) {
  return countEnabledCredentials(credentials, new Set());
}

/**
 * 统一密钥管理弹窗：
 * - 始终可从行操作菜单进入（无论 1 个还是多个 key）
 * - 批量导入（多行文本，一行一个）
 * - 单个/批量：测试、复制、禁用/启用、删除
 * - 密钥状态（正常 / 已禁用 / 测试中 / 测试结果）实时动态更新
 */
export function ChannelsAPIKeyManagementDialog({ currentRow, open, onOpenChange }: ChannelsAPIKeyManagementDialogProps) {
  const { t } = useTranslation();
  const { handleError } = useErrorHandler();
  const { setOpen } = useChannels();
  const [bulkImportText, setBulkImportText] = useState('');
  const [selectedKeys, setSelectedKeys] = useState<Set<string>>(new Set());
  const [testingKey, setTestingKey] = useState<string | null>(null);
  const [testResults, setTestResults] = useState<Record<string, TestAPIKeyResult>>({});
  const [confirmDisableKey, setConfirmDisableKey] = useState<string | null>(null);
  const [confirmKeepDisabledKey, setConfirmKeepDisabledKey] = useState<string | null>(null);
  const [confirmEnableKey, setConfirmEnableKey] = useState<string | null>(null);
  const [confirmDeleteKey, setConfirmDeleteKey] = useState<string | null>(null);
  const [confirmDeleteSelected, setConfirmDeleteSelected] = useState(false);
  const [isRefreshingCredentials, setIsRefreshingCredentials] = useState(false);
  // 本弹窗独立的 key 列表：基于 currentRow 快照初始化，导入/删除后本地更新，
  // 避免依赖不会随 query 刷新而更新的 currentRow 快照。
  const [localKeys, setLocalKeys] = useState<ChannelAPIKey[]>([]);
  // Vertex 密钥是项目绑定的三元组：列表里展示 apiKey，但每次提交都必须把绑定原样带回，
  // 否则后端整体替换 credentials 时会丢掉 projectID/region。
  const [vertexBindings, setVertexBindings] = useState<NonNullable<ChannelCredentials['vertexApiKeys']>>([]);
  // Service account rows keep their server-issued credentialRef: it is the identity the
  // disable/enable/test mutations and the disabled-key list use, and it never leaks the
  // JSON body. Removal rewrites the list without the removed row.
  const [serviceAccounts, setServiceAccounts] = useState<NonNullable<ChannelCredentials['vertexServiceAccounts']>>([]);
  const [confirmDeleteServiceAccount, setConfirmDeleteServiceAccount] = useState<string | null>(null);
  const abortRef = useRef(false);

  const testSingleKey = useTestChannelAPIKey();
  const disableAPIKey = useDisableChannelAPIKey();
  const enableAPIKey = useEnableChannelAPIKey();
  const updateChannel = useUpdateChannel();
  const deleteDisabledAPIKeys = useDeleteDisabledChannelAPIKeys();

  const validEntries = useMemo<ChannelAPIKey[]>(
    () => [...localKeys, ...vertexBindings.map(({ apiKey }) => ({ key: apiKey }))].filter(({ key }) => key.trim().length > 0),
    [localKeys, vertexBindings]
  );
  const validKeys = useMemo(() => validEntries.map(({ key }) => key), [validEntries]);
  // 服务端实时禁用的 key 集合（所有 disable/enable mutation 都会 invalidate 此 query）
  const { data: disabledKeys = [], isLoading: disabledLoading } = useChannelDisabledAPIKeys(currentRow.id, { enabled: open });
  const disabledKeySet = useMemo(() => new Set(disabledKeys.map((item) => item.key)), [disabledKeys]);

  // 本弹窗内测试后得到的"已禁用"结果（测试接口会动态反馈真实状态）
  const effectivelyDisabledSet = useMemo(() => {
    const set = new Set(disabledKeySet);
    Object.entries(testResults).forEach(([key, result]) => {
      if (result.disabled) {
        set.add(key);
      }
    });
    return set;
  }, [disabledKeySet, testResults]);

  // 当前可用的 key 数量（未被禁用的），与编辑弹窗的 mustKeepOneEnabled 保护一致
  const enabledKeysCount = useMemo(
    () => validKeys.filter((key) => !effectivelyDisabledSet.has(key)).length,
    [validKeys, effectivelyDisabledSet]
  );
  const isVertexChannel = currentRow.type === 'gemini_vertex';
  const enabledServiceAccountCount = serviceAccounts.filter(
    (account) => !!account.credentialRef && !effectivelyDisabledSet.has(account.credentialRef)
  ).length;
  // Disabling is blocked when it would leave the channel with no enabled credential of
  // either type, which is the same rule the backend applies to the combined refs.
  const enabledCredentialCount = enabledKeysCount + enabledServiceAccountCount;
  const isLastKey = validKeys.length + serviceAccounts.length <= 1;

  const isPending =
    testingKey !== null || isRefreshingCredentials || disableAPIKey.isPending || enableAPIKey.isPending ||
    updateChannel.isPending || deleteDisabledAPIKeys.isPending;

  const setCredentialSnapshot = (credentials?: ChannelCredentials | null) => {
    setLocalKeys(credentials?.apiKeys ?? []);
    setVertexBindings(credentials?.vertexApiKeys ?? []);
    setServiceAccounts(credentials?.vertexServiceAccounts ?? []);
  };

  useEffect(() => {
    if (open) {
      setBulkImportText('');
      setCredentialSnapshot(currentRow.credentials);
      setConfirmDeleteServiceAccount(null);
      setSelectedKeys(new Set());
      setTestingKey(null);
      setTestResults({});
      setConfirmDisableKey(null);
      setConfirmKeepDisabledKey(null);
      setConfirmEnableKey(null);
      setConfirmDeleteKey(null);
      setConfirmDeleteSelected(false);
      abortRef.current = false;
    }
    // 仅在弹窗打开或切换渠道时初始化一次 localKeys；
    // 依赖 currentRow.credentials.apiKeys 会导致导入/删除后的本地更新被覆盖。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, currentRow.id]);

  const fetchCredentialSnapshot = async (reportError = true) => {
    setIsRefreshingCredentials(true);
    try {
      const latestChannel = await fetchLatestChannel(currentRow.id);
      const { credentials } = latestChannel;
      if (!credentials || credentials.isOAuth || latestChannel.type === 'antigravity') {
        throw new Error(t('common.errors.internalServerError'));
      }
      return { type: latestChannel.type, credentials, disabledAPIKeys: latestChannel.disabledAPIKeys ?? [] };
    } catch (error) {
      if (reportError) handleError(error);
      throw error;
    } finally {
      setIsRefreshingCredentials(false);
    }
  };

  const saveCredentials = async (credentials: ChannelCredentials) => {
    try {
      await updateChannel.mutateAsync({
        id: currentRow.id,
        input: { credentials: buildCredentialsInput(credentials) },
      });
    } catch (error) {
      await fetchCredentialSnapshot(false).then(({ credentials }) => setCredentialSnapshot(credentials)).catch(() => {});
      throw error;
    }
    setCredentialSnapshot(credentials);
  };

  const canSaveDeletedCredentials = (latest: Awaited<ReturnType<typeof fetchCredentialSnapshot>>, credentials: ChannelCredentials) => {
    const now = Date.now();
    const activeDisabledKeySet = new Set(
      latest.disabledAPIKeys.filter(({ expiresAt }) => !expiresAt || new Date(expiresAt).getTime() > now).map(({ key }) => key.trim())
    );
    const previousEnabledCount = countEnabledCredentials(latest.credentials, activeDisabledKeySet);
    if (countUsableCredentials(credentials) < 1 || (previousEnabledCount > 0 && countEnabledCredentials(credentials, activeDisabledKeySet) < 1)) {
      setCredentialSnapshot(latest.credentials);
      handleError(new Error(t('channels.dialogs.fields.apiKey.mustKeepOne')));
      return false;
    }
    return true;
  };

  const handleClose = () => {
    abortRef.current = true;
    setOpen(null);
    onOpenChange(false);
    setBulkImportText('');
    setSelectedKeys(new Set());
    setTestingKey(null);
    setTestResults({});
    setConfirmDisableKey(null);
    setConfirmKeepDisabledKey(null);
    setConfirmEnableKey(null);
    setConfirmDeleteKey(null);
    setConfirmDeleteSelected(false);
  };

  /** 批量导入：多行文本，一行一个 key，去重、去空白，追加到渠道密钥列表 */
  const handleBulkImport = async () => {
    if (isVertexChannel) {
      return;
    }

    const newKeys = bulkImportText
      .split('\n')
      .map((k) => k.trim())
      .filter((k) => k.length > 0);
    if (newKeys.length === 0) {
      return;
    }

    try {
      const latest = await fetchCredentialSnapshot();
      if (latest.type === 'gemini_vertex') {
        return;
      }
      const keys = latest.credentials.apiKeys ?? [];
      const existing = new Set(keys.map(({ key }) => key.trim()));
      const deduped = [...new Set(newKeys)].filter((key) => !existing.has(key)).map((key) => ({ key }));
      if (deduped.length > 0) {
        await saveCredentials({ ...latest.credentials, apiKeys: [...keys, ...deduped] });
      } else {
        setCredentialSnapshot(latest.credentials);
      }
      setBulkImportText('');
    } catch {
      // handled by hook
    }
  };

  /** 删除 key，并通过 deleteDisabledAPIKeys 一并清理禁用记录。 */
  const deleteKeys = async (keysToDelete: string[]) => {
    if (keysToDelete.length === 0) {
      return;
    }

    const latest = await fetchCredentialSnapshot();
    const { credentials } = latest;
    const removed = new Set(keysToDelete);
    const nextCredentials = {
      ...credentials,
      apiKeys: credentials.apiKeys?.filter(({ key }) => !removed.has(key)),
      vertexApiKeys: credentials.vertexApiKeys?.filter(({ apiKey }) => !removed.has(apiKey)),
    };
    if (!canSaveDeletedCredentials(latest, nextCredentials)) {
      return;
    }

    const disabledRecordKeys = new Set(latest.disabledAPIKeys.map(({ key }) => key));
    const disabledToDelete = keysToDelete.filter((key) => disabledRecordKeys.has(key));
    if (disabledToDelete.length > 0) {
      await deleteDisabledAPIKeys.mutateAsync({ channelID: currentRow.id, keys: disabledToDelete });
    }
    if (disabledToDelete.length < keysToDelete.length) {
      await saveCredentials(nextCredentials);
    } else {
      setCredentialSnapshot(nextCredentials);
    }
  };

  const handleDeleteSingle = async (key: string) => {
    try {
      await deleteKeys([key]);
      setConfirmDeleteKey(null);
    } catch {
      // handled by hooks
    }
  };

  const handleDeleteSelected = async () => {
    if (selectedKeys.size === 0 || selectedKeys.size >= validKeys.length) {
      return;
    }
    try {
      await deleteKeys(Array.from(selectedKeys));
      setConfirmDeleteSelected(false);
      setSelectedKeys(new Set());
    } catch {
      // handled by hooks
    }
  };

  const handleTestSingle = async (key: string) => {
    if (testingKey) {
      return;
    }
    setTestingKey(key);
    try {
      const result = await testSingleKey.mutateAsync({
        channelID: currentRow.id,
        key,
        modelID: currentRow.defaultTestModel || undefined,
      });
      if (!abortRef.current) {
        setTestResults((prev) => ({ ...prev, [key]: result }));
      }
    } catch {
      if (!abortRef.current) {
        setTestResults((prev) => ({
          ...prev,
          [key]: { keyPrefix: maskAPIKey(key), success: false, latency: 0, error: t('channels.dialogs.testAPIKeys.requestFailed'), disabled: false },
        }));
      }
    } finally {
      if (!abortRef.current) {
        setTestingKey(null);
      }
    }
  };

  const handleTestSelected = async () => {
    const keysToTest = validKeys.filter((key) => selectedKeys.has(key));
    if (keysToTest.length === 0 || testingKey) {
      return;
    }

    abortRef.current = false;
    for (const key of keysToTest) {
      if (abortRef.current) {
        break;
      }
      setTestingKey(key);
      try {
        const result = await testSingleKey.mutateAsync({
          channelID: currentRow.id,
          key,
          modelID: currentRow.defaultTestModel || undefined,
        });
        if (!abortRef.current) {
          setTestResults((prev) => ({ ...prev, [key]: result }));
        }
      } catch {
        if (!abortRef.current) {
          setTestResults((prev) => ({
            ...prev,
            [key]: { keyPrefix: maskAPIKey(key), success: false, latency: 0, error: t('channels.dialogs.testAPIKeys.requestFailed'), disabled: false },
          }));
        }
      }
      if (!abortRef.current) {
        setTestingKey(null);
      }
    }
    setTestingKey(null);
  };

  const handleToggleDisable = async (key: string) => {
    try {
      await disableAPIKey.mutateAsync({ channelID: currentRow.id, key });
      setConfirmDisableKey(null);
      setConfirmKeepDisabledKey(null);
    } catch {
      // handled by hooks
    }
  };

  const handleToggleEnable = async (key: string) => {
    try {
      await enableAPIKey.mutateAsync({ channelID: currentRow.id, key });
      setTestResults((prev) => {
        const next = { ...prev };
        delete next[key];
        return next;
      });
      setConfirmEnableKey(null);
    } catch {
      // handled by hooks
    }
  };

  /** Removes one service account row; disabled records for its ref are pruned server-side. */
  const handleDeleteServiceAccount = async (credentialRef: string) => {
    try {
      const latest = await fetchCredentialSnapshot();
      if (latest.type === 'gemini_vertex') {
        const { credentials } = latest;
        const nextCredentials = {
          ...credentials,
          vertexServiceAccounts: credentials.vertexServiceAccounts?.filter((account) => account.credentialRef !== credentialRef),
        };
        if (canSaveDeletedCredentials(latest, nextCredentials)) {
          await saveCredentials(nextCredentials);
        }
      }
      setConfirmDeleteServiceAccount(null);
    } catch {
      // handled by hook
    }
  };

  const handleSelectAll = () => {
    if (selectedKeys.size === validKeys.length) {
      setSelectedKeys(new Set());
    } else {
      setSelectedKeys(new Set(validKeys));
    }
  };

  const isAllSelected = validKeys.length > 0 && selectedKeys.size === validKeys.length;
  const isSomeSelected = selectedKeys.size > 0 && selectedKeys.size < validKeys.length;

  const getKeyResult = (key: string): TestAPIKeyResult | undefined => testResults[key];
  const isKeyDisabled = (key: string) => effectivelyDisabledSet.has(key);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[90vh] flex-col overflow-hidden sm:max-w-4xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <IconKey className='h-5 w-5' />
            {t('channels.dialogs.keyManagement.title')}
          </DialogTitle>
          <DialogDescription>{t('channels.dialogs.keyManagement.description', { name: currentRow.name })}</DialogDescription>
        </DialogHeader>

        <div className='min-h-0 flex-1 space-y-4 overflow-y-auto'>
          {/* 批量导入区 */}
          <div className='rounded-md border bg-muted/40 p-3'>
            <div className='flex flex-wrap items-center justify-between gap-2'>
              <div className='flex items-center gap-2 text-sm font-medium'>
                <IconUpload className='h-4 w-4' />
                {t('channels.dialogs.keyManagement.importTitle')}
              </div>
              <span className='text-muted-foreground text-xs'>{t('channels.dialogs.keyManagement.importHint')}</span>
            </div>
            <div className='mt-2 flex items-start gap-2'>
              <Textarea
                value={bulkImportText}
                onChange={(e) => setBulkImportText(e.target.value)}
                placeholder={t('channels.dialogs.keyManagement.importPlaceholder')}
                className='min-h-[64px] flex-1 font-mono text-xs'
                disabled={isVertexChannel}
              />
              <Button onClick={handleBulkImport} disabled={isVertexChannel || isPending || bulkImportText.trim().length === 0}>
                {updateChannel.isPending ? <IconLoader2 className='mr-2 h-4 w-4 animate-spin' /> : <IconUpload className='mr-2 h-4 w-4' />}
                {t('channels.dialogs.keyManagement.importButton')}
              </Button>
            </div>
          </div>

          {/* 表格 */}
          <div className='flex min-h-0 flex-1 flex-col overflow-hidden rounded-lg border'>
            {/* 批量操作头 */}
            <div className='flex flex-wrap items-center justify-between gap-4 rounded-t-lg border-b bg-muted/40 px-4 py-2'>
              <div className='flex items-center gap-2'>
                <Checkbox
                  checked={isAllSelected || (isSomeSelected && 'indeterminate')}
                  onCheckedChange={handleSelectAll}
                  aria-label={t('common.columns.selectAll')}
                />
                <span className='text-muted-foreground text-sm'>
                  {selectedKeys.size > 0
                    ? t('channels.dialogs.keyManagement.selectedCount', { count: selectedKeys.size })
                    : t('channels.dialogs.keyManagement.totalCount', { count: validKeys.length })}
                </span>
              </div>
              <div className='flex items-center gap-1.5'>
                <Button size='sm' variant='outline' onClick={handleTestSelected} disabled={isPending || selectedKeys.size === 0}>
                  <IconPlayerPlay className='mr-1 h-3.5 w-3.5' />
                  {t('channels.dialogs.keyManagement.testSelected', { count: selectedKeys.size })}
                </Button>
                <Popover open={confirmDeleteSelected} onOpenChange={setConfirmDeleteSelected}>
                  <PopoverTrigger asChild>
                    <Button
                      size='sm'
                      variant='outline'
                      className='text-destructive'
                      disabled={isPending || selectedKeys.size === 0 || selectedKeys.size >= validKeys.length}
                    >
                      <IconTrash className='mr-1 h-3.5 w-3.5' />
                      {t('channels.dialogs.keyManagement.deleteSelected', { count: selectedKeys.size })}
                    </Button>
                  </PopoverTrigger>
                  <PopoverContent className='w-80'>
                    <div className='flex flex-col gap-3'>
                      <p className='text-sm'>
                        {t('channels.dialogs.keyManagement.confirmDeleteSelected', { count: selectedKeys.size })}
                      </p>
                      <div className='flex justify-end gap-2'>
                        <Button size='sm' variant='outline' onClick={() => setConfirmDeleteSelected(false)}>
                          {t('common.buttons.cancel')}
                        </Button>
                        <Button size='sm' variant='destructive' onClick={handleDeleteSelected} disabled={isPending}>
                          {t('common.buttons.confirm')}
                        </Button>
                      </div>
                    </div>
                  </PopoverContent>
                </Popover>
              </div>
            </div>

            <div className='min-h-0 flex-1 overflow-y-auto'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className='w-12'></TableHead>
                    <TableHead>{t('channels.dialogs.keyManagement.keyColumn')}</TableHead>
                    <TableHead className='w-40'>{t('channels.dialogs.keyManagement.statusColumn')}</TableHead>
                    <TableHead className='w-28'>{t('channels.dialogs.keyManagement.latencyColumn')}</TableHead>
                    <TableHead className='w-36'>{t('channels.dialogs.keyManagement.actionsColumn')}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {disabledLoading && validKeys.length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={5} className='h-24 text-center'>
                        <IconLoader2 className='text-muted-foreground mx-auto h-5 w-5 animate-spin' />
                      </TableCell>
                    </TableRow>
                  ) : validKeys.length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={5} className='h-32 text-center text-sm text-muted-foreground'>
                        {t('channels.dialogs.keyManagement.noKeys')}
                      </TableCell>
                    </TableRow>
                  ) : (
                    validEntries.map(({ key, name }) => {
                      const isTesting = testingKey === key;
                      const isDisabled = isKeyDisabled(key);
                      const disabledKey = disabledKeys.find((item) => item.key === key);
                      const isQuotaDisabled = disabledKey?.quotaDisabled === true;
                      const result = getKeyResult(key);
                      const handleCopy = async () => {
                        try {
                          await copyTextToClipboard(key);
                          toast.success(t('channels.dialogs.keyManagement.copySuccess'));
                        } catch {
                          toast.error(t('common.errors.copyFailed'));
                        }
                      };
                      return (
                        <TableRow key={key}>
                          <TableCell>
                            <Checkbox
                              checked={selectedKeys.has(key)}
                              onCheckedChange={(checked) => {
                                setSelectedKeys((prev) => {
                                  const next = new Set(prev);
                                  if (checked) {
                                    next.add(key);
                                  } else {
                                    next.delete(key);
                                  }
                                  return next;
                                });
                              }}
                            />
                          </TableCell>
                          <TableCell className='font-medium'>
                            <div className='flex items-center gap-2'>
                              {isTesting && <IconLoader2 className='h-3 w-3 animate-spin text-muted-foreground' />}
                              <code className='bg-muted rounded px-2 py-0.5 font-mono text-sm'>
                                {result ? result.keyPrefix : maskAPIKey(key)}
                              </code>
                              {name?.trim() && <span className='text-sm font-medium'>{name.trim()}</span>}
                            </div>
                            {isQuotaDisabled && (
                              <div className='mt-1 text-xs text-muted-foreground'>
                                {t('channels.dialogs.keyManagement.quotaDisabled')}
                              </div>
                            )}
                            {result?.error && (
                              <div className='mt-1 flex items-start gap-1 text-xs text-destructive'>
                                <IconAlertTriangle className='mt-0.5 h-3 w-3 shrink-0' />
                                <span className='whitespace-normal break-all'>{result.error}</span>
                              </div>
                            )}
                          </TableCell>
                          <TableCell>
                            {isDisabled ? (
                              <Badge variant='secondary'>{t('channels.dialogs.keyManagement.disabled')}</Badge>
                            ) : result ? (
                              result.success ? (
                                <Badge variant='default' className='border-green-200 bg-green-100 text-green-800'>
                                  {t('channels.dialogs.keyManagement.success')}
                                </Badge>
                              ) : (
                                <Badge variant='destructive'>{t('channels.dialogs.keyManagement.failed')}</Badge>
                              )
                            ) : (
                              <span className='text-muted-foreground'>-</span>
                            )}
                          </TableCell>
                          <TableCell>{result && result.latency > 0 ? `${result.latency.toFixed(2)}s` : '-'}</TableCell>
                          <TableCell>
                            <div className='flex items-center gap-0.5'>
                              <Tooltip>
                                <TooltipTrigger asChild>
                                  <Button size='sm' variant='ghost' className='h-7 w-7 p-0' onClick={() => handleTestSingle(key)} disabled={isPending}>
                                    <IconPlayerPlay className='h-4 w-4' />
                                  </Button>
                                </TooltipTrigger>
                                <TooltipContent>{t('channels.dialogs.keyManagement.test')}</TooltipContent>
                              </Tooltip>
                              <Tooltip>
                                <TooltipTrigger asChild>
                                  <Button size='sm' variant='ghost' className='h-7 w-7 p-0' onClick={handleCopy}>
                                    <IconCopy className='h-4 w-4' />
                                  </Button>
                                </TooltipTrigger>
                                <TooltipContent>{t('channels.dialogs.keyManagement.copy')}</TooltipContent>
                              </Tooltip>

                              {isDisabled ? (
                                <>
                                  <Popover open={confirmEnableKey === key} onOpenChange={(o) => setConfirmEnableKey(o ? key : null)}>
                                    <PopoverTrigger asChild>
                                      <Button size='sm' variant='ghost' className='h-7 w-7 p-0' disabled={isPending}>
                                        <IconRefresh className='h-4 w-4' />
                                      </Button>
                                    </PopoverTrigger>
                                    <PopoverContent className='w-64'>
                                      <div className='flex flex-col gap-3'>
                                        <p className='text-sm'>{t('channels.dialogs.keyManagement.confirmEnable')}</p>
                                        <div className='flex justify-end gap-2'>
                                          <Button size='sm' variant='outline' onClick={() => setConfirmEnableKey(null)}>
                                            {t('common.buttons.cancel')}
                                          </Button>
                                          <Button size='sm' onClick={() => handleToggleEnable(key)} disabled={isPending}>
                                            {t('common.buttons.confirm')}
                                          </Button>
                                        </div>
                                      </div>
                                    </PopoverContent>
                                  </Popover>
                                  {isQuotaDisabled && (
                                    <Popover
                                      open={confirmKeepDisabledKey === key}
                                      onOpenChange={(o) => setConfirmKeepDisabledKey(o ? key : null)}
                                    >
                                      <PopoverTrigger asChild>
                                        <Button size='sm' variant='outline' className='h-7 px-2' disabled={isPending}>
                                          {t('channels.dialogs.keyManagement.keepDisabled')}
                                        </Button>
                                      </PopoverTrigger>
                                      <PopoverContent className='w-72'>
                                        <div className='flex flex-col gap-3'>
                                          <p className='text-sm'>
                                            {t('channels.dialogs.keyManagement.confirmKeepDisabled')}
                                          </p>
                                          <div className='flex justify-end gap-2'>
                                            <Button size='sm' variant='outline' onClick={() => setConfirmKeepDisabledKey(null)}>
                                              {t('common.buttons.cancel')}
                                            </Button>
                                            <Button size='sm' onClick={() => handleToggleDisable(key)} disabled={isPending}>
                                              {t('common.buttons.confirm')}
                                            </Button>
                                          </div>
                                        </div>
                                      </PopoverContent>
                                    </Popover>
                                  )}
                                </>
                              ) : (
                                <Popover open={confirmDisableKey === key} onOpenChange={(o) => setConfirmDisableKey(o ? key : null)}>
                                  <PopoverTrigger asChild>
                                    <Button size='sm' variant='ghost' className='h-7 w-7 p-0' disabled={isPending || enabledCredentialCount <= 1}>
                                      <IconAlertTriangle className='h-4 w-4' />
                                    </Button>
                                  </PopoverTrigger>
                                  <PopoverContent className='w-64'>
                                    <div className='flex flex-col gap-3'>
                                      <p className='text-sm'>{t('channels.dialogs.keyManagement.confirmDisable')}</p>
                                      <div className='flex justify-end gap-2'>
                                        <Button size='sm' variant='outline' onClick={() => setConfirmDisableKey(null)}>
                                          {t('common.buttons.cancel')}
                                        </Button>
                                        <Button size='sm' onClick={() => handleToggleDisable(key)} disabled={isPending}>
                                          {t('common.buttons.confirm')}
                                        </Button>
                                      </div>
                                    </div>
                                  </PopoverContent>
                                </Popover>
                              )}

                              <Popover open={confirmDeleteKey === key} onOpenChange={(o) => setConfirmDeleteKey(o ? key : null)}>
                                <PopoverTrigger asChild>
                                  <Button size='sm' variant='ghost' className='text-destructive h-7 w-7 p-0' disabled={isPending || isLastKey}>
                                    <IconTrash className='h-4 w-4' />
                                  </Button>
                                </PopoverTrigger>
                                <PopoverContent className='w-64'>
                                  <div className='flex flex-col gap-3'>
                                    <p className='text-sm'>{t('channels.dialogs.keyManagement.confirmDelete')}</p>
                                    <div className='flex justify-end gap-2'>
                                      <Button size='sm' variant='outline' onClick={() => setConfirmDeleteKey(null)}>
                                        {t('common.buttons.cancel')}
                                      </Button>
                                      <Button size='sm' variant='destructive' onClick={() => handleDeleteSingle(key)} disabled={isPending}>
                                        {t('common.buttons.confirm')}
                                      </Button>
                                    </div>
                                  </div>
                                </PopoverContent>
                              </Popover>
                            </div>
                          </TableCell>
                        </TableRow>
                      );
                    })
                  )}
                </TableBody>
              </Table>
            </div>
          </div>

          {/* Service account rows come after the API keys and act on credentialRef only:
              the JSON body never appears in the table, the copy action, or a tooltip. */}
          {isVertexChannel && (
            <div className='flex shrink-0 flex-col overflow-hidden rounded-lg border'>
              <div className='flex flex-wrap items-center justify-between gap-4 border-b bg-muted/40 px-4 py-2'>
                <div className='flex items-center gap-2'>
                  <IconKey className='text-muted-foreground h-4 w-4' />
                  <span className='text-sm font-medium'>{t('channels.dialogs.keyManagement.serviceAccountTitle')}</span>
                  <span className='text-muted-foreground text-xs'>
                    {t('channels.dialogs.keyManagement.serviceAccountCount', { count: serviceAccounts.length })}
                  </span>
                </div>
                <Button size='sm' variant='outline' onClick={() => setOpen('edit')}>
                  <IconPencil className='mr-1 h-3.5 w-3.5' />
                  {t('channels.dialogs.keyManagement.serviceAccountManage')}
                </Button>
              </div>

              <div className='max-h-64 overflow-y-auto'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>{t('channels.dialogs.keyManagement.serviceAccountColumn')}</TableHead>
                      <TableHead className='w-32'>{t('channels.dialogs.keyManagement.serviceAccountProjectColumn')}</TableHead>
                      <TableHead className='w-40'>{t('channels.dialogs.keyManagement.statusColumn')}</TableHead>
                      <TableHead className='w-28'>{t('channels.dialogs.keyManagement.latencyColumn')}</TableHead>
                      <TableHead className='w-36'>{t('channels.dialogs.keyManagement.actionsColumn')}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {serviceAccounts.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={5} className='h-20 text-center text-sm text-muted-foreground'>
                          {t('channels.dialogs.keyManagement.serviceAccountEmpty')}
                        </TableCell>
                      </TableRow>
                    ) : (
                      serviceAccounts.map((account, index) => {
                        const credentialRef = account.credentialRef ?? '';
                        const identity = getVertexServiceAccountIdentity(account.jsonData);
                        const isTesting = credentialRef.length > 0 && testingKey === credentialRef;
                        const isDisabled = credentialRef.length > 0 && isKeyDisabled(credentialRef);
                        const result = credentialRef.length > 0 ? getKeyResult(credentialRef) : undefined;
                        const displayName = identity.clientEmail || maskVertexCredentialRef(credentialRef);
                        return (
                          <TableRow key={credentialRef || `${identity.clientEmail}-${index}`}>
                            <TableCell className='font-medium'>
                              <div className='flex items-center gap-2'>
                                {isTesting && <IconLoader2 className='h-3 w-3 animate-spin text-muted-foreground' />}
                                <code className='bg-muted rounded px-2 py-0.5 font-mono text-xs'>
                                  {result ? result.keyPrefix : displayName}
                                </code>
                              </div>
                              {result?.error && (
                                <div className='mt-1 flex items-start gap-1 text-xs text-destructive'>
                                  <IconAlertTriangle className='mt-0.5 h-3 w-3 shrink-0' />
                                  <span className='whitespace-normal break-all'>{result.error}</span>
                                </div>
                              )}
                            </TableCell>
                            <TableCell>
                              <div className='font-mono text-xs'>{account.projectID || '-'}</div>
                              <div className='text-muted-foreground text-xs'>{account.region || 'global'}</div>
                            </TableCell>
                            <TableCell>
                              {isDisabled ? (
                                <Badge variant='secondary'>{t('channels.dialogs.keyManagement.disabled')}</Badge>
                              ) : result ? (
                                result.success ? (
                                  <Badge variant='default' className='border-green-200 bg-green-100 text-green-800'>
                                    {t('channels.dialogs.keyManagement.success')}
                                  </Badge>
                                ) : (
                                  <Badge variant='destructive'>{t('channels.dialogs.keyManagement.failed')}</Badge>
                                )
                              ) : (
                                <span className='text-muted-foreground'>-</span>
                              )}
                            </TableCell>
                            <TableCell>{result && result.latency > 0 ? `${result.latency.toFixed(2)}s` : '-'}</TableCell>
                            <TableCell>
                              <div className='flex items-center gap-0.5'>
                                <Tooltip>
                                  <TooltipTrigger asChild>
                                    <Button
                                      size='sm'
                                      variant='ghost'
                                      className='h-7 w-7 p-0'
                                      onClick={() => handleTestSingle(credentialRef)}
                                      aria-label={t('channels.dialogs.keyManagement.test')}
                                      disabled={isPending || credentialRef.length === 0}
                                    >
                                      <IconPlayerPlay className='h-4 w-4' />
                                    </Button>
                                  </TooltipTrigger>
                                  <TooltipContent>{t('channels.dialogs.keyManagement.test')}</TooltipContent>
                                </Tooltip>

                                {isDisabled ? (
                                  <Popover
                                    open={confirmEnableKey === credentialRef}
                                    onOpenChange={(o) => setConfirmEnableKey(o ? credentialRef : null)}
                                  >
                                    <PopoverTrigger asChild>
                                      <Button size='sm' variant='ghost' className='h-7 w-7 p-0' disabled={isPending} aria-label={t('channels.dialogs.keyManagement.enable')}>
                                        <IconRefresh className='h-4 w-4' />
                                      </Button>
                                    </PopoverTrigger>
                                    <PopoverContent className='w-64'>
                                      <div className='flex flex-col gap-3'>
                                        <p className='text-sm'>{t('channels.dialogs.keyManagement.confirmEnable')}</p>
                                        <div className='flex justify-end gap-2'>
                                          <Button size='sm' variant='outline' onClick={() => setConfirmEnableKey(null)}>
                                            {t('common.buttons.cancel')}
                                          </Button>
                                          <Button size='sm' onClick={() => handleToggleEnable(credentialRef)} disabled={isPending}>
                                            {t('common.buttons.confirm')}
                                          </Button>
                                        </div>
                                      </div>
                                    </PopoverContent>
                                  </Popover>
                                ) : (
                                  <Popover
                                    open={confirmDisableKey === credentialRef}
                                    onOpenChange={(o) => setConfirmDisableKey(o ? credentialRef : null)}
                                  >
                                    <PopoverTrigger asChild>
                                      <Button
                                        size='sm'
                                        variant='ghost'
                                        className='h-7 w-7 p-0'
                                        disabled={isPending || enabledCredentialCount <= 1 || credentialRef.length === 0}
                                        aria-label={t('channels.dialogs.keyManagement.disable')}
                                      >
                                        <IconAlertTriangle className='h-4 w-4' />
                                      </Button>
                                    </PopoverTrigger>
                                    <PopoverContent className='w-64'>
                                      <div className='flex flex-col gap-3'>
                                        <p className='text-sm'>{t('channels.dialogs.keyManagement.confirmDisable')}</p>
                                        <div className='flex justify-end gap-2'>
                                          <Button size='sm' variant='outline' onClick={() => setConfirmDisableKey(null)}>
                                            {t('common.buttons.cancel')}
                                          </Button>
                                          <Button size='sm' onClick={() => handleToggleDisable(credentialRef)} disabled={isPending}>
                                            {t('common.buttons.confirm')}
                                          </Button>
                                        </div>
                                      </div>
                                    </PopoverContent>
                                  </Popover>
                                )}

                                <Popover
                                  open={confirmDeleteServiceAccount === credentialRef}
                                  onOpenChange={(o) => setConfirmDeleteServiceAccount(o ? credentialRef : null)}
                                >
                                  <PopoverTrigger asChild>
                                    <Button
                                      size='sm'
                                      variant='ghost'
                                      className='text-destructive h-7 w-7 p-0'
                                      disabled={isPending || isLastKey || credentialRef.length === 0}
                                      aria-label={t('channels.dialogs.keyManagement.delete')}
                                    >
                                      <IconTrash className='h-4 w-4' />
                                    </Button>
                                  </PopoverTrigger>
                                  <PopoverContent className='w-64'>
                                    <div className='flex flex-col gap-3'>
                                      <p className='text-sm'>{t('channels.dialogs.keyManagement.confirmDelete')}</p>
                                      <div className='flex justify-end gap-2'>
                                        <Button size='sm' variant='outline' onClick={() => setConfirmDeleteServiceAccount(null)}>
                                          {t('common.buttons.cancel')}
                                        </Button>
                                        <Button
                                          size='sm'
                                          variant='destructive'
                                          onClick={() => handleDeleteServiceAccount(credentialRef)}
                                          disabled={isPending}
                                        >
                                          {t('common.buttons.confirm')}
                                        </Button>
                                      </div>
                                    </div>
                                  </PopoverContent>
                                </Popover>
                              </div>
                            </TableCell>
                          </TableRow>
                        );
                      })
                    )}
                  </TableBody>
                </Table>
              </div>
            </div>
          )}
        </div>

        <DialogFooter align='between' className='items-center'>
          <div className='text-muted-foreground text-xs'>
            {isPending ? t('channels.dialogs.keyManagement.processing') : t('channels.dialogs.keyManagement.footerHint')}
          </div>
          <Button variant='outline' onClick={handleClose}>
            {t('common.buttons.close')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
