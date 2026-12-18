'use client';

import { useState, useEffect } from 'react';
import { IconSearch, IconPlayerPlay } from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import LongText from '@/components/long-text';
import { useTestChannel, useUpdateChannel } from '../data/channels';
import { Channel } from '../data/schema';
import { ErrorDisplay } from '../utils/error-formatter';
import { CodexCreditTestWarning } from './codex-credit-test-warning';

type TestStatus = 'not_started' | 'testing' | 'success' | 'failed';

interface ModelTestResult {
  modelName: string;
  status: TestStatus;
  latency?: number;
  error?: string;
}

interface Props {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  channel: Channel;
}

export function ChannelsTestDialog({ open, onOpenChange, channel }: Props) {
  const { t } = useTranslation();
  const [searchQuery, setSearchQuery] = useState('');
  const [selectedModels, setSelectedModels] = useState<string[]>([]);
  const [testResults, setTestResults] = useState<Record<string, ModelTestResult>>({});
  const [localSupportedModels, setLocalSupportedModels] = useState<string[]>(channel.supportedModels);
  const [isTesting, setIsTesting] = useState(false);
  const [isRemovePopoverOpen, setIsRemovePopoverOpen] = useState(false);
  const testChannel = useTestChannel();
  const updateChannel = useUpdateChannel();

  // Filter models based on search query
  const filteredModels = localSupportedModels.filter((model) => model.toLowerCase().includes(searchQuery.toLowerCase()));

  // Initialize test results when dialog opens
  useEffect(() => {
    if (open) {
      const initialResults: Record<string, ModelTestResult> = {};
      channel.supportedModels.forEach((model) => {
        initialResults[model] = {
          modelName: model,
          status: 'not_started',
        };
      });
      setTestResults(initialResults);
      setLocalSupportedModels(channel.supportedModels);
      setSelectedModels([]);
      setSearchQuery('');
    }
  }, [open, channel.supportedModels]);

  // Handle model selection
  const handleModelSelect = (modelName: string, checked: boolean) => {
    if (checked) {
      setSelectedModels((prev) => [...prev, modelName]);
    } else {
      setSelectedModels((prev) => prev.filter((m) => m !== modelName));
    }
  };

  // Handle select all
  const handleSelectAll = (checked: boolean) => {
    if (checked) {
      setSelectedModels(filteredModels);
    } else {
      setSelectedModels([]);
    }
  };

  // Test a single model
  const testModel = async (modelName: string) => {
    setTestResults((prev) => ({
      ...prev,
      [modelName]: { ...prev[modelName], status: 'testing' },
    }));

    try {
      const startTime = Date.now();
      const result = await testChannel.mutateAsync({
        channelID: channel.id,
        modelID: modelName,
      });
      const latency = (Date.now() - startTime) / 1000;

      setTestResults((prev) => ({
        ...prev,
        [modelName]: {
          ...prev[modelName],
          status: result.success ? 'success' : 'failed',
          latency: result.success ? result.latency || latency : undefined,
          error: result.success ? undefined : result.error || 'Test failed',
        },
      }));
    } catch (error) {
      setTestResults((prev) => ({
        ...prev,
        [modelName]: {
          ...prev[modelName],
          status: 'failed',
          error: error instanceof Error ? error.message : 'Unknown error',
        },
      }));
    }
  };

  // Test selected models
  const handleTestSelected = async () => {
    if (selectedModels.length === 0) return;

    setIsTesting(true);

    // Test models in parallel
    await Promise.all(selectedModels.map((model) => testModel(model)));

    setIsTesting(false);
  };

  // Get status badge
  const getStatusBadge = (status: TestStatus) => {
    switch (status) {
      case 'testing':
        return <Badge variant='secondary'>{t('channels.dialogs.test.testingModel')}</Badge>;
      case 'success':
        return (
          <Badge variant='default' className='border-green-200 bg-green-100 text-green-800'>
            {t('channels.dialogs.test.testSuccess')}
          </Badge>
        );
      case 'failed':
        return <Badge variant='destructive'>{t('channels.dialogs.test.testFailed')}</Badge>;
      default:
        return <Badge variant='outline'>{t('channels.dialogs.test.notStarted')}</Badge>;
    }
  };

  const isAllSelected = filteredModels.length > 0 && filteredModels.every((model) => selectedModels.includes(model));
  const isIndeterminate = selectedModels.length > 0 && !isAllSelected;

  const failedModels = selectedModels.filter((model) => testResults[model]?.status === 'failed');

  const handleRemoveFailed = async () => {
    const failedModelNames = new Set(failedModels);
    const newSupportedModels = localSupportedModels.filter((model) => !failedModelNames.has(model));

    try {
      await updateChannel.mutateAsync({
        id: channel.id,
        input: {
          supportedModels: newSupportedModels,
        },
      });
      setLocalSupportedModels(newSupportedModels);
      setSelectedModels((prev) => prev.filter((model) => !failedModelNames.has(model)));
      setIsRemovePopoverOpen(false);
    } catch (error) {
      // Error is handled by useUpdateChannel toast
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[90vh] w-full max-w-full flex-col sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle className='text-lg sm:text-xl'>{t('channels.dialogs.test.title')}</DialogTitle>
          <DialogDescription className='text-sm sm:text-base'>
            {t('channels.dialogs.test.description', { name: channel.name })}
          </DialogDescription>
        </DialogHeader>
        <CodexCreditTestWarning channels={[channel]} />

        <div className='min-h-0 flex-1 space-y-4'>
          {/* Search */}
          <div className='relative'>
            <IconSearch className='text-muted-foreground absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 transform' />
            <Input
              placeholder={t('channels.dialogs.test.searchPlaceholder')}
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              className='h-10 pl-10 sm:h-9'
            />
          </div>

          {/* Models Table */}
          <div className='min-h-0 flex-1 overflow-hidden rounded-lg border'>
            <div className='max-h-96 overflow-auto'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className='w-14 sm:w-12'>
                      <Checkbox
                        checked={isAllSelected}
                        onCheckedChange={handleSelectAll}
                        ref={(el) => {
                          if (el) {
                            const input = el.querySelector('input') as HTMLInputElement;
                            if (input) {
                              input.indeterminate = isIndeterminate;
                            }
                          }
                        }}
                        className='scale-100 sm:scale-75'
                      />
                    </TableHead>
                    <TableHead>{t('channels.dialogs.test.modelNameColumn')}</TableHead>
                    <TableHead className='w-32 sm:w-40'>{t('channels.dialogs.test.statusColumn')}</TableHead>
                    <TableHead className='w-28 sm:w-24'></TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {filteredModels.map((model) => {
                    const result = testResults[model];
                    return (
                      <TableRow key={model} className='align-top'>
                        <TableCell>
                          <Checkbox
                            checked={selectedModels.includes(model)}
                            onCheckedChange={(checked) => handleModelSelect(model, !!checked)}
                            className='scale-100 sm:scale-75'
                          />
                        </TableCell>
                        <TableCell className='pr-4 font-medium sm:pr-8'>
                          <div>{model}</div>
                          {result?.error && (
                            <div className='mt-2 max-w-full sm:max-w-[320px]'>
                              <ErrorDisplay error={result.error} messageClassName='text-xs font-medium text-red-600' />
                            </div>
                          )}
                        </TableCell>
                        <TableCell className='min-w-[120px] align-top sm:min-w-[140px]'>
                          <div className='pt-0.5'>{getStatusBadge(result?.status || 'not_started')}</div>
                          {result?.latency && <div className='text-muted-foreground mt-2 text-xs'>{result.latency.toFixed(2)}s</div>}
                        </TableCell>
                        <TableCell className='align-top'>
                          <div className='pt-0.5'>
                            <Button
                              size='sm'
                              variant='outline'
                              onClick={() => testModel(model)}
                              disabled={result?.status === 'testing' || testChannel.isPending}
                              className='h-9 sm:h-8'
                            >
                              <IconPlayerPlay className='mr-1 h-4 w-4 sm:h-3 sm:w-3' />
                              {result?.status === 'testing'
                                ? t('channels.dialogs.test.testingModel')
                                : t('channels.dialogs.test.testModel')}
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </div>
          </div>
        </div>

        <DialogFooter gap='lg'>
          <div className='flex w-full flex-col gap-2 sm:w-auto sm:flex-row'>
            <Button variant='outline' onClick={() => onOpenChange(false)} className='w-full sm:w-auto'>
              {t('common.buttons.cancel')}
            </Button>
            {failedModels.length > 0 && (
              <Popover open={isRemovePopoverOpen} onOpenChange={setIsRemovePopoverOpen}>
                <PopoverTrigger asChild>
                  <Button variant='destructive' size='sm'>
                    {t('channels.dialogs.test.removeFailed')} ({failedModels.length})
                  </Button>
                </PopoverTrigger>
                <PopoverContent className='w-full sm:w-80'>
                  <div className='grid gap-4'>
                    <div className='space-y-2'>
                      <p className='text-muted-foreground text-sm'>{t('channels.dialogs.test.removeFailedConfirm')}</p>
                    </div>
                    <div className='flex justify-end gap-2'>
                      <Button
                        size='sm'
                        variant='destructive'
                        onClick={handleRemoveFailed}
                        disabled={updateChannel.isPending}
                        className='h-9 sm:h-8'
                      >
                        {updateChannel.isPending ? t('common.buttons.saving') : t('common.buttons.confirm')}
                      </Button>
                    </div>
                  </div>
                </PopoverContent>
              </Popover>
            )}
          </div>
          <Button onClick={handleTestSelected} disabled={selectedModels.length === 0 || isTesting}>
            <IconPlayerPlay className='mr-2 h-4 w-4' />
            {t('channels.dialogs.test.testAllButton', { count: selectedModels.length })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
