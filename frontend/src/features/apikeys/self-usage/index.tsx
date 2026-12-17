// 职责: 提供无需用户账户的 API key 用量查询、时间筛选和图表页面。
// 关联文件:
//   frontend/src/features/apikeys/self-usage/data.ts
//   frontend/src/features/apikeys/self-usage/usage-chart.tsx
//   frontend/src/features/auth/auth-layout.tsx
//   frontend/src/routes/(public)/api-key-usage.tsx
//   frontend/src/locales/en/apikeys.json
//   frontend/src/locales/zh-CN/apikeys.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   原始 key 仅保存在内存中；401 不进入用户会话的重定向或清理逻辑。
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { Link } from '@tanstack/react-router';
import { KeyRound, Loader2, LogIn, RefreshCw, ShieldCheck, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Skeleton } from '@/components/ui/skeleton';
import AuthLayout from '@/features/auth/auth-layout';
import {
  APIKeyUsageRequestError,
  fetchAPIKeyUsage,
  fromDateTimeLocalValue,
  toDateTimeLocalValue,
  usageRangeForPreset,
  type APIKeyUsageRange,
  type APIKeyUsageResponse,
  type UsageBucket,
  type UsagePreset,
} from './data';
import { APIKeyUsageChart } from './usage-chart';

type RangeSelection = UsagePreset | 'custom';
type UsageError = 'invalidKey' | 'invalidRange' | 'loadFailed';

export default function APIKeyUsagePage() {
  const { t } = useTranslation();
  const [preset, setPreset] = useState<RangeSelection>('7d');
  const [range, setRange] = useState<APIKeyUsageRange>(() => usageRangeForPreset('7d', new Date()));
  const [startInput, setStartInput] = useState(() => toDateTimeLocalValue(range.startTime));
  const [endInput, setEndInput] = useState(() => toDateTimeLocalValue(range.endTime));
  const [keyInput, setKeyInput] = useState('');
  const [keySuffix, setKeySuffix] = useState('');
  const [unlocked, setUnlocked] = useState(false);
  const [usage, setUsage] = useState<APIKeyUsageResponse | null>(null);
  const [error, setError] = useState<UsageError | null>(null);
  const [loading, setLoading] = useState(false);
  const credentialRef = useRef('');
  const abortRef = useRef<AbortController | null>(null);
  const requestVersionRef = useRef(0);

  useEffect(
    () => () => {
      requestVersionRef.current += 1;
      abortRef.current?.abort();
    },
    []
  );

  function updateRangeControls(nextRange: APIKeyUsageRange) {
    setRange(nextRange);
    setStartInput(toDateTimeLocalValue(nextRange.startTime));
    setEndInput(toDateTimeLocalValue(nextRange.endTime));
  }

  function resolveRange(): APIKeyUsageRange | null {
    let nextRange: APIKeyUsageRange;
    if (preset !== 'custom') {
      nextRange = { ...usageRangeForPreset(preset, new Date()), bucket: range.bucket };
    } else {
      try {
        nextRange = {
          startTime: fromDateTimeLocalValue(startInput),
          endTime: fromDateTimeLocalValue(endInput),
          bucket: range.bucket,
        };
      } catch {
        setError('invalidRange');
        return null;
      }
    }

    if (new Date(nextRange.endTime).getTime() <= new Date(nextRange.startTime).getTime()) {
      setError('invalidRange');
      return null;
    }

    updateRangeControls(nextRange);
    return nextRange;
  }

  async function loadUsage(apiKey: string, nextRange: APIKeyUsageRange) {
    const requestVersion = ++requestVersionRef.current;
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;

    credentialRef.current = apiKey;
    setKeySuffix(apiKey.slice(-4));
    setKeyInput('');
    setUnlocked(true);
    setLoading(true);
    setError(null);

    try {
      const nextUsage = await fetchAPIKeyUsage(apiKey, nextRange, controller.signal);
      if (requestVersion !== requestVersionRef.current) return;
      setRange(nextRange);
      setUsage(nextUsage);
    } catch (caught) {
      if (requestVersion !== requestVersionRef.current || (caught instanceof Error && caught.name === 'AbortError')) return;

      setUsage(null);
      if (caught instanceof APIKeyUsageRequestError && (caught.status === 401 || caught.status === 403)) {
        credentialRef.current = '';
        setUnlocked(false);
        setKeyInput(apiKey);
        setError('invalidKey');
      } else if (caught instanceof APIKeyUsageRequestError && caught.status === 400) {
        setError('invalidRange');
      } else {
        setError('loadFailed');
      }
    } finally {
      if (requestVersion === requestVersionRef.current) setLoading(false);
    }
  }

  function submitKey(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const apiKey = keyInput.trim();
    if (!apiKey) {
      setError('invalidKey');
      return;
    }

    const nextRange = resolveRange();
    if (nextRange) void loadUsage(apiKey, nextRange);
  }

  function applyPreset(nextPreset: RangeSelection) {
    setPreset(nextPreset);
    setError(null);
    if (nextPreset === 'custom') return;

    const nextRange = usageRangeForPreset(nextPreset, new Date());
    updateRangeControls(nextRange);
    if (unlocked) void loadUsage(credentialRef.current, nextRange);
  }

  function applyBucket(bucket: UsageBucket) {
    setError(null);
    const nextRange = resolveRange();
    if (!nextRange) return;

    const bucketRange = { ...nextRange, bucket };
    updateRangeControls(bucketRange);
    if (unlocked) void loadUsage(credentialRef.current, bucketRange);
  }

  function applyFilters() {
    const nextRange = resolveRange();
    if (nextRange && unlocked) void loadUsage(credentialRef.current, nextRange);
  }

  function clearKey() {
    requestVersionRef.current += 1;
    abortRef.current?.abort();
    credentialRef.current = '';
    setKeyInput('');
    setKeySuffix('');
    setUnlocked(false);
    setUsage(null);
    setError(null);
    setLoading(false);
    setPreset('7d');
    updateRangeControls(usageRangeForPreset('7d', new Date()));
  }

  return (
    <AuthLayout>
      <div className='relative z-10 mx-auto w-full max-w-6xl px-4 pt-24 pb-10 sm:px-6'>
        <div className='mb-6 flex flex-col justify-between gap-4 sm:flex-row sm:items-start'>
          <div>
            <h1 className='text-3xl font-semibold tracking-tight'>{t('apiKeyUsage.title')}</h1>
            <p className='text-muted-foreground mt-2 max-w-2xl text-sm'>{t('apiKeyUsage.description')}</p>
          </div>
          <Button asChild variant='ghost' size='sm'>
            <Link to='/sign-in'>
              <LogIn />
              {t('apiKeyUsage.backToSignIn')}
            </Link>
          </Button>
        </div>

        {!unlocked ? (
          <Card className='mb-6'>
            <CardHeader>
              <CardTitle className='flex items-center gap-2'>
                <KeyRound className='size-5' />
                {t('apiKeyUsage.form.title')}
              </CardTitle>
              <CardDescription>{t('apiKeyUsage.form.description')}</CardDescription>
            </CardHeader>
            <CardContent>
              <form onSubmit={submitKey} className='space-y-4'>
                <div className='space-y-2'>
                  <Label htmlFor='api-key-usage-key'>{t('apiKeyUsage.form.label')}</Label>
                  <div className='flex flex-col gap-3 sm:flex-row'>
                    <Input
                      id='api-key-usage-key'
                      data-testid='api-key-usage-key-input'
                      type='password'
                      value={keyInput}
                      onChange={(event) => {
                        setKeyInput(event.target.value);
                        setError(null);
                      }}
                      placeholder={t('apiKeyUsage.form.placeholder')}
                      autoComplete='off'
                      autoCapitalize='none'
                      spellCheck={false}
                      required
                      disabled={loading}
                      className='font-mono'
                    />
                    <Button type='submit' disabled={loading || !keyInput.trim()} data-testid='api-key-usage-submit'>
                      {loading ? <Loader2 className='animate-spin' /> : <KeyRound />}
                      {t('apiKeyUsage.form.submit')}
                    </Button>
                  </div>
                </div>
                <p className='text-muted-foreground flex items-start gap-2 text-xs'>
                  <ShieldCheck className='mt-0.5 size-4 shrink-0' />
                  {t('apiKeyUsage.form.privacy')}
                </p>
              </form>
            </CardContent>
          </Card>
        ) : (
          <Card className='mb-6'>
            <CardContent className='flex flex-col gap-3 pt-6 sm:flex-row sm:items-center sm:justify-between'>
              <div>
                <p className='font-medium'>{t('apiKeyUsage.form.connected', { suffix: keySuffix })}</p>
                <p className='text-muted-foreground text-xs'>{t('apiKeyUsage.form.memoryOnly')}</p>
              </div>
              <Button variant='outline' size='sm' onClick={clearKey} data-testid='api-key-usage-clear'>
                <Trash2 />
                {t('apiKeyUsage.form.clear')}
              </Button>
            </CardContent>
          </Card>
        )}

        {unlocked ? (
          <Card className='mb-6'>
            <CardHeader>
              <CardTitle>{t('apiKeyUsage.filters.title')}</CardTitle>
              <CardDescription>{t('apiKeyUsage.filters.description')}</CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='grid gap-4 md:grid-cols-3'>
                <div className='space-y-2'>
                  <Label>{t('apiKeyUsage.filters.range')}</Label>
                  <Select value={preset} onValueChange={(value) => applyPreset(value as RangeSelection)}>
                    <SelectTrigger className='w-full' data-testid='api-key-usage-preset'>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='24h'>{t('apiKeyUsage.filters.last24Hours')}</SelectItem>
                      <SelectItem value='7d'>{t('apiKeyUsage.filters.last7Days')}</SelectItem>
                      <SelectItem value='30d'>{t('apiKeyUsage.filters.last30Days')}</SelectItem>
                      <SelectItem value='custom'>{t('apiKeyUsage.filters.custom')}</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className='space-y-2'>
                  <Label htmlFor='api-key-usage-start'>{t('apiKeyUsage.filters.start')}</Label>
                  <Input
                    id='api-key-usage-start'
                    data-testid='api-key-usage-start'
                    type='datetime-local'
                    value={startInput}
                    onChange={(event) => {
                      setStartInput(event.target.value);
                      setPreset('custom');
                    }}
                  />
                </div>
                <div className='space-y-2'>
                  <Label htmlFor='api-key-usage-end'>{t('apiKeyUsage.filters.end')}</Label>
                  <Input
                    id='api-key-usage-end'
                    data-testid='api-key-usage-end'
                    type='datetime-local'
                    value={endInput}
                    onChange={(event) => {
                      setEndInput(event.target.value);
                      setPreset('custom');
                    }}
                  />
                </div>
              </div>
              <div className='flex flex-col gap-3 sm:flex-row sm:items-end'>
                <div className='space-y-2'>
                  <Label>{t('apiKeyUsage.filters.bucket')}</Label>
                  <Select value={range.bucket} onValueChange={(value) => applyBucket(value as UsageBucket)}>
                    <SelectTrigger className='w-full sm:w-44' data-testid='api-key-usage-bucket'>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='hour'>{t('apiKeyUsage.filters.hourly')}</SelectItem>
                      <SelectItem value='day'>{t('apiKeyUsage.filters.daily')}</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <Button variant='outline' onClick={applyFilters} disabled={loading} data-testid='api-key-usage-apply'>
                  {t('apiKeyUsage.filters.apply')}
                </Button>
                <Button variant='ghost' onClick={applyFilters} disabled={loading} data-testid='api-key-usage-refresh'>
                  <RefreshCw />
                  {t('apiKeyUsage.filters.refresh')}
                </Button>
              </div>
            </CardContent>
          </Card>
        ) : null}

        {error ? (
          <div
            role='alert'
            data-testid='api-key-usage-error'
            className='border-destructive/30 bg-destructive/10 text-destructive mb-6 rounded-md border px-4 py-3 text-sm'
          >
            {t(`apiKeyUsage.errors.${error}`)}
          </div>
        ) : null}

        {loading && !usage ? (
          <div className='space-y-6' data-testid='api-key-usage-loading'>
            <Skeleton className='h-28 w-full' />
            <Skeleton className='h-80 w-full' />
          </div>
        ) : null}

        {usage ? (
          <div aria-busy={loading}>
            {loading ? (
              <p role='status' className='text-muted-foreground mb-3 flex items-center gap-2 text-sm'>
                <Loader2 className='size-4 animate-spin' />
                {t('apiKeyUsage.updating')}
              </p>
            ) : null}
            <APIKeyUsageChart usage={usage} />
          </div>
        ) : null}
      </div>
    </AuthLayout>
  );
}
