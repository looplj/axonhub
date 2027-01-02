'use client';

import React, { useState, useEffect } from 'react';
import { Download, Upload, Loader2, AlertCircle, CheckCircle2, Clock, Play } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Input } from '@/components/ui/input';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import {
  useBackup,
  useRestore,
  useAutoBackupSettings,
  useUpdateAutoBackupSettings,
  useTriggerAutoBackup,
  BackupOptionsInput,
  RestoreOptionsInput,
  BackupFrequency,
} from '../data/system';
import { useDataStorages } from '@/features/data-storages/data/data-storages';
import { extractNumberID } from '@/lib/utils';

export function BackupSettings() {
  const { t } = useTranslation();
  const backup = useBackup();
  const restore = useRestore();
  const autoBackupSettings = useAutoBackupSettings();
  const updateAutoBackupSettings = useUpdateAutoBackupSettings();
  const triggerBackup = useTriggerAutoBackup();
  const dataStorages = useDataStorages({ first: 100 });
  const availableStorages = dataStorages.data?.edges
    ?.map(e => e.node)
    ?.filter(s => s.status === 'active' && s.type !== 'database') ?? [];

  const [backupOptions, setBackupOptions] = useState<BackupOptionsInput>({
    includeProjects: false,
    includeSystemConfigs: false,
    includeChannels: true,
    includeModelPrices: true,
    includeModels: true,
    includeAPIKeys: false,
    includeUsageStats: true,
    includeRequestLogs: false,
  });

  const [userMappings, setUserMappings] = useState<NonNullable<RestoreOptionsInput['organizationUserMappings']>>([]);
  const [restoreOptions, setRestoreOptions] = useState<RestoreOptionsInput>({
    includeProjects: false,
    projectConflictStrategy: 'error',
    includeSystemConfigs: true,
    includeChannels: true,
    includeModelPrices: true,
    includeModels: true,
    includeAPIKeys: false,
    includeUsageStats: true,
    includeRequestLogs: false,
    channelConflictStrategy: 'skip',
    modelConflictStrategy: 'skip',
    modelPriceConflictStrategy: 'skip',
    apiKeyConflictStrategy: 'skip',
  });

  const [selectedFile, setSelectedFile] = useState<File | null>(null);

  const [autoBackupForm, setAutoBackupForm] = useState({
    enabled: false,
    frequency: 'daily' as BackupFrequency,
    dataStorageID: 0,
    includeSystemConfigs: false,
    includeChannels: true,
    includeModels: true,
    includeAPIKeys: false,
    includeModelPrices: true,
    includeUsageStats: false,
    includeRequestLogs: false,
    retentionDays: 0,
  });

  const isStorageSelected = autoBackupForm.dataStorageID > 0;
   const isDirty = React.useMemo(() => {
     if (!autoBackupSettings.data) return true;
     return (
       autoBackupForm.enabled !== autoBackupSettings.data.enabled ||
       autoBackupForm.frequency !== autoBackupSettings.data.frequency ||
       autoBackupForm.dataStorageID !== autoBackupSettings.data.dataStorageID ||
       autoBackupForm.includeSystemConfigs !== autoBackupSettings.data.includeSystemConfigs ||
       autoBackupForm.includeChannels !== autoBackupSettings.data.includeChannels ||
       autoBackupForm.includeModels !== autoBackupSettings.data.includeModels ||
       autoBackupForm.includeAPIKeys !== autoBackupSettings.data.includeAPIKeys ||
       autoBackupForm.includeModelPrices !== autoBackupSettings.data.includeModelPrices ||
       autoBackupForm.includeUsageStats !== autoBackupSettings.data.includeUsageStats ||
       autoBackupForm.includeRequestLogs !== autoBackupSettings.data.includeRequestLogs ||
       autoBackupForm.retentionDays !== autoBackupSettings.data.retentionDays
     );
   }, [autoBackupForm, autoBackupSettings.data]);

  useEffect(() => {
    if (autoBackupSettings.data) {
      setAutoBackupForm({
        enabled: autoBackupSettings.data.enabled,
        frequency: autoBackupSettings.data.frequency,
        dataStorageID: autoBackupSettings.data.dataStorageID,
        includeSystemConfigs: autoBackupSettings.data.includeSystemConfigs,
        includeChannels: autoBackupSettings.data.includeChannels,
        includeModels: autoBackupSettings.data.includeModels,
        includeAPIKeys: autoBackupSettings.data.includeAPIKeys,
        includeModelPrices: autoBackupSettings.data.includeModelPrices,
        includeUsageStats: autoBackupSettings.data.includeUsageStats,
        includeRequestLogs: autoBackupSettings.data.includeRequestLogs,
        retentionDays: autoBackupSettings.data.retentionDays,
      });
    }
  }, [autoBackupSettings.data]);

  const handleBackup = () => {
    backup.mutate(backupOptions);
  };

  const handleFileChange = (event: React.ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    setUserMappings([]);
    setSelectedFile(file ?? null);
  };

  const handleRestore = () => {
    if (!selectedFile) return;
    const organizationUserMappings = restoreOptions.includeProjects
      ? userMappings.map(({ sourceEmail, destinationEmail }) => ({
          sourceEmail: sourceEmail.trim(),
          destinationEmail: destinationEmail.trim(),
        }))
      : undefined;
    restore.mutate({ file: selectedFile, input: { ...restoreOptions, organizationUserMappings } });
  };

  const handleSaveAutoBackup = () => {
    updateAutoBackupSettings.mutate({
      enabled: autoBackupForm.enabled,
      frequency: autoBackupForm.frequency,
      dataStorageID: autoBackupForm.dataStorageID,
      includeSystemConfigs: autoBackupForm.includeSystemConfigs,
      includeChannels: autoBackupForm.includeChannels,
      includeModels: autoBackupForm.includeModels,
      includeAPIKeys: autoBackupForm.includeAPIKeys,
      includeModelPrices: autoBackupForm.includeModelPrices,
      includeUsageStats: autoBackupForm.includeUsageStats,
      includeRequestLogs: autoBackupForm.includeRequestLogs,
      retentionDays: autoBackupForm.retentionDays,
    });
  };

  const handleTriggerBackup = () => {
    triggerBackup.mutate();
  };

  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <Download className="h-5 w-5" />
            {t('system.backup.title')}
          </CardTitle>
          <CardDescription>{t('system.backup.description')}</CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="space-y-4">
            <div className="flex items-center justify-between">
              <Label htmlFor="include-projects">{t('system.backup.includeProjects')}</Label>
              <Switch
                id="include-projects"
                checked={backupOptions.includeProjects}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeProjects: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="include-system-configs">{t('system.backup.includeSystemConfigs')}</Label>
              <Switch
                id="include-system-configs"
                checked={backupOptions.includeSystemConfigs}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeSystemConfigs: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="include-channels">{t('system.backup.includeChannels')}</Label>
              <Switch
                id="include-channels"
                checked={backupOptions.includeChannels}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeChannels: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="include-model-prices">{t('system.backup.includeModelPrices')}</Label>
              <Switch
                id="include-model-prices"
                checked={backupOptions.includeModelPrices}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeModelPrices: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="include-models">{t('system.backup.includeModels')}</Label>
              <Switch
                id="include-models"
                checked={backupOptions.includeModels}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeModels: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="include-apikeys">{t('system.backup.includeAPIKeys')}</Label>
              <Switch
                id="include-apikeys"
                checked={backupOptions.includeAPIKeys}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeAPIKeys: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="include-usage-stats">{t('system.backup.includeUsageStats')}</Label>
              <Switch
                id="include-usage-stats"
                checked={backupOptions.includeUsageStats}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeUsageStats: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="include-request-logs">{t('system.backup.includeRequestLogs')}</Label>
              <Switch
                id="include-request-logs"
                checked={backupOptions.includeRequestLogs}
                onCheckedChange={(checked) => setBackupOptions({ ...backupOptions, includeRequestLogs: checked })}
              />
            </div>
          </div>
          <Button onClick={handleBackup} disabled={backup.isPending} className="w-full">
            {backup.isPending ? (
              <>
                <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                {t('system.backup.backingUp')}
              </>
            ) : (
              <>
                <Download className="mr-2 h-4 w-4" />
                {t('system.backup.createBackup')}
              </>
            )}
          </Button>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <Upload className="h-5 w-5" />
            {t('system.restore.title')}
          </CardTitle>
          <CardDescription>{t('system.restore.description')}</CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="space-y-2">
            <Label htmlFor="backup-file">{t('system.restore.selectFile')}</Label>
            <input
              id="backup-file"
              type="file"
              accept=".json"
              onChange={handleFileChange}
              className="flex h-10 w-full rounded-md border border-input bg-background px-3 py-2 text-sm file:border-0 file:bg-transparent file:text-sm file:font-medium placeholder:text-muted-foreground focus-visible:border-ring focus-visible:outline-2 focus-visible:outline-foreground focus-visible:outline-offset-1 disabled:cursor-not-allowed disabled:opacity-50"
            />
            {selectedFile && (
              <div className="flex items-center gap-2 text-sm text-muted-foreground">
                <CheckCircle2 className="h-4 w-4 text-green-500" />
                {selectedFile.name}
              </div>
            )}
          </div>
          <div className="space-y-4">
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-projects">{t('system.backup.includeProjects')}</Label>
                <Switch
                  id="restore-include-projects"
                  checked={restoreOptions.includeProjects}
                  disabled={!selectedFile}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeProjects: checked })}
                />
              </div>
              <Select
                value={restoreOptions.projectConflictStrategy}
                disabled={!selectedFile || !restoreOptions.includeProjects}
                onValueChange={(value: 'skip' | 'overwrite' | 'error') =>
                  setRestoreOptions({ ...restoreOptions, projectConflictStrategy: value })
                }
              >
                <SelectTrigger aria-label={t('system.restore.projectConflict')} className="w-32">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(['error', 'skip', 'overwrite'] as const).map((strategy) => (
                    <SelectItem key={strategy} value={strategy}>{t(`system.restore.strategies.${strategy}`)}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            {selectedFile && restoreOptions.includeProjects && (
              <fieldset className="space-y-3 rounded-md border p-3" disabled={restore.isPending}>
                <legend className="px-1 text-sm font-medium">{t('system.restore.accountMapping')}</legend>
                <p className="text-muted-foreground text-sm">{t('system.restore.mappingHint')}</p>
                {userMappings.map((mapping, index) => (
                  <div key={index} className="flex flex-wrap items-end gap-2">
                    {(['sourceEmail', 'destinationEmail'] as const).map((field) => (
                      <div key={field} className="min-w-44 flex-1 space-y-1">
                        <Label htmlFor={`mapping-${field}-${index}`}>{t(`system.restore.${field}`)}</Label>
                        <Input
                          id={`mapping-${field}-${index}`}
                          type="email"
                          autoComplete="off"
                          value={mapping[field]}
                          onChange={(event) => {
                            const value = event.target.value;
                            setUserMappings((rows) => rows.map((row, i) => i === index ? { ...row, [field]: value } : row));
                          }}
                        />
                      </div>
                    ))}
                    <Button type="button" variant="outline" onClick={() => setUserMappings((rows) => rows.filter((_, i) => i !== index))}>
                      {t('system.restore.removeMapping')}
                    </Button>
                  </div>
                ))}
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => setUserMappings((rows) => [...rows, { sourceEmail: '', destinationEmail: '' }])}
                >
                  {t('system.restore.addMapping')}
                </Button>
              </fieldset>
            )}
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-system-configs">{t('system.backup.includeSystemConfigs')}</Label>
                <Switch
                  id="restore-include-system-configs"
                  checked={restoreOptions.includeSystemConfigs}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeSystemConfigs: checked })}
                  disabled={!selectedFile}
                />
              </div>
            </div>
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-channels">{t('system.backup.includeChannels')}</Label>
                <Switch
                  id="restore-include-channels"
                  checked={restoreOptions.includeChannels}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeChannels: checked })}
                  disabled={!selectedFile}
                />
              </div>
              <Select
                value={restoreOptions.channelConflictStrategy}
                onValueChange={(value: 'skip' | 'overwrite' | 'error') =>
                  setRestoreOptions({ ...restoreOptions, channelConflictStrategy: value })
                }
                disabled={!selectedFile || !restoreOptions.includeChannels}
              >
                <SelectTrigger id="channel-conflict-strategy" className="w-32">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="skip">{t('system.restore.strategies.skip')}</SelectItem>
                  <SelectItem value="overwrite">{t('system.restore.strategies.overwrite')}</SelectItem>
                  <SelectItem value="error">{t('system.restore.strategies.error')}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-models">{t('system.backup.includeModels')}</Label>
                <Switch
                  id="restore-include-models"
                  checked={restoreOptions.includeModels}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeModels: checked })}
                  disabled={!selectedFile}
                />
              </div>
              <Select
                value={restoreOptions.modelConflictStrategy}
                onValueChange={(value: 'skip' | 'overwrite' | 'error') =>
                  setRestoreOptions({ ...restoreOptions, modelConflictStrategy: value })
                }
                disabled={!selectedFile || !restoreOptions.includeModels}
              >
                <SelectTrigger id="model-conflict-strategy" className="w-32">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="skip">{t('system.restore.strategies.skip')}</SelectItem>
                  <SelectItem value="overwrite">{t('system.restore.strategies.overwrite')}</SelectItem>
                  <SelectItem value="error">{t('system.restore.strategies.error')}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-apikeys">{t('system.backup.includeAPIKeys')}</Label>
                <Switch
                  id="restore-include-apikeys"
                  checked={restoreOptions.includeAPIKeys}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeAPIKeys: checked })}
                  disabled={!selectedFile}
                />
              </div>
              <Select
                value={restoreOptions.apiKeyConflictStrategy}
                onValueChange={(value: 'skip' | 'overwrite' | 'error') =>
                  setRestoreOptions({ ...restoreOptions, apiKeyConflictStrategy: value })
                }
                disabled={!selectedFile || !restoreOptions.includeAPIKeys}
              >
                <SelectTrigger id="apikey-conflict-strategy" className="w-32">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="skip">{t('system.restore.strategies.skip')}</SelectItem>
                  <SelectItem value="overwrite">{t('system.restore.strategies.overwrite')}</SelectItem>
                  <SelectItem value="error">{t('system.restore.strategies.error')}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-model-prices">{t('system.backup.includeModelPrices')}</Label>
                <Switch
                  id="restore-include-model-prices"
                  checked={restoreOptions.includeModelPrices}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeModelPrices: checked })}
                  disabled={!selectedFile}
                />
              </div>
              <Select
                value={restoreOptions.modelPriceConflictStrategy}
                onValueChange={(value: 'skip' | 'overwrite' | 'error') =>
                  setRestoreOptions({ ...restoreOptions, modelPriceConflictStrategy: value })
                }
                disabled={!selectedFile || !restoreOptions.includeModelPrices}
              >
                <SelectTrigger id="model-price-conflict-strategy" className="w-32">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="skip">{t('system.restore.strategies.skip')}</SelectItem>
                  <SelectItem value="overwrite">{t('system.restore.strategies.overwrite')}</SelectItem>
                  <SelectItem value="error">{t('system.restore.strategies.error')}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-usage-stats">{t('system.backup.includeUsageStats')}</Label>
                <Switch
                  id="restore-include-usage-stats"
                  checked={restoreOptions.includeUsageStats}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeUsageStats: checked })}
                  disabled={!selectedFile}
                />
              </div>
            </div>
            <div className="flex items-center gap-4">
              <div className="flex flex-1 items-center justify-between">
                <Label htmlFor="restore-include-request-logs">{t('system.backup.includeRequestLogs')}</Label>
                <Switch
                  id="restore-include-request-logs"
                  checked={restoreOptions.includeRequestLogs}
                  onCheckedChange={(checked) => setRestoreOptions({ ...restoreOptions, includeRequestLogs: checked })}
                  disabled={!selectedFile}
                />
              </div>
            </div>
          </div>
          <Button
            onClick={handleRestore}
            disabled={
              restore.isPending || !selectedFile ||
              (restoreOptions.includeProjects && userMappings.some((row) => !row.sourceEmail.trim() || !row.destinationEmail.trim()))
            }
            className="w-full"
            variant="destructive"
          >
            {restore.isPending ? (
              <>
                <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                {t('system.restore.restoring')}
              </>
            ) : (
              <>
                <Upload className="mr-2 h-4 w-4" />
                {t('system.restore.restoreBackup')}
              </>
            )}
          </Button>
          <div className="flex items-start gap-2 rounded-md bg-yellow-50 p-3 text-sm text-yellow-800 dark:bg-yellow-900/20 dark:text-yellow-200">
            <AlertCircle className="mt-0.5 h-4 w-4 flex-shrink-0" />
            <p>{t('system.restore.warning')}</p>
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <Clock className="h-5 w-5" />
            {t('system.autoBackup.title')}
          </CardTitle>
          <CardDescription>{t('system.autoBackup.description')}</CardDescription>
        </CardHeader>
        <CardContent className="space-y-6">
          <div className="flex items-center justify-between">
            <div className="space-y-0.5">
              <Label htmlFor="auto-backup-enabled">{t('system.autoBackup.enabled.label')}</Label>
              <p className="text-sm text-muted-foreground">{t('system.autoBackup.enabled.description')}</p>
            </div>
            <Switch
              id="auto-backup-enabled"
              checked={autoBackupForm.enabled}
              onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, enabled: checked })}
            />
          </div>

          <div className="space-y-2">
            <Label htmlFor="backup-frequency">{t('system.autoBackup.frequency.label')}</Label>
            <Select
              value={autoBackupForm.frequency}
              onValueChange={(value: BackupFrequency) => setAutoBackupForm({ ...autoBackupForm, frequency: value })}
            >
              <SelectTrigger id="backup-frequency">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="daily">{t('system.autoBackup.frequency.daily')}</SelectItem>
                <SelectItem value="weekly">{t('system.autoBackup.frequency.weekly')}</SelectItem>
                <SelectItem value="monthly">{t('system.autoBackup.frequency.monthly')}</SelectItem>
              </SelectContent>
            </Select>
          </div>

          <div className="space-y-2">
            <Label htmlFor="data-storage">{t('system.autoBackup.dataStorage.label')}</Label>
            <Select
              value={autoBackupForm.dataStorageID ? String(autoBackupForm.dataStorageID) : ''}
              onValueChange={(value) => setAutoBackupForm({ ...autoBackupForm, dataStorageID: parseInt(value) || 0 })}
            >
              <SelectTrigger id="data-storage">
                <SelectValue placeholder={t('system.autoBackup.dataStorage.placeholder')} />
              </SelectTrigger>
              <SelectContent>
                {availableStorages.map((storage) => (
                  <SelectItem key={storage.id} value={extractNumberID(storage.id)}>
                    {storage.name} ({storage.type})
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <p className="text-sm text-muted-foreground">{t('system.autoBackup.dataStorage.description')}</p>
          </div>

          <div className="space-y-4">
            <Label className="text-base font-medium">{t('system.autoBackup.options.title')}</Label>
            <div className="flex items-center justify-between">
              <Label htmlFor="auto-include-system-configs">{t('system.backup.includeSystemConfigs')}</Label>
              <Switch
                id="auto-include-system-configs"
                checked={autoBackupForm.includeSystemConfigs}
                onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, includeSystemConfigs: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="auto-include-channels">{t('system.backup.includeChannels')}</Label>
              <Switch
                id="auto-include-channels"
                checked={autoBackupForm.includeChannels}
                onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, includeChannels: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="auto-include-models">{t('system.backup.includeModels')}</Label>
              <Switch
                id="auto-include-models"
                checked={autoBackupForm.includeModels}
                onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, includeModels: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="auto-include-apikeys">{t('system.backup.includeAPIKeys')}</Label>
              <Switch
                id="auto-include-apikeys"
                checked={autoBackupForm.includeAPIKeys}
                onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, includeAPIKeys: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="auto-include-model-prices">{t('system.backup.includeModelPrices')}</Label>
              <Switch
                id="auto-include-model-prices"
                checked={autoBackupForm.includeModelPrices}
                onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, includeModelPrices: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="auto-include-usage-stats">{t('system.backup.includeUsageStats')}</Label>
              <Switch
                id="auto-include-usage-stats"
                checked={autoBackupForm.includeUsageStats}
                onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, includeUsageStats: checked })}
              />
            </div>
            <div className="flex items-center justify-between">
              <Label htmlFor="auto-include-request-logs">{t('system.backup.includeRequestLogs')}</Label>
              <Switch
                id="auto-include-request-logs"
                checked={autoBackupForm.includeRequestLogs}
                onCheckedChange={(checked) => setAutoBackupForm({ ...autoBackupForm, includeRequestLogs: checked })}
              />
            </div>
          </div>

          <div className="space-y-2">
            <Label htmlFor="retention-days">{t('system.autoBackup.retentionDays')}</Label>
            <Input
              id="retention-days"
              type="number"
              min={0}
              max={365}
              value={autoBackupForm.retentionDays}
              onChange={(e) => setAutoBackupForm({ ...autoBackupForm, retentionDays: parseInt(e.target.value) || 0 })}
            />
            <p className="text-sm text-muted-foreground">{t('system.autoBackup.retentionDaysDescription')}</p>
          </div>

          {autoBackupSettings.data?.lastBackupAt && (() => {
            const lastBackupDate = new Date(autoBackupSettings.data.lastBackupAt);
            const timezoneName = Intl.DateTimeFormat().resolvedOptions().timeZone;
            const offsetMinutes = -lastBackupDate.getTimezoneOffset();
            const offsetSign = offsetMinutes >= 0 ? '+' : '-';
            const offsetHours = Math.floor(Math.abs(offsetMinutes) / 60).toString().padStart(2, '0');
            const offsetMins = (Math.abs(offsetMinutes) % 60).toString().padStart(2, '0');
            const offsetStr = `UTC${offsetSign}${offsetHours}:${offsetMins}`;
            return (
            <div className="rounded-md bg-muted p-3 text-sm">
              <div className="flex items-center gap-2">
                <CheckCircle2 className="h-4 w-4 text-green-500" />
                <span>
                  {t('system.autoBackup.lastBackup.time')}: {lastBackupDate.toLocaleString()} ({timezoneName}, {offsetStr})
                </span>
              </div>
            </div>
            );
          })()}

          {autoBackupSettings.data?.lastBackupError && (
            <div className="flex items-start gap-2 rounded-md bg-red-50 p-3 text-sm text-red-800 dark:bg-red-900/20 dark:text-red-200">
              <AlertCircle className="mt-0.5 h-4 w-4 flex-shrink-0" />
              <p>{autoBackupSettings.data.lastBackupError}</p>
            </div>
          )}

          <div className="flex gap-2">
            <Button
              onClick={handleSaveAutoBackup}
              disabled={updateAutoBackupSettings.isPending || !isStorageSelected || !isDirty}
              className="flex-1"
            >
              {updateAutoBackupSettings.isPending ? (
                <>
                  <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                  {t('system.buttons.saving')}
                </>
              ) : (
                t('system.buttons.save')
              )}
            </Button>
            <Tooltip>
              <TooltipTrigger asChild>
                <span>
                  <Button
                    variant="outline"
                    onClick={handleTriggerBackup}
                    disabled={triggerBackup.isPending || !isStorageSelected || isDirty}
                  >
                    {triggerBackup.isPending ? (
                      <>
                        <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                        {t('system.autoBackup.triggeringBackup')}
                      </>
                    ) : (
                      <>
                        <Play className="mr-2 h-4 w-4" />
                        {t('system.autoBackup.triggerNow')}
                      </>
                    )}
                  </Button>
                </span>
              </TooltipTrigger>
              {(!isStorageSelected || isDirty) && (
                <TooltipContent>
                  <p>
                    {!isStorageSelected
                      ? t('system.autoBackup.triggerNowTooltip')
                      : t('system.autoBackup.saveFirstTooltip')}
                  </p>
                </TooltipContent>
              )}
            </Tooltip>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
