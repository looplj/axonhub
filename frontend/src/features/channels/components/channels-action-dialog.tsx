'use client';

import { useCallback, useEffect, useMemo, useRef, useState, memo } from 'react';
import { z } from 'zod';
import { useFieldArray, useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { RESPONSE_TIMEOUT_MAX_SECONDS } from '@/config/retry-policy';
import { useVirtualizer } from '@tanstack/react-virtual';
import { X, RefreshCw, Search, ChevronLeft, ChevronRight, PanelLeft, Plus, Trash2, Eye, EyeOff, Copy, Play, Info, Ban, Upload } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { copyTextToClipboard } from '@/lib/clipboard';
import { useHorizontalScroll } from '@/hooks/use-horizontal-scroll';
import { usePermissions } from '@/hooks/usePermissions';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group';
import { ScrollArea } from '@/components/ui/scroll-area';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { TagsAutocompleteInput } from '@/components/ui/tags-autocomplete-input';
import { Textarea } from '@/components/ui/textarea';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { AutoComplete } from '@/components/auto-complete';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { SelectDropdown } from '@/components/select-dropdown';
import {
  usePassThroughSettings,
  useProxyPresets,
  useQuotaRoutingSettings,
  useRetryPolicy,
  useSaveProxyPreset,
  useUserAgentPassThroughSettings,
} from '@/features/system/data/system';
import { isSuggestedModel } from '../../models/data/model-suggestions';
import { ANTIGRAVITY_BASE_URLS, antigravityOAuthExchange, antigravityOAuthStart } from '../data/antigravity';
import { filterChannelModelGroups, groupChannelModelEntries } from '../data/channel-model-aliases';
import {
  useCreateChannel,
  useDuplicateChannel,
  useUpdateChannelSettings,
  useFetchModels,
  useAllChannelNames,
  useAllChannelTags,
  useChannelDisabledAPIKeys,
  useDisableChannelAPIKey,
  useEnableChannelAPIKey,
  useSyncChannelModels,
  type CodexCatalogSkippedReason,
  type CodexCatalogVersion,
  type ModelCatalogFallbackReason,
} from '../data/channels';
import { claudecodeOAuthExchange, claudecodeOAuthStart } from '../data/claudecode';
import {
  VERTEX_DEFAULT_REGION,
  getVertexServiceAccountIdentity,
  parseVertexServiceAccountJSON,
  toVertexServiceAccountInputs,
  vertexServiceAccountParseErrorMessage,
} from '../data/vertex-service-account';
import { codexDecodeAuthJSON, codexOAuthExchange, codexOAuthStart } from '../data/codex';
import {
  getDefaultBaseURL,
  getDefaultModels,
  CHANNEL_CONFIGS,
  OPENAI_CHAT_COMPLETIONS,
  OPENAI_RESPONSES,
  ANTHROPIC_MESSAGES,
  GEMINI_CONTENTS,
} from '../data/config_channels';
import {
  PROVIDER_CONFIGS,
  getProviderFromChannelType,
  getApiFormatsForProvider,
  getChannelTypeForApiFormat,
} from '../data/config_providers';
import {
  buildCodexResponsesEndpoints,
  getCodexResponsesWebSocketState,
  getCodexResponsesWebSocketURL,
  hasCodexResponsesWebSocketOverrideReplacement,
  getInitialApiFormatForChannel,
  getModelProtocolsForApiFormat,
  toHttpBaseURL,
  translateLegacyCodexModelProtocols,
} from '../data/protocol-options';
import {
  Channel,
  ChannelType,
  ApiFormat,
  ChannelSettings,
  ChannelQuotaRoutingMode,
  RetryableErrorPattern,
  ModelPrice,
  createChannelInputSchema,
  updateChannelInputSchema,
} from '../data/schema';
import { useChannelModelPreview } from '../data/use-channel-model-preview';
import { xaiDecodeSSO, xaiOAuthExchange, xaiOAuthStart } from '../data/xai';
import { ProxyConfig, useOAuthFlow } from '../hooks/use-oauth-flow';
import { mergeChannelSettingsForUpdate } from '../utils/merge';
import { isValidModelPattern, matchesModelPattern } from '../utils/pattern';
import { ApiKeyStrategyFields, type APIKeyStrategyValue } from './channel-api-key-strategy';
import { ChannelModelAliases } from './channel-model-preview';
import { buildFetchModelsProxy } from './channels-fetch-models-proxy';
import { ProxyType } from './channels-proxy-dialog';
import { CopilotDeviceFlow } from './copilot-device-flow';
import { ManualModelBadge } from './manual-model-badge';
import { getChannelBaseURLInputValue, getModelFetchBaseURL, getRealtimeClientEventsPerSecondInputValue, getRealtimeHandshakeTimeoutInputValue, getRealtimeQuickModels, isRealtimeProtocol, isRealtimeQuickModel, realtimeForSelection, withoutRealtimeModelProtocols } from '../data/channel-realtime';

interface Props {
  currentRow?: Channel;
  duplicateFromRow?: Channel;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  showModelsPanel?: boolean;
  onOpenModelMapping?: () => void;
}

const MAX_MODELS_DISPLAY = 2;

const duplicateNameRegex = /^(.*) \((\d+)\)$/;

type ApiFormatOption = ApiFormat;
type ResponsesTransport = 'http' | 'websocket';

const OPENAI_RESPONSES_WEBSOCKET: ApiFormatOption = 'openai/responses-ws';
// A single trailing # suppresses automatic version suffix appending while still
// allowing the Responses transformer to append /responses. Do not replace these
// defaults with ## unless the upstream URL should be used fully raw.
const OPENAI_RESPONSES_WEBSOCKET_BASE_URL = 'wss://api.openai.com/v1#';

function getResponsesTransportFromBaseURL(baseURL?: string): ResponsesTransport {
  return baseURL?.trim().toLowerCase().startsWith('ws') ? 'websocket' : 'http';
}

function baseURLMatchesResponsesTransport(baseURL: string | undefined, transport: ResponsesTransport): boolean {
  const normalized = baseURL?.trim().toLowerCase() ?? '';
  if (transport === 'websocket') {
    return normalized.startsWith('ws://') || normalized.startsWith('wss://');
  }
  return normalized.startsWith('http://') || normalized.startsWith('https://');
}

function getResponsesTransportBaseURLError(transport: ResponsesTransport): string {
  return transport === 'websocket'
    ? 'channels.dialogs.fields.baseURL.errors.websocketScheme'
    : 'channels.dialogs.fields.baseURL.errors.httpScheme';
}

// Dialog-init recall for the per-channel quota routing mode: an absent
// settings field displays as INHERIT (the backend stores "" for inherit).
export function recallQuotaRoutingMode(settings: ChannelSettings | null | undefined): ChannelQuotaRoutingMode {
  return settings?.quotaRoutingMode ?? 'INHERIT';
}

// Single dialog-state -> GraphQL-input mapping: every wire value passes
// through unchanged. Explicit INHERIT is required to override the merge
// whitelist's stored-value fallback; the backend maps INHERIT to empty storage.
export function quotaRoutingModeSettingsPatch(mode: ChannelQuotaRoutingMode): Partial<ChannelSettings> {
  return mode === 'INHERIT' ? { quotaRoutingMode: 'INHERIT' } : { quotaRoutingMode: mode };
}

function formatRetryableStatusCodes(codes: number[] | null | undefined): string {
  return (codes ?? []).join(', ');
}

function parseRetryableStatusCodesInput(value: string): number[] | null {
  const tokens = value.split(/[,\s]+/).filter(Boolean);

  if (tokens.length === 0) {
    return [];
  }

  const codes: number[] = [];
  for (const token of tokens) {
    if (!/^\d+$/.test(token)) {
      return null;
    }

    const code = Number(token);
    if (code < 400 || code > 599) {
      return null;
    }

    codes.push(code);
  }

  return Array.from(new Set(codes)).sort((a, b) => a - b);
}

function formatRetryableErrorPatterns(patterns: RetryableErrorPattern[] | null | undefined): string {
  return (patterns ?? []).map(({ pattern, regex }) => (regex ? `regex:${pattern}` : pattern)).join('\n');
}

// formatMaxSingleChannelRetries renders the channel override of the global
// "max single channel retries". An empty string means "inherit the global value".
function formatMaxSingleChannelRetries(value: number | null | undefined): string {
  return value == null ? '' : String(value);
}

// parseMaxSingleChannelRetriesInput parses the override input. An empty input
// means "inherit the global value" (value null, valid true). A non-negative
// integer within the supported range is a valid override; anything else is
// invalid.
function parseMaxSingleChannelRetriesInput(value: string): { valid: boolean; value: number | null } {
  const trimmed = value.trim();
  if (!trimmed) {
    return { valid: true, value: null };
  }

  if (!/^\d+$/.test(trimmed)) {
    return { valid: false, value: null };
  }

  // The editor bounds the override it accepts; reads stay permissive so an
  // out-of-range value stored through the API cannot break the channel list.
  const parsed = Number(trimmed);
  if (!Number.isSafeInteger(parsed) || parsed > 65535) {
    return { valid: false, value: null };
  }

  return { valid: true, value: parsed };
}

function formatResponseTimeoutSeconds(value: number | null | undefined): string {
  return value === null || value === undefined ? '' : String(value);
}

// Parses one optional response timeout input.
// - empty string => null (inherit the global timeout)
// - undefined   => invalid input
// - number      => override in seconds
function parseResponseTimeoutSeconds(value: string): number | null | undefined {
  const trimmed = value.trim();
  if (!trimmed) {
    return null;
  }

  if (!/^\d+$/.test(trimmed)) {
    return undefined;
  }

  const seconds = Number(trimmed);
  if (seconds > RESPONSE_TIMEOUT_MAX_SECONDS) {
    return undefined;
  }

  return seconds;
}

function parseRetryableErrorPatternsInput(value: string): RetryableErrorPattern[] | null {
  const patterns: RetryableErrorPattern[] = [];
  const seen = new Set<string>();

  for (const rawLine of value.split(/\r?\n/)) {
    let line = rawLine.trim();
    if (!line) {
      continue;
    }

    const regex = line.toLowerCase().startsWith('regex:');
    if (regex) {
      line = line.slice('regex:'.length).trim();
    }

    if (!line) {
      return null;
    }

    const key = `${regex}\0${line}`;
    if (!seen.has(key)) {
      seen.add(key);
      patterns.push({ pattern: line, regex });
    }
  }

  return patterns;
}

function getResponsesTransportFromChannel(channel?: Pick<Channel, 'type' | 'baseURL' | 'endpoints'>): ResponsesTransport {
  // Codex always edits an HTTP(S) Base URL; WebSocket is its separate checkbox.
  if (channel?.type === 'codex') return 'http';
  const responsesEndpoint = channel?.endpoints?.find((endpoint) => endpoint.apiFormat === OPENAI_RESPONSES);
  if (responsesEndpoint?.transport === 'http' || responsesEndpoint?.transport === 'websocket') return responsesEndpoint.transport;
  return getResponsesTransportFromBaseURL(channel?.baseURL);
}

// Vertex credentials are project-bound triples; the form keeps the same shape as
// the backend contract so project/region stay attached to their key.
type VertexAPIKeyCredential = NonNullable<NonNullable<Channel['credentials']>['vertexApiKeys']>[number];

function emptyVertexAPIKey(): VertexAPIKeyCredential {
  return { projectID: '', apiKey: '', region: 'global' };
}

// Service account credentials are the second Vertex credential type: they keep the
// same project/region binding, plus the JSON body the backend exchanges for a token.
type VertexServiceAccountCredential = NonNullable<NonNullable<Channel['credentials']>['vertexServiceAccounts']>[number];

function emptyVertexServiceAccount(): VertexServiceAccountCredential {
  return { projectID: '', region: VERTEX_DEFAULT_REGION, jsonData: '' };
}

function getResponsesWebSocketBaseURL(channelType: ChannelType): string | undefined {
  if (channelType === 'openai_responses') return OPENAI_RESPONSES_WEBSOCKET_BASE_URL;
  return undefined;
}

// Custom hook for debounced value
function useDebounce<T>(value: T, delay: number): T {
  const [debouncedValue, setDebouncedValue] = useState<T>(value);

  useEffect(() => {
    const handler = setTimeout(() => {
      setDebouncedValue(value);
    }, delay);

    return () => {
      clearTimeout(handler);
    };
  }, [value, delay]);

  return debouncedValue;
}

// Memoized FetchedModelItem component
const FetchedModelItem = memo(
  ({
    model,
    isAdded,
    isSelected,
    disabled,
    onToggle,
    addedLabel,
    willRemoveLabel,
    pricingSummary,
    noPricingLabel,
  }: {
    model: string;
    isAdded: boolean;
    isSelected: boolean;
    disabled: boolean;
    onToggle: () => void;
    addedLabel: string;
    willRemoveLabel: string;
    pricingSummary: string | null;
    noPricingLabel: string;
  }) => (
    <div
      data-testid='catalog-model-row'
      className={`flex items-center gap-2 rounded-md p-2 text-sm transition-colors ${
        isAdded && !isSelected
          ? 'bg-muted/50 text-muted-foreground'
          : isSelected
            ? 'bg-primary/10 border-primary/30 border'
            : 'hover:bg-accent cursor-pointer'
      }`}
    >
      <Checkbox checked={isSelected} disabled={disabled} onCheckedChange={onToggle} />
      <Tooltip>
        <TooltipTrigger asChild>
          <span className={`flex min-w-0 flex-1 flex-col ${disabled ? '' : 'cursor-pointer'}`} onClick={disabled ? undefined : onToggle}>
            <span data-testid='catalog-model-id' className='truncate'>{model}</span>
            <span className='text-muted-foreground block truncate text-xs'>{pricingSummary ?? noPricingLabel}</span>
          </span>
        </TooltipTrigger>
        <TooltipContent>
          <p className='max-w-xs break-all'>{model}</p>
          <p className='max-w-xl text-xs break-words'>{pricingSummary ?? noPricingLabel}</p>
        </TooltipContent>
      </Tooltip>
      {isAdded && !isSelected && (
        <Badge variant='secondary' className='shrink-0 text-xs'>
          {addedLabel}
        </Badge>
      )}
      {isAdded && isSelected && (
        <Badge variant='destructive' className='shrink-0 text-xs'>
          {willRemoveLabel}
        </Badge>
      )}
    </div>
  )
);
FetchedModelItem.displayName = 'FetchedModelItem';

// Memoized SupportedModelItem component
const SupportedModelItem = memo(({ model, isManual, onRemove }: { model: string; isManual: boolean; onRemove: () => void }) => (
  <div className='hover:bg-accent flex items-center gap-2 rounded-md p-2 text-sm'>
    <Tooltip>
      <TooltipTrigger asChild>
        <span className='w-0 flex-1 cursor-help truncate'>{model}</span>
      </TooltipTrigger>
      <TooltipContent>
        <p className='max-w-xs break-all'>{model}</p>
      </TooltipContent>
    </Tooltip>
    <ManualModelBadge isManual={isManual} />
    <Button type='button' variant='ghost' size='sm' className='hover:text-destructive h-6 w-6 shrink-0 p-0' onClick={onRemove}>
      <X className='h-3 w-3' />
    </Button>
  </div>
));
SupportedModelItem.displayName = 'SupportedModelItem';

function getDuplicateBaseName(name: string) {
  const match = name.match(duplicateNameRegex);
  if (match?.[1]) {
    return match[1];
  }
  return name;
}

function getNextDuplicateName(name: string, existingNames: Set<string>) {
  const baseName = getDuplicateBaseName(name);
  let i = 1;
  for (;;) {
    const candidate = `${baseName} (${i})`;
    if (!existingNames.has(candidate)) {
      return candidate;
    }
    i++;
  }
}

// Providers that are always OAuth (no third-party API key mode)
const alwaysOAuthProviderKeys = ['antigravity', 'github_copilot', 'xai_subscription'];

function isOfficialCodexChannel(channel: { credentials?: { apiKey?: string | null } | null }): boolean {
  try {
    const apiKey = channel.credentials?.apiKey || '';
    const json = JSON.parse(apiKey);
    return !!((json.access_token && json.refresh_token) || (json.tokens?.access_token && json.tokens?.refresh_token));
  } catch {
    return false;
  }
}

function isClaudeCodeOAuthCredential(raw: string): boolean {
  const key = raw.trim();
  return key.startsWith('{') || key.startsWith('sk-ant-oat');
}

function isOfficialClaudeCodeChannel(channel: Pick<Channel, 'baseURL' | 'credentials'>): boolean {
  const { apiKey, apiKeys, isOAuth } = channel.credentials ?? {};
  if (isOAuth || isClaudeCodeOAuthCredential(apiKey || '') || apiKeys?.some(isClaudeCodeOAuthCredential)) return true;
  if (apiKey || apiKeys?.some((key) => key.trim())) return false;
  return channel.baseURL === getDefaultBaseURL('claudecode');
}

function extractCodexAuthJSONText(apiKey: string | undefined): string | undefined {
  if (!apiKey) return apiKey;

  try {
    const parsed = JSON.parse(apiKey);
    return parsed?.tokens?.access_token ? apiKey : undefined;
  } catch {
    return undefined;
  }
}

type AuthMode = 'official' | 'auth-json' | 'third-party';

// Codex and Claude Code rows derive these values from stored credentials. The
// form state starts from them, so opening a saved channel is not an unsaved edit.
function getSavedAuthMode(row: Channel | undefined): AuthMode | undefined {
  if (row?.type === 'codex') return isOfficialCodexChannel(row) ? 'official' : 'third-party';
  if (row?.type === 'claudecode') return isOfficialClaudeCodeChannel(row) ? 'official' : 'third-party';
  return undefined;
}

function getSavedCodexAuthJSONText(row: Channel | undefined): string {
  return row?.type === 'codex' ? extractCodexAuthJSONText(row.credentials?.apiKey ?? undefined) || '' : '';
}

// Codex forms edit only an HTTP(S) Base URL: official and auth.json rows show the
// canonical Base URL and legacy WS(S) third-party rows their HTTP(S) equivalent.
// Opening the form never changes the stored channel.
function getInitialBaseURL(row: Pick<Channel, 'type' | 'baseURL' | 'credentials'>): string {
  if (row.type !== 'codex') return row.baseURL;
  return isOfficialCodexChannel(row) ? getDefaultBaseURL('codex') : toHttpBaseURL(row.baseURL);
}

// Used by both the submit path and fetch-models: reads the access_token out of
// an OAuth/auth.json credential, falling back to the raw string.
function parseOauthToken(oauthApiKey: string): string {
  if (!oauthApiKey) return '';
  try {
    const parsed = JSON.parse(oauthApiKey);
    if (parsed.access_token) {
      return parsed.access_token;
    }
    if (parsed.tokens?.access_token) {
      return parsed.tokens.access_token;
    }
  } catch {
    // Not JSON, use as-is
  }
  return oauthApiKey;
}

// Third-party Codex and Claude Code channels use plain API keys. An OAuth
// or auth.json row that is copied/edited into third-party mode still carries its
// old JSON in `credentials.apiKey`; the backend replaces credentials wholesale,
// so the inherited value must be dropped before submit or it silently revives.
function getThirdPartySubmitCredentials<T extends { apiKey?: string | null; apiKeys?: string[] | null }>(
  credentials: T,
  channel: { type?: ChannelType | null; authMode: string }
): T {
  if (channel.authMode !== 'third-party' || (channel.type !== 'codex' && channel.type !== 'claudecode')) return credentials;
  if (channel.type === 'claudecode' && !credentials.apiKeys?.length && !isClaudeCodeOAuthCredential(credentials.apiKey || '')) return credentials;

  const { apiKey: _inheritedOAuthCredentials, ...thirdPartyCredentials } = credentials;
  return thirdPartyCredentials as T;
}

// An unsaved change of authentication mode must use that mode’s credential.
function getFetchModelsApiKey(input: {
  type?: string | null;
  authMode: string;
  oauthApiKey?: string | null;
  apiKeys?: (string | null | undefined)[] | null;
}): string {
  const plainApiKey = (input.apiKeys || []).find((key) => (key || '').trim().length > 0)?.trim() || '';
  const oauthApiKey = input.oauthApiKey || '';

  if (input.type === 'claudecode') {
    if (input.authMode === 'official') {
      return isClaudeCodeOAuthCredential(oauthApiKey) ? oauthApiKey : (input.apiKeys || []).find((key) => key && isClaudeCodeOAuthCredential(key)) || '';
    }
    // Older API-key channels stored a single plain key in apiKey.
    return plainApiKey || (isClaudeCodeOAuthCredential(oauthApiKey) ? '' : oauthApiKey);
  }
  if (input.type === 'codex' && input.authMode === 'third-party') {
    return plainApiKey;
  }

  // OAuth JSON is sent whole so the backend can detect isOAuthJSON.
  if (oauthApiKey.trimStart().startsWith('{')) {
    return oauthApiKey;
  }

  return parseOauthToken(oauthApiKey) || plainApiKey;
}

// Third-party Codex rejects an empty or OAuth-shaped credential so a save can
// never persist a channel that still authenticates with the inherited JSON.
function getThirdPartyCredentialError(channel: {
  type?: string | null;
  authMode: string;
  oauthApiKey?: string | null;
  apiKeys?: (string | null | undefined)[] | null;
}): string | undefined {
  if (channel.authMode !== 'third-party') return undefined;
  if (channel.type === 'claudecode') {
    const key = getFetchModelsApiKey(channel);
    if (!key || channel.apiKeys?.some((key) => key && isClaudeCodeOAuthCredential(key))) {
      return 'channels.dialogs.oauth.errors.thirdPartyPlainKeyRequired';
    }
    return undefined;
  }
  if (channel.type !== 'codex') return undefined;

  const apiKeys = (channel.apiKeys || []).map((key) => (key || '').trim()).filter((key) => key.length > 0);
  if (apiKeys.length === 0) {
    return 'channels.dialogs.oauth.errors.codexThirdPartyApiKeyRequired';
  }
  if (apiKeys.some((key) => key.startsWith('{'))) {
    return 'channels.dialogs.oauth.errors.codexThirdPartyApiKeyInvalid';
  }

  return undefined;
}

export function ChannelsActionDialog({
  currentRow,
  duplicateFromRow,
  open,
  onOpenChange,
  showModelsPanel = false,
  onOpenModelMapping,
}: Props) {
  const { t } = useTranslation();
  const isEdit = !!currentRow;
  const isDuplicate = !!duplicateFromRow && !isEdit;
  const initialRow: Channel | undefined = currentRow || duplicateFromRow;
  const createChannel = useCreateChannel();
  const duplicateChannel = useDuplicateChannel();
  const updateChannelSettings = useUpdateChannelSettings();
  const fetchModels = useFetchModels();
  const syncChannelModels = useSyncChannelModels();
  const { data: allChannelNames = [], isSuccess: allChannelNamesLoaded } = useAllChannelNames({ enabled: open && isDuplicate });
  const { data: allTags = [], isLoading: isLoadingTags } = useAllChannelTags();
  const { data: proxyPresets = [] } = useProxyPresets();
  const saveProxyPreset = useSaveProxyPreset();
  const { hasSystemScope, channelPermissions } = usePermissions();
  const { data: quotaRoutingSettings } = useQuotaRoutingSettings();
  const canReadSystemSettings = hasSystemScope('read_settings');
  const { data: userAgentPassThroughSettings } = useUserAgentPassThroughSettings({ enabled: canReadSystemSettings });
  const { data: passThroughSettings } = usePassThroughSettings({ enabled: canReadSystemSettings });
  const { data: globalRetryPolicy } = useRetryPolicy({ enabled: canReadSystemSettings });
  const [supportedModels, setSupportedModels] = useState<string[]>(() => initialRow?.supportedModels || []);
  const [manualModels, setManualModels] = useState<string[]>(() => initialRow?.manualModels || []);
  const [newModel, setNewModel] = useState('');
  const [selectedDefaultModels, setSelectedDefaultModels] = useState<string[]>([]);
  const [fetchedModels, setFetchedModels] = useState<string[]>([]);
  const [modelCatalog, setModelCatalog] = useState<{
    provider: 'codex' | 'claudecode';
    version: CodexCatalogVersion | null;
    fallback: boolean;
    skippedReason: CodexCatalogSkippedReason | null;
    fallbackReason: ModelCatalogFallbackReason | null;
  }>();
  const catalogGeneration = useRef(0);
  const [fetchedModelPrices, setFetchedModelPrices] = useState<Record<string, ModelPrice>>({});
  const [useFetchedModels, setUseFetchedModels] = useState(false);
  const providerRefs = useRef<Record<string, HTMLDivElement | null>>({});
  const providerListRef = useRef<HTMLDivElement | null>(null);
  const providerHorizontalScrollRef = useHorizontalScroll<HTMLDivElement>();

  // Expandable panel states
  const [showFetchedModelsPanel, setShowFetchedModelsPanel] = useState(false);
  const [showSupportedModelsPanel, setShowSupportedModelsPanel] = useState(false);
  const [confirmOpenModelMapping, setConfirmOpenModelMapping] = useState(false);
  const modelPreview = useChannelModelPreview(supportedModels, initialRow?.settings, open && showSupportedModelsPanel);
  const [fetchedModelsSearch, setFetchedModelsSearch] = useState('');
  const [supportedModelsSearch, setSupportedModelsSearch] = useState('');
  const [selectedFetchedModels, setSelectedFetchedModels] = useState<string[]>([]);
  const [showNotAddedModelsOnly, setShowNotAddedModelsOnly] = useState(false);
  const [supportedModelsExpanded, setSupportedModelsExpanded] = useState(false);
  const [showClearAllPopover, setShowClearAllPopover] = useState(false);
  const [applyPatternFilter, setApplyPatternFilter] = useState(false);
  const hasAutoSetDuplicateNameRef = useRef(false);
  const codexThirdPartyBaseURLRef = useRef('');
  const [showApiKey, setShowApiKey] = useState(false);
  const [showCommandCodeAuthCookie, setShowCommandCodeAuthCookie] = useState(false);
  const [showOllamaAuthCookie, setShowOllamaAuthCookie] = useState(false);
  const [showApiKeysPanel, setShowApiKeysPanel] = useState(false);
  const [apiKeysSearch, setApiKeysSearch] = useState('');
  const [selectedKeysToRemove, setSelectedKeysToRemove] = useState<Set<string>>(new Set());
  const [confirmRemoveSelectedOpen, setConfirmRemoveSelectedOpen] = useState(false);
  const [confirmRemoveKey, setConfirmRemoveKey] = useState<string | null>(null);
  const [confirmDisableKey, setConfirmDisableKey] = useState<string | null>(null);
  const [authMode, setAuthMode] = useState<AuthMode>(() => getSavedAuthMode(initialRow) ?? 'official');
  const [codexAuthJSONText, setCodexAuthJSONText] = useState(() => getSavedCodexAuthJSONText(initialRow));
  const [xaiSSOToken, setXaiSSOToken] = useState('');
  const [isImportingXAISSO, setIsImportingXAISSO] = useState(false);
  const [patternError, setPatternError] = useState<string | null>(null);

  // Debounced search values for better performance
  const debouncedFetchedModelsSearch = useDebounce(fetchedModelsSearch, 300);
  const debouncedSupportedModelsSearch = useDebounce(supportedModelsSearch, 300);

  // Refs for virtual scrolling
  const fetchedModelsParentRef = useRef<HTMLDivElement>(null);
  const supportedModelsParentRef = useRef<HTMLDivElement>(null);

  const [proxyType, setProxyType] = useState<ProxyType>(() => {
    if (initialRow?.settings?.proxy?.type) {
      return initialRow.settings.proxy.type as ProxyType;
    }
    return ProxyType.ENVIRONMENT;
  });
  const [proxyUrl, setProxyUrl] = useState(() => initialRow?.settings?.proxy?.url || '');
  const [proxyUsername, setProxyUsername] = useState(() => initialRow?.settings?.proxy?.username || '');
  const [proxyPassword, setProxyPassword] = useState(() => initialRow?.settings?.proxy?.password || '');
  const [passThroughUserAgent, setPassThroughUserAgent] = useState<boolean | null>(() => {
    return initialRow?.settings?.passThroughUserAgent ?? null;
  });
  const [passThroughBody, setPassThroughBody] = useState<boolean | null>(() => {
    return initialRow?.settings?.passThroughBody ?? null;
  });
  const [quotaRoutingMode, setQuotaRoutingMode] = useState<ChannelQuotaRoutingMode>(() => recallQuotaRoutingMode(initialRow?.settings));
  const [retryableStatusCodesText, setRetryableStatusCodesText] = useState(() =>
    formatRetryableStatusCodes(initialRow?.settings?.retryableStatusCodes)
  );
  const [retryableErrorPatternsText, setRetryableErrorPatternsText] = useState(() =>
    formatRetryableErrorPatterns(initialRow?.settings?.retryableErrorPatterns)
  );
  const [maxSingleChannelRetriesText, setMaxSingleChannelRetriesText] = useState(() =>
    formatMaxSingleChannelRetries(initialRow?.settings?.maxSingleChannelRetries)
  );
  const [responseTimeoutMode, setResponseTimeoutMode] = useState<'INHERIT' | 'CUSTOM'>(() =>
    initialRow?.settings?.responseTimeout?.mode === 'CUSTOM' ? 'CUSTOM' : 'INHERIT'
  );
  const [streamFirstEventTimeoutText, setStreamFirstEventTimeoutText] = useState(() =>
    formatResponseTimeoutSeconds(initialRow?.settings?.responseTimeout?.streamFirstEventTimeoutSeconds)
  );
  const [nonStreamResponseTimeoutText, setNonStreamResponseTimeoutText] = useState(() =>
    formatResponseTimeoutSeconds(initialRow?.settings?.responseTimeout?.nonStreamResponseTimeoutSeconds)
  );
  const userAgentInheritLabel = userAgentPassThroughSettings
    ? t('channels.dialogs.userAgentPassThrough.inheritWithValue', {
        value: t(
          userAgentPassThroughSettings.enabled
            ? 'channels.dialogs.userAgentPassThrough.enabled'
            : 'channels.dialogs.userAgentPassThrough.disabled'
        ),
      })
    : t('channels.dialogs.userAgentPassThrough.inherit');
  const passThroughInheritLabel = passThroughSettings
    ? t('channels.dialogs.bodyPassThrough.inheritWithValue', {
        value: t(passThroughSettings.enabled ? 'channels.dialogs.bodyPassThrough.enabled' : 'channels.dialogs.bodyPassThrough.disabled'),
      })
    : t('channels.dialogs.bodyPassThrough.inherit');
  const [apiKeyStrategy, setApiKeyStrategy] = useState<APIKeyStrategyValue>(() => initialRow?.settings?.apiKeyStrategy ?? 'sticky');
  const [apiKeyRoundRobinSwitchAfter, setApiKeyRoundRobinSwitchAfter] = useState<number>(
    () => initialRow?.settings?.apiKeyRoundRobinSwitchAfter ?? 1
  );

  // Describes the global timeout a channel field inherits when left empty.
  const formatGlobalTimeoutSeconds = (seconds: number | undefined): string => {
    if (seconds === undefined) {
      return t('channels.dialogs.responseTimeout.valueUnset');
    }
    if (seconds <= 0) {
      return t('channels.dialogs.responseTimeout.valueDisabled');
    }
    return `${seconds}s`;
  };
  const formatGlobalTimeoutPlaceholder = (seconds: number | undefined): string =>
    t('channels.dialogs.responseTimeout.inheritWithValue', { value: formatGlobalTimeoutSeconds(seconds) });

  // Memoized proxy config for OAuth exchange
  const proxyConfig: ProxyConfig | undefined = useMemo(() => {
    const trimmedProxyUrl = proxyUrl.trim();
    if (proxyType === ProxyType.URL && trimmedProxyUrl) {
      return {
        type: proxyType,
        url: trimmedProxyUrl,
        ...(proxyUsername && { username: proxyUsername }),
        ...(proxyPassword && { password: proxyPassword }),
      };
    }
    return undefined;
  }, [proxyType, proxyUrl, proxyUsername, proxyPassword]);

  const handleProxyPresetSelect = (presetUrl: string) => {
    const preset = proxyPresets.find((p) => p.url === presetUrl);
    if (preset) {
      setProxyType(ProxyType.URL);
      setProxyUrl(preset.url);
      setProxyUsername(preset.username || '');
      setProxyPassword(preset.password || '');
    }
  };

  // OAuth flows using the reusable hook
  // OAuth credentials are stored in apiKey field as JSON string, not in apiKeys array
  const codexOAuth = useOAuthFlow({
    startFn: codexOAuthStart,
    exchangeFn: codexOAuthExchange,
    proxyConfig,
    onSuccess: (credentials) => {
      form.setValue('credentials.apiKey', credentials, { shouldDirty: true });
    },
  });

  const claudecodeOAuth = useOAuthFlow({
    startFn: claudecodeOAuthStart,
    exchangeFn: claudecodeOAuthExchange,
    proxyConfig,
    onSuccess: (credentials) => {
      form.setValue('credentials.apiKey', credentials, { shouldDirty: true });
    },
  });

  const xaiOAuth = useOAuthFlow({
    startFn: xaiOAuthStart,
    exchangeFn: xaiOAuthExchange,
    proxyConfig,
    onSuccess: (credentials) => {
      form.setValue('credentials.apiKey', credentials, { shouldDirty: true });
    },
  });

  const antigravityOAuth = useOAuthFlow({
    startFn: antigravityOAuthStart,
    exchangeFn: antigravityOAuthExchange,
    proxyConfig,
    onSuccess: (credentials) => {
      form.setValue('credentials.apiKey', credentials, { shouldDirty: true });
    },
  });
  const { reset: resetCodexOAuth } = codexOAuth;
  const { reset: resetClaudecodeOAuth } = claudecodeOAuth;
  const { reset: resetXaiOAuth } = xaiOAuth;
  const { reset: resetAntigravityOAuth } = antigravityOAuth;

  // Provider-based selection state
  const [selectedProvider, setSelectedProvider] = useState<string>(() => {
    if (initialRow) {
      return getProviderFromChannelType(initialRow.type) || 'openai';
    }
    return 'openai';
  });
  const [selectedApiFormat, setSelectedApiFormat] = useState<ApiFormat>(() => {
    if (initialRow) {
      return getInitialApiFormatForChannel(
        initialRow.type,
        CHANNEL_CONFIGS[initialRow.type as ChannelType]?.apiFormat || OPENAI_CHAT_COMPLETIONS,
        initialRow.settings?.modelProtocols,
        initialRow.settings?.realtime
      );
    }
    return OPENAI_CHAT_COMPLETIONS;
  });
  const [realtimeHost, setRealtimeHost] = useState(initialRow?.settings?.realtime?.baseURL || undefined);
  const [realtimeTimeout, setRealtimeTimeout] = useState(getRealtimeHandshakeTimeoutInputValue(initialRow?.settings?.realtime?.handshakeTimeoutMs));
  const [realtimeClientEventsPerSecond, setRealtimeClientEventsPerSecond] = useState(getRealtimeClientEventsPerSecondInputValue(initialRow?.settings?.realtime?.clientEventsPerSecond));
  const [responsesTransport, setResponsesTransport] = useState<ResponsesTransport>(() => getResponsesTransportFromChannel(initialRow));
  const initialCodexResponses = useMemo(() => getCodexResponsesWebSocketState(initialRow), [initialRow]);
  const [codexResponsesWebSocket, setCodexResponsesWebSocket] = useState(initialCodexResponses.enabled);
  const [preferResponsesWebSocket, setPreferResponsesWebSocket] = useState<boolean>();
  const [useGeminiVertex, setUseGeminiVertex] = useState(() => {
    if (initialRow) {
      return initialRow.type === 'gemini_vertex';
    }
    return false;
  });
  const [useAnthropicAws, setUseAnthropicAws] = useState(() => {
    if (initialRow) {
      return initialRow.type === 'anthropic_aws';
    }
    return false;
  });
  const [useAnthropicGcp, setUseAnthropicGcp] = useState(() => {
    if (initialRow) {
      return initialRow.type === 'anthropic_gcp';
    }
    return false;
  });
  const [useKimiCoding, setUseKimiCoding] = useState(() => {
    if (initialRow) {
      return initialRow.type === 'moonshot_coding';
    }
    return false;
  });

  useEffect(() => {
    if (!initialRow) return;

    const provider = getProviderFromChannelType(initialRow.type) || 'openai';
    setSelectedProvider(provider);
    const apiFormat = getInitialApiFormatForChannel(
      initialRow.type,
      CHANNEL_CONFIGS[initialRow.type as ChannelType]?.apiFormat || OPENAI_CHAT_COMPLETIONS,
      initialRow.settings?.modelProtocols,
      initialRow.settings?.realtime
    );
    setSelectedApiFormat(apiFormat);
    setResponsesTransport(getResponsesTransportFromChannel(initialRow));
    setRealtimeHost(initialRow.settings?.realtime?.baseURL || undefined);
    setRealtimeTimeout(getRealtimeHandshakeTimeoutInputValue(initialRow.settings?.realtime?.handshakeTimeoutMs));
    setRealtimeClientEventsPerSecond(getRealtimeClientEventsPerSecondInputValue(initialRow.settings?.realtime?.clientEventsPerSecond));
    setCodexResponsesWebSocket(getCodexResponsesWebSocketState(initialRow).enabled);
    setUseGeminiVertex(initialRow.type === 'gemini_vertex');
    setUseAnthropicAws(initialRow.type === 'anthropic_aws');
    setUseAnthropicGcp(initialRow.type === 'anthropic_gcp');
    setUseKimiCoding(initialRow.type === 'moonshot_coding');

    // Detect authMode for codex and claudecode
    const savedAuthMode = getSavedAuthMode(initialRow);
    if (savedAuthMode) setAuthMode(savedAuthMode);
    if (initialRow.type === 'codex') setCodexAuthJSONText(getSavedCodexAuthJSONText(initialRow));
  }, [initialRow]);

  useEffect(() => {
    if (!open) {
      hasAutoSetDuplicateNameRef.current = false;
      resetCodexOAuth();
      resetClaudecodeOAuth();
      resetAntigravityOAuth();
      resetXaiOAuth();
      setCodexAuthJSONText('');
      codexThirdPartyBaseURLRef.current = '';
      setCodexResponsesWebSocket(initialCodexResponses.enabled);
      setPreferResponsesWebSocket(undefined);
      setXaiSSOToken('');
    }
  }, [open, resetCodexOAuth, resetClaudecodeOAuth, resetAntigravityOAuth, resetXaiOAuth, initialCodexResponses.enabled]);

  const resetFetchedCatalog = useCallback(() => {
    setFetchedModels([]);
    setFetchedModelPrices({});
    setModelCatalog(undefined);
    setUseFetchedModels(false);
    setShowFetchedModelsPanel(false);
    setSelectedFetchedModels([]);
  }, []);

  useEffect(() => {
    if (!open) {
      setShowApiKey(false);
      setShowCommandCodeAuthCookie(false);
      setShowOllamaAuthCookie(false);
      setShowApiKeysPanel(false);
      setApiKeysSearch('');
      setSelectedKeysToRemove(new Set());
      setConfirmRemoveSelectedOpen(false);
      setConfirmRemoveKey(null);
      setConfirmDisableKey(null);
      setPatternError(null);
      resetFetchedCatalog();
      setShowSupportedModelsPanel(false);
      setSelectedDefaultModels([]);
      setFetchedModelsSearch('');
      setSupportedModelsSearch('');
      setShowNotAddedModelsOnly(false);
      setApplyPatternFilter(false);
      setSupportedModelsExpanded(false);
    }
  }, [open, resetFetchedCatalog]);

  useEffect(() => {
    if (!open) return;

    const timer = setTimeout(() => {
      const target = providerRefs.current[selectedProvider];
      const container = providerListRef.current;
      if (target && container) {
        const isHorizontal =
          (window.getComputedStyle(container).overflowX === 'auto' || window.getComputedStyle(container).overflowX === 'scroll') &&
          container.scrollWidth > container.clientWidth;
        if (isHorizontal) {
          const targetCenter = target.offsetLeft + target.clientWidth / 2;
          container.scrollLeft = Math.max(0, targetCenter - container.clientWidth / 2);
        } else {
          const targetCenter = target.offsetTop + target.clientHeight / 2;
          container.scrollTop = Math.max(0, targetCenter - container.clientHeight / 2);
        }
      }
    }, 100);

    return () => clearTimeout(timer);
  }, [open, isEdit, selectedProvider]);

  const setProviderListRef = useCallback(
    (el: HTMLDivElement | null) => {
      providerListRef.current = el;
      providerHorizontalScrollRef(el);
    },
    [providerHorizontalScrollRef]
  );

  // Auto-open supported models panel when showModelsPanel is true
  useEffect(() => {
    if (open && showModelsPanel && initialRow && initialRow.supportedModels.length > 0) {
      setShowSupportedModelsPanel(true);
      setShowFetchedModelsPanel(false);
      setShowApiKeysPanel(false);
    }
  }, [open, showModelsPanel, initialRow]);

  // Get available providers (excluding fake types)
  const availableProviders = useMemo(
    () =>
      Object.entries(PROVIDER_CONFIGS)
        .filter(([, config]) => {
          // Filter out providers that only have fake types
          const nonFakeTypes = config.channelTypes.filter((t) => !t.endsWith('_fake'));
          return nonFakeTypes.length > 0;
        })
        .map(([key, config]) => ({
          key,
          label: t(`channels.providers.${key}`),
          icon: config.icon,
          channelTypes: config.channelTypes.filter((t) => !t.endsWith('_fake')),
        })),
    [t]
  );

  // Get available API formats for selected provider
  const availableApiFormats = useMemo(() => {
    return getApiFormatsForProvider(selectedProvider);
  }, [selectedProvider]);

  const availableApiFormatOptions = useMemo<ApiFormatOption[]>(() => {
    if (selectedProvider !== 'openai') return availableApiFormats;

    const options: ApiFormatOption[] = [];
    for (const format of availableApiFormats) {
      options.push(format);
      if (format === OPENAI_RESPONSES) {
        options.push(OPENAI_RESPONSES_WEBSOCKET);
      }
    }
    return options;
  }, [availableApiFormats, selectedProvider]);

  const selectedApiFormatOption: ApiFormatOption =
    selectedApiFormat === OPENAI_RESPONSES && responsesTransport === 'websocket' ? OPENAI_RESPONSES_WEBSOCKET : selectedApiFormat;

  const getApiFormatLabel = useCallback(
    (format: ApiFormat) => {
      return t(`channels.dialogs.fields.apiFormat.formats.${format}`);
    },
    [t]
  );

  const getApiFormatOptionLabel = useCallback(
    (format: ApiFormatOption) => {
      if (format === OPENAI_RESPONSES_WEBSOCKET) {
        return t('channels.dialogs.fields.apiFormat.formats.openai/responses_websocket');
      }
      return getApiFormatLabel(format);
    },
    [getApiFormatLabel, t]
  );

  // Determine the actual channel type based on provider and API format
  const derivedChannelType = useMemo(() => {
    // If gemini/contents is selected and vertex checkbox is checked, use gemini_vertex
    if (selectedApiFormat === 'gemini/contents' && useGeminiVertex) {
      return 'gemini_vertex';
    }

    // If anthropic/messages is selected, check which variant is selected
    if (selectedApiFormat === 'anthropic/messages') {
      if (selectedProvider === 'anthropic' && useAnthropicAws) return 'anthropic_aws';
      if (selectedProvider === 'anthropic' && useAnthropicGcp) return 'anthropic_gcp';
      if (selectedProvider === 'moonshot' && useKimiCoding) return 'moonshot_coding';
    }

    return getChannelTypeForApiFormat(selectedProvider, selectedApiFormat) || 'openai';
  }, [selectedProvider, selectedApiFormat, useGeminiVertex, useAnthropicAws, useAnthropicGcp, useKimiCoding]);

  const formSchema = isEdit ? updateChannelInputSchema : createChannelInputSchema;

  const form = useForm<z.infer<typeof formSchema>>({
    resolver: zodResolver(formSchema),
    defaultValues:
      isEdit && currentRow
        ? {
            type: currentRow.type,
            baseURL: getInitialBaseURL(currentRow),
            name: currentRow.name,
            policies: currentRow.policies ?? { stream: 'unlimited' },
            supportedModels: currentRow.supportedModels,
            autoSyncSupportedModels: currentRow.autoSyncSupportedModels,
            autoSyncModelPattern: currentRow.autoSyncModelPattern || '',
            defaultTestModel: currentRow.defaultTestModel,
            tags: currentRow.tags || [],
            remark: currentRow.remark || '',
            credentials: {
              // OAuth 类型的凭据存储在 apiKey 字段，不放入 apiKeys
              apiKey: currentRow.credentials?.apiKey || undefined,
              apiKeys: currentRow.credentials?.apiKeys || [],
              vertexApiKeys: currentRow.type === 'gemini_vertex' ? (currentRow.credentials?.vertexApiKeys ?? undefined) : [],
              vertexServiceAccounts:
                currentRow.type === 'gemini_vertex' ? (currentRow.credentials?.vertexServiceAccounts ?? undefined) : [],
              managementApiKey: currentRow.credentials?.managementApiKey || undefined,
              gcp: {
                region: currentRow.credentials?.gcp?.region || '',
                projectID: currentRow.credentials?.gcp?.projectID || '',
                jsonData: currentRow.credentials?.gcp?.jsonData || '',
              },
            },
            settings: currentRow.settings ?? undefined,
          }
        : duplicateFromRow
          ? {
              type: duplicateFromRow.type,
              baseURL: getInitialBaseURL(duplicateFromRow),
              name: duplicateFromRow.name,
              policies: duplicateFromRow.policies ?? { stream: 'unlimited' },
              supportedModels: duplicateFromRow.supportedModels,
              autoSyncSupportedModels: duplicateFromRow.autoSyncSupportedModels,
              autoSyncModelPattern: duplicateFromRow.autoSyncModelPattern || '',
              defaultTestModel: duplicateFromRow.defaultTestModel,
              tags: duplicateFromRow.tags || [],
              remark: duplicateFromRow.remark || '',
              settings: duplicateFromRow.settings ?? undefined,
              credentials: {
                // OAuth 类型的凭据存储在 apiKey 字段，不放入 apiKeys
                apiKey: duplicateFromRow.credentials?.apiKey || undefined,
                apiKeys: duplicateFromRow.credentials?.apiKeys || [],
                vertexApiKeys: duplicateFromRow.type === 'gemini_vertex' ? (duplicateFromRow.credentials?.vertexApiKeys ?? undefined) : [],
                vertexServiceAccounts:
                  duplicateFromRow.type === 'gemini_vertex'
                    ? (duplicateFromRow.credentials?.vertexServiceAccounts ?? undefined)
                    : [],
                managementApiKey: duplicateFromRow.credentials?.managementApiKey || undefined,
                gcp: {
                  region: duplicateFromRow.credentials?.gcp?.region || '',
                  projectID: duplicateFromRow.credentials?.gcp?.projectID || '',
                  jsonData: duplicateFromRow.credentials?.gcp?.jsonData || '',
                },
              },
            }
          : {
              type: derivedChannelType,
              baseURL: getDefaultBaseURL(derivedChannelType),
              name: '',
              policies: { stream: 'unlimited' },
              credentials: {
                apiKeys: [],
                vertexApiKeys: [],
                vertexServiceAccounts: [],
                managementApiKey: undefined,
                gcp: {
                  region: '',
                  projectID: '',
                  jsonData: '',
                },
              },
              supportedModels: [],
              defaultTestModel: '',
              tags: [],
              remark: '',
              settings: undefined,
            },
  });
  const { dirtyFields } = form.formState;
  const hasFormChanges = Object.keys(dirtyFields).length > 0;
  const keepSavedClaudeOAuth =
    isEdit &&
    currentRow?.type === 'claudecode' &&
    authMode === 'official' &&
    isOfficialClaudeCodeChannel(currentRow) &&
    !dirtyFields.credentials?.apiKey;

  // These controls live outside react-hook-form, but navigating away must still
  // warn before discarding their edits.
  const localSettingsSnapshot = JSON.stringify({
    supportedModels,
    manualModels,
    proxyType,
    proxyUrl,
    proxyUsername,
    proxyPassword,
    passThroughUserAgent,
    passThroughBody,
    quotaRoutingMode,
    retryableStatusCodesText,
    retryableErrorPatternsText,
    maxSingleChannelRetriesText,
    responseTimeoutMode,
    streamFirstEventTimeoutText,
    nonStreamResponseTimeoutText,
    apiKeyStrategy,
    apiKeyRoundRobinSwitchAfter,
    authMode,
    codexAuthJSONText,
    xaiSSOToken,
    selectedProvider,
    selectedApiFormat,
    realtimeHost,
    realtimeTimeout,
    realtimeClientEventsPerSecond,
    responsesTransport,
    codexResponsesWebSocket,
    preferResponsesWebSocket,
    useGeminiVertex,
    useAnthropicAws,
    useAnthropicGcp,
    useKimiCoding,
  });
  const initialLocalSettings = useRef(localSettingsSnapshot);
  useEffect(() => {
    if (!open) initialLocalSettings.current = localSettingsSnapshot;
  }, [open, localSettingsSnapshot]);

  const vertexApiKeyFields = useFieldArray({ control: form.control, name: 'credentials.vertexApiKeys' });
  const vertexServiceAccountFields = useFieldArray({ control: form.control, name: 'credentials.vertexServiceAccounts' });
  const vertexServiceAccountRowsRef = useRef(vertexServiceAccountFields.fields);
  const vertexJSONReads = useRef(new Map<string, symbol>());
  useEffect(() => {
    vertexServiceAccountRowsRef.current = vertexServiceAccountFields.fields;
  }, [vertexServiceAccountFields.fields]);
  useEffect(() => {
    if (!open) {
      vertexJSONReads.current.clear();
      setRevealedServiceAccountIds(new Set());
    }
  }, [open]);
  // A saved service account JSON holds a private key, so it stays collapsed until the
  // operator explicitly reopens it; new and blank rows start revealed.
  const [revealedServiceAccountIds, setRevealedServiceAccountIds] = useState<Set<string>>(new Set());
  const apiKeys = form.watch('credentials.apiKeys');
  const apiKeysCount = useMemo(() => (apiKeys || []).filter((k) => k.trim().length > 0).length, [apiKeys]);
  const isSubmitting = createChannel.isPending || duplicateChannel.isPending || updateChannelSettings.isPending;

  const { data: disabledKeys = [], isFetching: isFetchingDisabledKeys } = useChannelDisabledAPIKeys(currentRow?.id || '', {
    enabled: isEdit && !!currentRow?.id && showApiKeysPanel,
  });

  const disabledKeySet = useMemo(() => new Set(disabledKeys.map((dk) => dk.key)), [disabledKeys]);

  // Keys that exist in the backend (used to hide disable/enable button for unsaved new keys)
  const savedAPIKeySet = useMemo(
    () => new Set((currentRow?.credentials?.apiKeys || []).filter((k) => k.trim().length > 0)),
    [currentRow?.credentials?.apiKeys]
  );

  const disableAPIKey = useDisableChannelAPIKey();
  const enableAPIKey = useEnableChannelAPIKey();

  useEffect(() => {
    if (!open || !isDuplicate || !duplicateFromRow) return;
    if (!allChannelNamesLoaded) return;
    if (hasAutoSetDuplicateNameRef.current) return;

    const currentName = form.getValues('name');
    if (currentName !== duplicateFromRow.name) {
      return;
    }

    const nextName = getNextDuplicateName(duplicateFromRow.name, new Set(allChannelNames));
    form.setValue('name', nextName);
    hasAutoSetDuplicateNameRef.current = true;
  }, [open, isDuplicate, duplicateFromRow, allChannelNamesLoaded, allChannelNames, form]);
  const selectedType = form.watch('type') as ChannelType | undefined;
  const isGeminiVertex = (selectedType || derivedChannelType) === 'gemini_vertex';
  const watchedAutoSync = form.watch('autoSyncSupportedModels');
  const watchedAutoSyncPattern = form.watch('autoSyncModelPattern');

  const activeChannelType = selectedType || derivedChannelType;
  const isCodexType = activeChannelType === 'codex';
  const isAntigravityType = activeChannelType === 'antigravity';
  const isClineType = activeChannelType === 'cline';
  const isClaudeCodeType = activeChannelType === 'claudecode';
  const isCopilotType = activeChannelType === 'github_copilot';
  const isXAISubscriptionType = activeChannelType === 'xai_subscription';
  const isZenmuxType = ['zenmux', 'zenmux_responses', 'zenmux_anthropic', 'zenmux_gemini', 'zenmux_video'].includes(activeChannelType);
  const isCommandCodeType = activeChannelType === 'commandcode' || activeChannelType === 'commandcode_anthropic';
  const isOllamaType = activeChannelType === 'ollama' || activeChannelType === 'ollama_anthropic';

  // OAuth providers cannot have their provider/API format changed during edit.
  // Derived from currentRow credentials so it stays stable across re-renders
  // and is not affected by mutable authMode state.
  const isOAuthChannel = useMemo(() => {
    if (!isEdit || !currentRow) return false;
    if (alwaysOAuthProviderKeys.includes(currentRow.type)) return true;
    if (currentRow.type === 'codex') return isOfficialCodexChannel(currentRow);
    if (currentRow.type === 'claudecode') return isOfficialClaudeCodeChannel(currentRow);
    return false;
  }, [isEdit, currentRow]);

  const wrapUnsupported = useCallback(
    (enabled: boolean, children: React.ReactNode, wrapperClassName: string) => {
      if (!enabled) return children;
      return (
        <Tooltip>
          <TooltipTrigger asChild>
            <span className={wrapperClassName}>{children}</span>
          </TooltipTrigger>
          <TooltipContent>
            <p>{t('channels.dialogs.fields.unsupported')}</p>
          </TooltipContent>
        </Tooltip>
      );
    },
    [t]
  );

  const baseURLPlaceholder = useMemo(() => {
    const currentType = selectedType || derivedChannelType;
    if (selectedApiFormat === OPENAI_RESPONSES && responsesTransport === 'websocket') {
      const websocketBaseURL = getResponsesWebSocketBaseURL(currentType);
      if (websocketBaseURL) {
        return websocketBaseURL;
      }
    }
    const defaultURL = getDefaultBaseURL(currentType);
    if (defaultURL) {
      return defaultURL;
    }
    return t('channels.dialogs.fields.baseURL.placeholder');
  }, [selectedType, derivedChannelType, selectedApiFormat, responsesTransport, t]);

  const watchedBaseURL = form.watch('baseURL');
  const claudeCredential = isClaudeCodeType
    ? getFetchModelsApiKey({
        type: activeChannelType,
        authMode,
        oauthApiKey: form.watch('credentials.apiKey'),
        apiKeys: form.watch('credentials.apiKeys'),
      })
    : undefined;
  useEffect(() => {
    resetFetchedCatalog();
    return () => {
      catalogGeneration.current++;
    };
  }, [activeChannelType, authMode, claudeCredential, watchedBaseURL, currentRow?.id, open, resetFetchedCatalog]);
  const codexResponsesWebSocketURL =
    isCodexType && codexResponsesWebSocket ? getCodexResponsesWebSocketURL(watchedBaseURL, initialRow?.endpoints) : undefined;

  // Sync form type when provider or API format changes
  const handleProviderChange = useCallback(
    (provider: string) => {
      if (isOAuthChannel) return;
      if (isEdit && alwaysOAuthProviderKeys.includes(provider)) return;
      setSelectedProvider(provider);
      setRealtimeHost(undefined);
      setRealtimeTimeout(getRealtimeHandshakeTimeoutInputValue(undefined));
      setRealtimeClientEventsPerSecond(getRealtimeClientEventsPerSecondInputValue(undefined));
      setAuthMode(isEdit && ['codex', 'claudecode'].includes(provider) ? 'third-party' : 'official');

      if (provider !== 'gemini') {
        setUseGeminiVertex(false);
      }
      if (provider !== 'anthropic') {
        setUseAnthropicAws(false);
        setUseAnthropicGcp(false);
      }
      if (provider !== 'moonshot') {
        setUseKimiCoding(false);
      }

      if (provider === 'codex') {
        setSelectedApiFormat(OPENAI_RESPONSES);
        form.setValue('type', 'codex');
        if (!isEdit) {
          const baseURL = getDefaultBaseURL('codex');
          if (baseURL) {
            form.setValue('baseURL', baseURL, { shouldDirty: true });
          }
          setFetchedModels([]);
          setUseFetchedModels(false);
        }
        return;
      }

      if (provider === 'xai_subscription') {
        setSelectedApiFormat(OPENAI_RESPONSES);
        setResponsesTransport('http');
        form.setValue('type', 'xai_subscription');
        if (!isEdit) {
          const baseURL = getDefaultBaseURL('xai_subscription');
          if (baseURL) {
            form.setValue('baseURL', baseURL, { shouldDirty: true });
          }
          setFetchedModels([]);
          setUseFetchedModels(false);
        }
        return;
      }

      if (provider === 'antigravity') {
        setSelectedApiFormat(GEMINI_CONTENTS);
        form.setValue('type', 'antigravity');
        if (!isEdit) {
          setFetchedModels([]);
          setUseFetchedModels(false);
          if (!isDuplicate) {
            const baseURL = getDefaultBaseURL('antigravity');
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          }
        }
        return;
      }

      const formats = getApiFormatsForProvider(provider);
      const currentFormat = selectedApiFormat;
      let newFormat = currentFormat;

      if (!formats.includes(currentFormat)) {
        newFormat = formats[0] || 'openai/chat_completions';
      }

      setSelectedApiFormat(newFormat);
      const newChannelType =
        provider === 'gemini' && newFormat === 'gemini/contents' && useGeminiVertex
          ? 'gemini_vertex'
          : provider === 'anthropic' && newFormat === 'anthropic/messages' && useAnthropicAws
            ? 'anthropic_aws'
            : provider === 'anthropic' && newFormat === 'anthropic/messages' && useAnthropicGcp
              ? 'anthropic_gcp'
              : provider === 'moonshot' && newFormat === 'anthropic/messages' && useKimiCoding
                ? 'moonshot_coding'
                : getChannelTypeForApiFormat(provider, newFormat);
      if (newChannelType) {
        form.setValue('type', newChannelType);
        if (!isEdit) {
          if (!isDuplicate) {
            const baseURL = getDefaultBaseURL(newChannelType);
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          }
          setFetchedModels([]);
          setUseFetchedModels(false);
        }
      }
    },
    [form, useGeminiVertex, useAnthropicAws, useAnthropicGcp, useKimiCoding, isDuplicate, isEdit, selectedApiFormat, isOAuthChannel]
  );

  const handleApiFormatChange = useCallback(
    (formatOption: ApiFormatOption) => {
      if (isOAuthChannel) return;
      if (selectedProvider === 'codex' || selectedProvider === 'antigravity') return;

      const format = formatOption === OPENAI_RESPONSES_WEBSOCKET ? OPENAI_RESPONSES : formatOption;
      const nextResponsesTransport = formatOption === OPENAI_RESPONSES_WEBSOCKET ? 'websocket' : 'http';

      setSelectedApiFormat(format);
      setResponsesTransport(nextResponsesTransport);

      // Reset vertex checkbox if not gemini/contents
      if (format !== 'gemini/contents') {
        setUseGeminiVertex(false);
      }
      // Reset anthropic/kimi checkboxes if not anthropic/messages
      if (format !== 'anthropic/messages') {
        setUseAnthropicAws(false);
        setUseAnthropicGcp(false);
        setUseKimiCoding(false);
      }

      const channelTypeFromFormat = getChannelTypeForApiFormat(selectedProvider, format);
      const newChannelType =
        format === 'gemini/contents' && useGeminiVertex
          ? 'gemini_vertex'
          : format === 'anthropic/messages' && useAnthropicAws
            ? 'anthropic_aws'
            : format === 'anthropic/messages' && useAnthropicGcp
              ? 'anthropic_gcp'
              : format === 'anthropic/messages' && useKimiCoding
                ? 'moonshot_coding'
                : channelTypeFromFormat;
      if (newChannelType) {
        form.setValue('type', newChannelType);

        if (!isEdit) {
          const baseURLFieldState = form.getFieldState('baseURL', form.formState);
          if (nextResponsesTransport === 'websocket') {
            const baseURL = getResponsesWebSocketBaseURL(newChannelType);
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          } else if (!baseURLFieldState.isDirty && !isDuplicate) {
            const baseURL = getDefaultBaseURL(newChannelType);
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          }
        }
      }
    },
    [selectedProvider, form, useGeminiVertex, useAnthropicAws, useAnthropicGcp, useKimiCoding, isDuplicate, isEdit, isOAuthChannel]
  );

  const handleGeminiVertexChange = useCallback(
    (checked: boolean) => {
      if (isOAuthChannel) return;
      setUseGeminiVertex(checked);

      if (selectedApiFormat === 'gemini/contents') {
        const newChannelType = checked ? 'gemini_vertex' : 'gemini';
        form.setValue('type', newChannelType);

        if (!isEdit) {
          const baseURLFieldState = form.getFieldState('baseURL', form.formState);
          if (!baseURLFieldState.isDirty && !isDuplicate) {
            const baseURL = getDefaultBaseURL(newChannelType);
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          }
        }
      }
    },
    [selectedApiFormat, form, isDuplicate, isEdit, isOAuthChannel]
  );

  const handleAnthropicAwsChange = useCallback(
    (checked: boolean) => {
      if (isOAuthChannel) return;
      setUseAnthropicAws(checked);
      if (checked) setUseAnthropicGcp(false);

      if (selectedApiFormat === 'anthropic/messages') {
        const newChannelType = checked ? 'anthropic_aws' : 'anthropic';
        form.setValue('type', newChannelType);

        if (!isEdit) {
          const baseURLFieldState = form.getFieldState('baseURL', form.formState);
          if (!baseURLFieldState.isDirty && !isDuplicate) {
            const baseURL = getDefaultBaseURL(newChannelType);
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          }
        }
      }
    },
    [selectedApiFormat, form, isDuplicate, isEdit, isOAuthChannel]
  );

  const handleAnthropicGcpChange = useCallback(
    (checked: boolean) => {
      if (isOAuthChannel) return;
      setUseAnthropicGcp(checked);
      if (checked) setUseAnthropicAws(false);

      if (selectedApiFormat === 'anthropic/messages') {
        const newChannelType = checked ? 'anthropic_gcp' : 'anthropic';
        form.setValue('type', newChannelType);

        if (!isEdit) {
          const baseURLFieldState = form.getFieldState('baseURL', form.formState);
          if (!baseURLFieldState.isDirty && !isDuplicate) {
            const baseURL = getDefaultBaseURL(newChannelType);
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          }
        }
      }
    },
    [selectedApiFormat, form, isDuplicate, isEdit, isOAuthChannel]
  );

  const handleKimiCodingChange = useCallback(
    (checked: boolean) => {
      if (isOAuthChannel) return;
      setUseKimiCoding(checked);

      if (selectedApiFormat === 'anthropic/messages') {
        const newChannelType = checked ? 'moonshot_coding' : 'moonshot_anthropic';
        form.setValue('type', newChannelType);

        if (!isEdit) {
          const baseURLFieldState = form.getFieldState('baseURL', form.formState);
          if (!baseURLFieldState.isDirty && !isDuplicate) {
            const baseURL = getDefaultBaseURL(newChannelType);
            if (baseURL) {
              form.resetField('baseURL', { defaultValue: baseURL });
            }
          }
        }
      }
    },
    [selectedApiFormat, form, isDuplicate, isEdit, isOAuthChannel]
  );

  // The Command Code quota cookie only exists on Command Code channel types.
  // Reset the reveal state as soon as the active type leaves the two types.
  useEffect(() => {
    if (!isCommandCodeType) {
      setShowCommandCodeAuthCookie(false);
    }
    if (!isOllamaType) {
      setShowOllamaAuthCookie(false);
    }
  }, [isCommandCodeType, isOllamaType]);

  useEffect(() => {
    if (isEdit || isDuplicate) return;

    if (!isCodexType) {
      resetCodexOAuth();
    }
    if (selectedProvider !== 'claudecode') {
      resetClaudecodeOAuth();
    }
    if (selectedProvider !== 'antigravity') {
      resetAntigravityOAuth();
    }
    if (selectedProvider !== 'xai_subscription') {
      resetXaiOAuth();
      setXaiSSOToken('');
    }

    const providerToChannelType: Partial<Record<string, ChannelType>> = {
      claudecode: authMode === 'official' ? 'claudecode' : undefined,
      codex: authMode === 'official' || authMode === 'auth-json' ? 'codex' : undefined,
      antigravity: 'antigravity',
      xai_subscription: 'xai_subscription',
    };

    const channelTypeForURL: ChannelType | undefined = providerToChannelType[selectedProvider];

    if (channelTypeForURL) {
      const baseURL = getDefaultBaseURL(channelTypeForURL);
      if (baseURL) {
        // Use setValue instead of resetField to avoid infinite loop
        const currentURL = form.getValues('baseURL');
        if (!currentURL || currentURL !== baseURL) {
          form.setValue('baseURL', baseURL);
        }
      }
    }
  }, [
    isEdit,
    isDuplicate,
    isCodexType,
    selectedProvider,
    authMode,
    form,
    resetCodexOAuth,
    resetClaudecodeOAuth,
    resetAntigravityOAuth,
    resetXaiOAuth,
  ]);

  const watchedDefaultTestModel = form.watch('defaultTestModel');
  useEffect(() => {
    if (supportedModels.length === 0) return;
    const realtimeModels = getRealtimeQuickModels(selectedApiFormat);
    const realtimeTestModel = realtimeModels && supportedModels.find((model) => realtimeModels.includes(model));
    if (realtimeModels && realtimeTestModel && (!watchedDefaultTestModel || !realtimeModels.includes(watchedDefaultTestModel) || !supportedModels.includes(watchedDefaultTestModel))) {
      form.setValue('defaultTestModel', realtimeTestModel);
      return;
    }
    if (!realtimeModels && watchedDefaultTestModel && isRealtimeQuickModel(watchedDefaultTestModel)) {
      const ordinaryTestModel = supportedModels.find((model) => !isRealtimeQuickModel(model));
      if (ordinaryTestModel) {
        form.setValue('defaultTestModel', ordinaryTestModel);
        return;
      }
    }
    if (!isEdit && !isDuplicate) {
      if (!watchedDefaultTestModel || !supportedModels.includes(watchedDefaultTestModel)) {
        form.setValue('defaultTestModel', supportedModels[0]);
      }
      return;
    }
    if (watchedDefaultTestModel && !supportedModels.includes(watchedDefaultTestModel)) {
      form.setValue('defaultTestModel', supportedModels[0]);
    }
  }, [supportedModels, watchedDefaultTestModel, selectedApiFormat, isEdit, isDuplicate, form]);

  const renderOAuthSection = useCallback(
    (oauth: ReturnType<typeof useOAuthFlow>, description: string) => (
      <div className='mt-3 space-y-2'>
        <div className='rounded-md border p-3'>
          <div className='flex flex-wrap items-center gap-2'>
            <Button type='button' variant='secondary' onClick={oauth.start} disabled={oauth.isStarting}>
              {oauth.isStarting ? t('channels.dialogs.oauth.buttons.starting') : t('channels.dialogs.oauth.buttons.startOAuth')}
            </Button>
            {oauth.authUrl && (
              <Button type='button' variant='ghost' onClick={() => window.open(oauth.authUrl || '', '_blank', 'noopener,noreferrer')}>
                {t('channels.dialogs.oauth.buttons.openOAuthLink')}
              </Button>
            )}
          </div>

          {oauth.authUrl && (
            <div className='mt-3 space-y-2'>
              <FormLabel className='text-sm font-medium'>{t('channels.dialogs.oauth.labels.authorizationUrl')}</FormLabel>
              <Textarea
                value={oauth.authUrl}
                readOnly
                className='min-h-[60px] resize-none font-mono text-xs'
                placeholder={t('channels.dialogs.oauth.placeholders.authorizationUrl')}
              />
            </div>
          )}

          <div className='mt-3 space-y-2'>
            <FormLabel className='text-sm font-medium'>{t('channels.dialogs.oauth.labels.callbackUrl')}</FormLabel>
            <Textarea
              value={oauth.callbackUrl}
              onChange={(e) => oauth.setCallbackUrl(e.target.value)}
              placeholder={t('channels.dialogs.oauth.placeholders.callbackUrl')}
              className='min-h-[80px] resize-y font-mono text-xs'
            />
            <Button type='button' onClick={oauth.exchange} disabled={oauth.isExchanging || !oauth.sessionId}>
              {oauth.isExchanging
                ? t('channels.dialogs.oauth.buttons.exchanging')
                : t('channels.dialogs.oauth.buttons.exchangeAndFillApiKey')}
            </Button>
          </div>

          <p className='mt-2 text-xs text-amber-600 dark:text-amber-400'>{t('channels.dialogs.proxy.oauthHint')}</p>
          <p className='text-muted-foreground mt-2 text-xs'>{description}</p>
        </div>
      </div>
    ),
    [t]
  );

  const applyXAISSO = useCallback(async () => {
    const token = xaiSSOToken.trim();
    if (!token) {
      toast.error(t('channels.dialogs.xaiSso.errors.required'));
      return;
    }

    setIsImportingXAISSO(true);
    try {
      const result = await xaiDecodeSSO({
        sso_token: token,
        ...(proxyConfig ? { proxy: proxyConfig } : {}),
      });
      form.setValue('credentials.apiKey', result.credentials, {
        shouldDirty: true,
        shouldTouch: true,
        shouldValidate: true,
      });
      setXaiSSOToken('');
      toast.success(t('channels.dialogs.xaiSso.messages.imported'));
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    } finally {
      setIsImportingXAISSO(false);
    }
  }, [form, proxyConfig, t, xaiSSOToken]);

  const applyCodexAuthJSON = useCallback(async () => {
    try {
      const result = await codexDecodeAuthJSON({ auth_json: codexAuthJSONText });
      form.setValue('credentials.apiKey', result.credentials, {
        shouldDirty: true,
        shouldTouch: true,
        shouldValidate: true,
      });
      toast.success(t('channels.dialogs.codexAuthJson.messages.applied'));
    } catch {
      toast.error(t('channels.dialogs.codexAuthJson.messages.invalid'));
    }
  }, [codexAuthJSONText, form, t]);

  const onSubmit = async (values: z.infer<typeof formSchema>) => {
    // Check if there are selected fetched models that haven't been confirmed
    if (selectedFetchedModels.length > 0) {
      toast.error(t('channels.messages.modelsNotConfirmed'));
      return;
    }

    try {
      if (values.credentials?.apiKeys) {
        values.credentials.apiKeys = [...new Set(values.credentials.apiKeys.map((key) => key.trim()).filter((key) => key.length > 0))];
      }

      const retryableStatusCodes = parseRetryableStatusCodesInput(retryableStatusCodesText);
      if (retryableStatusCodes === null) {
        toast.error(t('channels.dialogs.retryableStatusCodes.validation'));
        return;
      }

      const retryableErrorPatterns = parseRetryableErrorPatternsInput(retryableErrorPatternsText);
      if (retryableErrorPatterns === null) {
        toast.error(t('channels.dialogs.retryableErrorPatterns.validation'));
        return;
      }

      const maxSingleChannelRetriesParsed = parseMaxSingleChannelRetriesInput(maxSingleChannelRetriesText);
      if (!maxSingleChannelRetriesParsed.valid) {
        toast.error(t('channels.dialogs.maxSingleChannelRetries.validation'));
        return;
      }
      const maxSingleChannelRetries = maxSingleChannelRetriesParsed.value;

      const streamFirstEventTimeoutSeconds =
        responseTimeoutMode === 'CUSTOM' ? parseResponseTimeoutSeconds(streamFirstEventTimeoutText) : null;
      const nonStreamResponseTimeoutSeconds =
        responseTimeoutMode === 'CUSTOM' ? parseResponseTimeoutSeconds(nonStreamResponseTimeoutText) : null;
      if (streamFirstEventTimeoutSeconds === undefined || nonStreamResponseTimeoutSeconds === undefined) {
        toast.error(t('channels.dialogs.responseTimeout.validation'));
        return;
      }

      const responseTimeout: ChannelSettings['responseTimeout'] =
        responseTimeoutMode === 'CUSTOM'
          ? {
              mode: 'CUSTOM',
              streamFirstEventTimeoutSeconds,
              nonStreamResponseTimeoutSeconds,
            }
          : null;

      const currentRealtime = values.settings?.realtime;
      const realtimeChannelType = values.type ?? derivedChannelType;
      const matchingRealtime = (realtimeChannelType === 'openai' && currentRealtime?.protocol === 'openai/realtime-ws') || (realtimeChannelType === 'bailian' && currentRealtime?.protocol === 'qwen/realtime-ws') ? currentRealtime : undefined;
      let realtime: ChannelSettings['realtime'];
      try {
        realtime = realtimeForSelection(selectedApiFormat, matchingRealtime, getChannelBaseURLInputValue(selectedApiFormat, values.baseURL, realtimeHost), realtimeTimeout, realtimeClientEventsPerSecond) ?? null;
      } catch (error) {
        toast.error(t(error instanceof Error ? error.message : 'channels.realtime.invalidHost'));
        return;
      }

      const valuesForSubmit = isEdit
        ? values
        : {
            ...values,
            type: derivedChannelType,
          };

      // Vertex credentials are project-bound triples and are the only credential for
      // that channel type: a leftover singular apiKey would still be selected at
      // runtime and would not resolve to a project/region pair. Both Vertex lists are
      // submitted together so editing an API key never drops the service accounts.
      // Anthropic GCP only uses its own service account credentials. Other channels
      // keep their flat API keys and never carry either provider's Vertex fields.
      const submittedCredentials = valuesForSubmit.credentials;
      const vertexApiKeys = submittedCredentials?.vertexApiKeys;
      const vertexServiceAccounts = submittedCredentials?.vertexServiceAccounts;
      const credentials =
        valuesForSubmit.type === 'gemini_vertex'
          ? {
              ...submittedCredentials,
              apiKey: undefined,
              apiKeys: undefined,
              gcp: undefined,
              vertexApiKeys: vertexApiKeys
                ?.filter((credential) => credential.apiKey.trim().length > 0 || credential.projectID.trim().length > 0)
                .map((credential) => ({
                  projectID: credential.projectID.trim(),
                  apiKey: credential.apiKey.trim(),
                  region: credential.region.trim() || 'global',
                })),
              vertexServiceAccounts: toVertexServiceAccountInputs(vertexServiceAccounts),
            }
          : valuesForSubmit.type === 'anthropic_gcp'
            ? { gcp: submittedCredentials?.gcp }
            : { ...submittedCredentials, gcp: undefined, vertexApiKeys: undefined, vertexServiceAccounts: undefined };

      // A third-party Codex channel authenticates with a plain API key: reject an
      // empty or inherited OAuth-shaped credential instead of saving it.
      const thirdPartyCredentialError = getThirdPartyCredentialError({
        type: values.type || derivedChannelType,
        authMode,
        oauthApiKey: values.credentials?.apiKey,
        apiKeys: values.credentials?.apiKeys,
      });
      if (thirdPartyCredentialError) {
        form.setError('credentials.apiKeys', {
          type: 'manual',
          message: t(thirdPartyCredentialError),
        });
        return;
      }

      const dataWithModels = {
        ...valuesForSubmit,
        supportedModels,
        manualModels,
        credentials: credentials
          ? getThirdPartySubmitCredentials(credentials, {
              type: valuesForSubmit.type,
              authMode,
            })
          : credentials,
      };
      // The Command Code / Ollama quota cookie is a browser-session credential
      // that only belongs on its own channel type. Never let a
      // duplicate/type-switch flow attach it to an unrelated channel type.
      // Clearing it explicitly sends providerQuota: null so the backend
      // removes the stored cookie.
      const isCommandCodeSubmit = valuesForSubmit.type === 'commandcode' || valuesForSubmit.type === 'commandcode_anthropic';
      const commandCodeAuthCookie = isCommandCodeSubmit ? values.settings?.providerQuota?.commandCode?.authCookie?.trim() : undefined;
      const isOllamaSubmit = valuesForSubmit.type === 'ollama' || valuesForSubmit.type === 'ollama_anthropic';
      const ollamaAuthCookie = isOllamaSubmit ? values.settings?.providerQuota?.ollama?.authCookie?.trim() : undefined;
      const settingsForSubmit = values.settings
        ? {
            ...values.settings,
            ...((isCommandCodeSubmit && commandCodeAuthCookie) || (isOllamaSubmit && ollamaAuthCookie) ? {} : { providerQuota: null }),
          }
        : undefined;

      const shouldUseProtocolDefaultBaseURL =
        (isCodexType && (authMode === 'official' || authMode === 'auth-json')) ||
        (isClaudeCodeType && authMode === 'official' && !isDuplicate) ||
        isXAISubscriptionType;
      if (shouldUseProtocolDefaultBaseURL) {
        const currentType = selectedType || derivedChannelType;
        const baseURL = getDefaultBaseURL(currentType);
        if (baseURL) {
          dataWithModels.baseURL = baseURL;
        }
      }

      // Codex always saves an HTTP(S) Base URL; its WebSocket endpoint is derived from it.
      const requiredResponsesTransport: ResponsesTransport = isCodexType ? 'http' : responsesTransport;
      if (
        (isCodexType || selectedApiFormat === OPENAI_RESPONSES) &&
        !baseURLMatchesResponsesTransport(dataWithModels.baseURL, requiredResponsesTransport)
      ) {
        form.setError('baseURL', {
          type: 'manual',
          message: t(getResponsesTransportBaseURLError(requiredResponsesTransport)),
        });
        return;
      }

      if (isCodexType) {
        dataWithModels.endpoints = buildCodexResponsesEndpoints(initialRow?.endpoints, codexResponsesWebSocket);
      }
      const webSocketPreferencePatch = isCodexType ? { preferResponsesWebSocket } : {};
      const codexModelProtocols =
        isCodexType && initialRow ? translateLegacyCodexModelProtocols(initialRow, initialRow.settings?.modelProtocols) : undefined;

      if (isEdit && currentRow) {
        const existingModelProtocols = currentRow.settings?.modelProtocols;
        const shouldUpdateModelProtocols =
          selectedApiFormat === 'zenmux/video' ||
          existingModelProtocols?.some((protocol) => protocol.apiFormats.includes('zenmux/video')) === true;
        const settingsPatch: Partial<ChannelSettings> = {
          realtime,
          passThroughUserAgent,
          passThroughBody,
          retryableStatusCodes,
          retryableErrorPatterns,
          maxSingleChannelRetries,
          apiKeyStrategy,
          apiKeyRoundRobinSwitchAfter:
            apiKeyStrategy === 'round_robin' || apiKeyStrategy === 'round_robin_success' ? apiKeyRoundRobinSwitchAfter : null,

          responseTimeout,
          // Cookie edits (including clearing the saved cookie) travel through
          // the settings patch; mergeChannelSettingsForUpdate preserves the
          // field when the patch omits it and carries the null clear through.
          providerQuota: settingsForSubmit?.providerQuota,
          ...quotaRoutingModeSettingsPatch(quotaRoutingMode),
          ...(shouldUpdateModelProtocols
            ? { modelProtocols: getModelProtocolsForApiFormat(selectedApiFormat, supportedModels, existingModelProtocols) }
            : {}),
          ...(codexModelProtocols ? { modelProtocols: codexModelProtocols } : {}),
          ...webSocketPreferencePatch,
        };
        if (currentRealtime && !matchingRealtime) settingsPatch.modelProtocols = withoutRealtimeModelProtocols(settingsPatch.modelProtocols ?? existingModelProtocols);

        const updateInput = {
          ...dataWithModels,
          ...(isOAuthChannel ? { type: currentRow.type } : {}),
        } as z.infer<typeof updateChannelInputSchema>;
        delete updateInput.settings;

        const finalChannelType = updateInput.type || currentRow.type;
        const keepsManagementApiKey = ['zenmux', 'zenmux_responses', 'zenmux_anthropic', 'zenmux_gemini', 'zenmux_video'].includes(
          finalChannelType
        );
        if (!keepsManagementApiKey && updateInput.credentials) {
          delete updateInput.credentials.managementApiKey;
        }

        // Send the credentials object even when empty so changing types clears
        // the saved GCP credentials that were omitted from the payload above.
        const clearedStaleGcpCredentials = currentRow.type === 'anthropic_gcp' && finalChannelType !== 'anthropic_gcp';

        const apiKey = values.credentials?.apiKey || '';
        const hasApiKey = apiKey.trim().length > 0;
        const apiKeys = values.credentials?.apiKeys || [];
        const hasApiKeys = apiKeys.length > 0 && apiKeys.some((k) => k.trim() !== '');
        const hasManagementApiKey = (values.credentials?.managementApiKey || '').trim().length > 0;
        const submittedGcp = updateInput.credentials?.gcp;
        const hasGcpCredentials = submittedGcp?.region?.trim() && submittedGcp.projectID?.trim() && submittedGcp.jsonData?.trim();
        const hasVertexApiKeys =
          values.credentials?.vertexApiKeys && values.credentials.vertexApiKeys.some((binding) => binding.apiKey.trim() !== '');
        const hasVertexServiceAccounts =
          values.credentials?.vertexServiceAccounts &&
          values.credentials.vertexServiceAccounts.some((account) => account.jsonData.trim() !== '');

        // A catalog preview can refresh the saved credentials while the form is open.
        if (
          keepSavedClaudeOAuth ||
          (!clearedStaleGcpCredentials &&
            !hasApiKey &&
            !hasApiKeys &&
            !hasManagementApiKey &&
            !hasGcpCredentials &&
            !hasVertexApiKeys &&
            !hasVertexServiceAccounts)
        ) {
          delete updateInput.credentials;
        }

        await updateChannelSettings.mutateAsync({
          id: currentRow.id,
          input: updateInput,
          patch: settingsPatch,
        });
        toast.success(t('channels.messages.updateSuccess'));
      } else {
        const proxyConfig = {
          type: proxyType as 'disabled' | 'environment' | 'url',
          ...(proxyType === ProxyType.URL && {
            url: proxyUrl,
            username: proxyUsername || undefined,
            password: proxyPassword || undefined,
          }),
        };

        const nextSettings = mergeChannelSettingsForUpdate(settingsForSubmit, {
          realtime,
          proxy: proxyConfig,
          passThroughUserAgent,
          passThroughBody,
          retryableStatusCodes,
          retryableErrorPatterns,
          maxSingleChannelRetries,

          responseTimeout,
          ...quotaRoutingModeSettingsPatch(quotaRoutingMode),
          apiKeyStrategy,
          apiKeyRoundRobinSwitchAfter:
            apiKeyStrategy === 'round_robin' || apiKeyStrategy === 'round_robin_success' ? apiKeyRoundRobinSwitchAfter : null,
          ...(selectedApiFormat === 'zenmux/video' ||
          settingsForSubmit?.modelProtocols?.some((protocol) => protocol.apiFormats.includes('zenmux/video'))
            ? {
                modelProtocols: getModelProtocolsForApiFormat(selectedApiFormat, supportedModels, settingsForSubmit?.modelProtocols),
              }
            : {}),
          ...(codexModelProtocols ? { modelProtocols: codexModelProtocols } : {}),
          ...webSocketPreferencePatch,
        });

        const createInput = {
          ...(dataWithModels as z.infer<typeof createChannelInputSchema>),
          settings: nextSettings,
        } as z.infer<typeof createChannelInputSchema>;
        if (currentRealtime && !matchingRealtime && createInput.settings) createInput.settings.modelProtocols = withoutRealtimeModelProtocols(createInput.settings.modelProtocols);

        if (isDuplicate && duplicateFromRow) {
          await duplicateChannel.mutateAsync({
            sourceID: duplicateFromRow.id,
            input: createInput,
          });
        } else {
          await createChannel.mutateAsync(createInput);
        }

        // Auto-save proxy preset (preserve existing name if available)
        if (hasSystemScope('write_settings') && proxyType === ProxyType.URL && proxyUrl) {
          const existingPreset = proxyPresets.find((p) => p.url === proxyUrl);
          saveProxyPreset.mutate({
            name: existingPreset?.name,
            url: proxyUrl,
            username: proxyUsername || undefined,
            password: proxyPassword || undefined,
          });
        }
      }

      form.reset();
      setSupportedModels([]);
      setManualModels([]);
      onOpenChange(false);
    } catch (_error) {
      void _error;
    }
  };

  const addModel = () => {
    if (newModel.trim() && !supportedModels.includes(newModel.trim())) {
      setSupportedModels([...supportedModels, newModel.trim()]);
      setManualModels([...manualModels, newModel.trim()]);
      setNewModel('');
    }
  };

  const batchAddModels = useCallback(() => {
    const raw = newModel.trim();
    if (!raw) return;

    const models = raw
      .split(/[,，]+/)
      .map((m) => m.trim())
      .filter((m) => m.length > 0);

    if (models.length === 0) {
      setNewModel('');
      return;
    }

    setSupportedModels((prev) => {
      const combinedModels = new Set([...prev, ...models]);
      if (combinedModels.size === prev.length) return prev;
      return [...combinedModels];
    });
    setManualModels((prev) => {
      // Only add models that are NOT already in supportedModels
      const newModels = models.filter((m) => !supportedModels.includes(m));
      const combinedModels = new Set([...prev, ...newModels]);
      if (combinedModels.size === prev.length) return prev;
      return [...combinedModels];
    });
    setNewModel('');
  }, [newModel, supportedModels]);

  const removeModel = (model: string) => {
    setSupportedModels(supportedModels.filter((m) => m !== model));
    setManualModels(manualModels.filter((m) => m !== model));
  };

  const isModelManual = (model: string): boolean => {
    return manualModels.includes(model);
  };

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      addModel();
    }
  };

  const toggleDefaultModel = (model: string) => {
    setSelectedDefaultModels((prev) => (prev.includes(model) ? prev.filter((m) => m !== model) : [...prev, model]));
  };

  const addSelectedDefaultModels = () => {
    const newModels = activeDefaultSelection.filter((model) => !supportedModels.includes(model));
    if (newModels.length > 0) {
      setSupportedModels((prev) => [...prev, ...newModels]);
      setSelectedDefaultModels([]);
    }
  };

  const handleClearAllSupportedModels = () => {
    setSupportedModels([]);
    setManualModels([]);
  };

  const handleFetchModels = useCallback(async () => {
    const channelType = form.getValues('type');
    const baseURL = getModelFetchBaseURL(selectedApiFormat, form.getValues('baseURL'), realtimeHost);
    const apiKeys = form.getValues('credentials.apiKeys');
    const oauthApiKey = form.getValues('credentials.apiKey');
    const vertexApiKeys = channelType === 'gemini_vertex' ? form.getValues('credentials.vertexApiKeys') : undefined;
    const selectedVertexCredential = vertexApiKeys?.find(
      (credential) => credential.apiKey.trim().length > 0 && credential.projectID.trim().length > 0 && credential.region.trim().length > 0
    );

    if (!channelType || !baseURL) {
      return;
    }

    if (!isEdit && proxyType === ProxyType.URL && !proxyUrl.trim()) {
      toast.error(t('channels.dialogs.proxy.fields.url.required'));
      return;
    }

    const generation = ++catalogGeneration.current;
    try {
      // For OAuth-based providers (like Copilot), prefer oauthApiKey first
      let firstApiKey = '';
      if (channelType === 'gemini_vertex') {
        firstApiKey = selectedVertexCredential?.apiKey.trim() || '';
      } else {
        firstApiKey = getFetchModelsApiKey({
          type: channelType,
          authMode,
          oauthApiKey,
          apiKeys,
        });
      }

      const claudeOAuth = channelType === 'claudecode' && authMode === 'official';
      const sameSavedClaudeOAuth = claudeOAuth && keepSavedClaudeOAuth && baseURL === currentRow?.baseURL;
      // A blank draft in official mode must not borrow the stored third-party key.
      const includeChannelID = isEdit && (!claudeOAuth || sameSavedClaudeOAuth || !!firstApiKey);
      const result = await fetchModels.mutateAsync({
        channelType,
        baseURL,
        apiKey: sameSavedClaudeOAuth ? undefined : firstApiKey || undefined,
        proxy: buildFetchModelsProxy({ isEdit, proxyType, proxyConfig }),
        projectID: selectedVertexCredential?.projectID.trim() || undefined,
        region: selectedVertexCredential?.region.trim() || undefined,
        channelID: includeChannelID ? currentRow?.id : undefined,
      });

      if (generation !== catalogGeneration.current) return;
      if (result.error) {
        toast.error(result.error);
        return;
      }

      setModelCatalog(
        channelType === 'codex' || (channelType === 'claudecode' && (claudeOAuth || result.fallback))
          ? {
              provider: channelType,
              version: result.codexCatalogVersion,
              fallback: result.fallback,
              skippedReason: result.codexCatalogSkippedReason,
              fallbackReason: result.fallbackReason,
            }
          : undefined
      );

      const models = result.models.map((m) => m.id);
      const nextFetchedModelPrices: Record<string, ModelPrice> = {};
      for (const model of result.models) {
        if (model.pricing) {
          nextFetchedModelPrices[model.id] = model.pricing;
        }
      }
      // Reflect the fetch result even when empty: a successful empty response must clear
      // the previous fetch's models/prices instead of leaving stale data in the open panel.
      setFetchedModels(models);
      setFetchedModelPrices(nextFetchedModelPrices);
      setUseFetchedModels(true);
      setShowFetchedModelsPanel(true);
      setShowSupportedModelsPanel(false);
      setShowApiKeysPanel(false);
      setSelectedFetchedModels([]);
      setFetchedModelsSearch('');
      setShowNotAddedModelsOnly(false);
      setApplyPatternFilter(false);
    } catch (_error) {
      // Error is already handled by the mutation
    }
  }, [fetchModels, form, isEdit, currentRow, authMode, selectedApiFormat, realtimeHost, keepSavedClaudeOAuth, proxyConfig, proxyType, proxyUrl]);

  const handleSyncNow = useCallback(async () => {
    if (!currentRow) return [];
    if (patternError) {
      toast.error(patternError);
      return [];
    }

    const channelId = currentRow.id;
    const formPattern = form.getValues('autoSyncModelPattern') || '';
    const result = await syncChannelModels.mutateAsync({
      channelID: channelId,
      channelType: currentRow.type,
      pattern: formPattern.trim() ? formPattern : undefined,
    });
    if (result.fallback) return [];

    // Sync is authoritative for both lists; refreshing only supportedModels
    // leaves manualModels stale and makes the header count drift from the badges.
    setSupportedModels(result.supportedModels || []);
    setManualModels(result.manualModels || []);
    return result.supportedModels || [];
  }, [currentRow, form, patternError, syncChannelModels]);

  const canFetchModels = () => {
    const baseURL = getModelFetchBaseURL(selectedApiFormat, form.watch('baseURL'), realtimeHost);
    const apiKeys = form.watch('credentials.apiKeys');
    const hasApiKey = apiKeys?.some((key) => key.trim().length > 0);
    const vertexApiKeys = form.watch('credentials.vertexApiKeys');
    const vertexServiceAccounts = form.watch('credentials.vertexServiceAccounts');
    const hasVertexCredential =
      (vertexApiKeys?.some((credential) => (credential.apiKey?.trim().length ?? 0) > 0) ?? false) ||
      (vertexServiceAccounts?.some((account) => (account.jsonData?.trim().length ?? 0) > 0) ?? false);

    if (isClaudeCodeType) {
      return !!baseURL && (authMode === 'official' || !!claudeCredential);
    }

    if (isCodexType || isAntigravityType || isClineType || isXAISubscriptionType) {
      return !!baseURL;
    }

    if (isCopilotType) {
      const oauthApiKey = form.watch('credentials.apiKey');
      const hasOAuthToken = !!parseOauthToken(oauthApiKey || '');
      return !!baseURL && hasOAuthToken;
    }

    if (isEdit) {
      return !!baseURL;
    }

    return !!baseURL && (isGeminiVertex ? hasVertexCredential : hasApiKey);
  };
  // Memoize quick models to avoid re-evaluating on every render
  const currentType = form.watch('type');
  const quickModels = useMemo(() => {
    const realtimeModels = getRealtimeQuickModels(selectedApiFormat);
    if (realtimeModels) return realtimeModels;
    if (useFetchedModels || !currentType) return [];
    return getDefaultModels(currentType);
  }, [currentType, selectedApiFormat, useFetchedModels]);
  const activeDefaultSelection = selectedDefaultModels.filter((model) => quickModels.includes(model));

  // Filter suggestions only; the complete fetched list still drives sync and deprecation checks.
  const filteredFetchedModels = useMemo(() => {
    let models = fetchedModels.filter(isSuggestedModel);
    if (showNotAddedModelsOnly) {
      models = models.filter((model) => !supportedModels.includes(model));
    }
    if (applyPatternFilter && watchedAutoSyncPattern && !patternError) {
      models = models.filter((model) => matchesModelPattern(model, watchedAutoSyncPattern));
    }
    if (debouncedFetchedModelsSearch.trim()) {
      const search = debouncedFetchedModelsSearch.toLowerCase();
      models = models.filter((model) => model.toLowerCase().includes(search));
    }
    return models;
  }, [
    fetchedModels,
    debouncedFetchedModelsSearch,
    showNotAddedModelsOnly,
    supportedModels,
    applyPatternFilter,
    watchedAutoSyncPattern,
    patternError,
  ]);

  // Toggle selection for fetched model
  const toggleFetchedModelSelection = useCallback((model: string) => {
    setSelectedFetchedModels((prev) => (prev.includes(model) ? prev.filter((m) => m !== model) : [...prev, model]));
  }, []);

  // Select all filtered models
  const selectAllFilteredModels = useCallback(() => {
    setSelectedFetchedModels(
      modelCatalog?.fallback ? filteredFetchedModels.filter((model) => !supportedModels.includes(model)) : filteredFetchedModels
    );
  }, [modelCatalog, filteredFetchedModels, supportedModels]);

  // Deselect all
  const deselectAllFetchedModels = useCallback(() => {
    setSelectedFetchedModels([]);
  }, []);

  // Add or remove selected fetched models to supported models
  const addSelectedFetchedModels = useCallback(() => {
    const modelsToRemove: string[] = [];

    setSupportedModels((prev) => {
      const modelsToAdd: string[] = [];

      selectedFetchedModels.forEach((model) => {
        if (prev.includes(model)) {
          if (!modelCatalog?.fallback) modelsToRemove.push(model);
        } else {
          modelsToAdd.push(model);
        }
      });

      const afterRemoval = prev.filter((m) => !modelsToRemove.includes(m));
      return [...afterRemoval, ...modelsToAdd];
    });

    // Remove toggled-off models from manualModels
    if (modelsToRemove.length > 0) {
      setManualModels((prev) => prev.filter((m) => !modelsToRemove.includes(m)));
    }

    setSelectedFetchedModels([]);
  }, [modelCatalog, selectedFetchedModels]);

  // Close panel handler
  const closeFetchedModelsPanel = useCallback(() => {
    setShowFetchedModelsPanel(false);
    setSelectedFetchedModels([]);
    setFetchedModelsSearch('');
    setShowNotAddedModelsOnly(false);
    setApplyPatternFilter(false);
  }, []);

  // Close supported models panel handler
  const closeSupportedModelsPanel = useCallback(() => {
    setShowSupportedModelsPanel(false);
  }, []);

  const closeApiKeysPanel = useCallback(() => {
    setShowApiKeysPanel(false);
    setApiKeysSearch('');
    setSelectedKeysToRemove(new Set());
    setConfirmRemoveSelectedOpen(false);
    setConfirmRemoveKey(null);
    setConfirmDisableKey(null);
  }, []);

  const removeApiKeys = useCallback(
    (keysToRemove: string[]) => {
      const currentKeys = form.getValues('credentials.apiKeys') || [];
      const keysToRemoveSet = new Set(keysToRemove.map((key) => key.trim()));
      const validNextKeys = currentKeys.map((key) => key.trim()).filter((key) => key.length > 0 && !keysToRemoveSet.has(key));
      if (validNextKeys.length === 0) {
        toast.error(t('channels.dialogs.fields.apiKey.mustKeepOne'));
        setConfirmRemoveSelectedOpen(false);
        setConfirmRemoveKey(null);
        return;
      }
      form.setValue('credentials.apiKeys', validNextKeys, { shouldDirty: true, shouldTouch: true });
      setSelectedKeysToRemove(new Set());
      setConfirmRemoveSelectedOpen(false);
      setConfirmRemoveKey(null);
    },
    [form, t]
  );

  // Remove deprecated models (models in supportedModels but not in fetchedModels and not manual)
  const removeDeprecatedModels = useCallback(() => {
    if (modelCatalog?.fallback) return;
    const fetchedModelsSet = new Set(fetchedModels);
    const manualModelsSet = new Set(manualModels);
    // Deprecated = not fetched AND not manual
    const deprecatedModels = supportedModels.filter((model) => !fetchedModelsSet.has(model) && !manualModelsSet.has(model));
    // Keep fetched models and manual models in supportedModels
    setSupportedModels((prev) => prev.filter((model) => fetchedModelsSet.has(model) || manualModelsSet.has(model)));
    // Remove deprecated models from manualModels (should be none, but for consistency)
    setManualModels((prev) => prev.filter((model) => !deprecatedModels.includes(model)));
  }, [modelCatalog, fetchedModels, supportedModels, manualModels]);

  // Count of deprecated models
  const deprecatedModelsCount = useMemo(() => {
    const fetchedModelsSet = new Set(fetchedModels);
    const manualModelsSet = new Set(manualModels);
    // Count only models that are neither fetched nor manual
    return supportedModels.filter((model) => !fetchedModelsSet.has(model) && !manualModelsSet.has(model)).length;
  }, [supportedModels, fetchedModels, manualModels]);

  // Models to display (limited to MAX_MODELS_DISPLAY unless expanded)
  const displayedSupportedModels = useMemo(() => {
    if (supportedModels.length <= MAX_MODELS_DISPLAY) {
      return supportedModels;
    }
    return supportedModels.slice(0, MAX_MODELS_DISPLAY);
  }, [supportedModels]);

  const modelGroups = useMemo(
    () => groupChannelModelEntries(supportedModels, modelPreview.data ?? []),
    [supportedModels, modelPreview.data]
  );

  // Searching an alias retains its upstream model and all sibling aliases.
  const filteredSupportedModels = useMemo(() => {
    return filterChannelModelGroups(modelGroups, debouncedSupportedModelsSearch);
  }, [modelGroups, debouncedSupportedModelsSearch]);

  // Virtual scrolling for fetched models
  const fetchedModelsVirtualizer = useVirtualizer({
    count: filteredFetchedModels.length,
    getScrollElement: () => fetchedModelsParentRef.current,
    estimateSize: () => 56,
    overscan: 5,
  });

  // Virtual scrolling for supported models
  const supportedModelsVirtualizer = useVirtualizer({
    count: filteredSupportedModels.length,
    getScrollElement: () => supportedModelsParentRef.current,
    estimateSize: () => 80,
    getItemKey: (index) => filteredSupportedModels[index].model,
    overscan: 5,
  });

  // Restores every edit to the saved row; used when closing and when switching
  // to alias settings after the user agreed to discard unsaved changes.
  const resetDialogState = () => {
    form.reset();
    setAuthMode(getSavedAuthMode(initialRow) ?? 'official');
    setNewModel('');
    setSupportedModels(initialRow?.supportedModels || []);
    setManualModels(initialRow?.manualModels || []);
    setSelectedDefaultModels([]);
    resetFetchedCatalog();
    // Reset expandable panel states
    setShowSupportedModelsPanel(false);
    setShowApiKeysPanel(false);
    setFetchedModelsSearch('');
    setSupportedModelsSearch('');
    setShowNotAddedModelsOnly(false);
    setApplyPatternFilter(false);
    setSupportedModelsExpanded(false);
    setApiKeysSearch('');
    setSelectedKeysToRemove(new Set());
    setConfirmRemoveSelectedOpen(false);
    setConfirmRemoveKey(null);
    setConfirmDisableKey(null);
    setShowApiKey(false);
    // Reset proxy state
    if (initialRow?.settings?.proxy?.type) {
      setProxyType(initialRow.settings.proxy.type as ProxyType);
    } else {
      setProxyType(ProxyType.ENVIRONMENT);
    }
    setProxyUrl(initialRow?.settings?.proxy?.url || '');
    setProxyUsername(initialRow?.settings?.proxy?.username || '');
    setProxyPassword(initialRow?.settings?.proxy?.password || '');
    setRealtimeHost(initialRow?.settings?.realtime?.baseURL || undefined);
    setRealtimeTimeout(getRealtimeHandshakeTimeoutInputValue(initialRow?.settings?.realtime?.handshakeTimeoutMs));
    setRealtimeClientEventsPerSecond(getRealtimeClientEventsPerSecondInputValue(initialRow?.settings?.realtime?.clientEventsPerSecond));
    setPassThroughUserAgent(initialRow?.settings?.passThroughUserAgent ?? null);
    setPassThroughBody(initialRow?.settings?.passThroughBody ?? null);
    setPreferResponsesWebSocket(undefined);
    setQuotaRoutingMode(recallQuotaRoutingMode(initialRow?.settings));
    setRetryableStatusCodesText(formatRetryableStatusCodes(initialRow?.settings?.retryableStatusCodes));
    setRetryableErrorPatternsText(formatRetryableErrorPatterns(initialRow?.settings?.retryableErrorPatterns));
    setMaxSingleChannelRetriesText(formatMaxSingleChannelRetries(initialRow?.settings?.maxSingleChannelRetries));
    setApiKeyStrategy(initialRow?.settings?.apiKeyStrategy ?? 'sticky');
    setApiKeyRoundRobinSwitchAfter(initialRow?.settings?.apiKeyRoundRobinSwitchAfter ?? 1);

    setResponseTimeoutMode(initialRow?.settings?.responseTimeout?.mode === 'CUSTOM' ? 'CUSTOM' : 'INHERIT');
    setStreamFirstEventTimeoutText(formatResponseTimeoutSeconds(initialRow?.settings?.responseTimeout?.streamFirstEventTimeoutSeconds));
    setNonStreamResponseTimeoutText(formatResponseTimeoutSeconds(initialRow?.settings?.responseTimeout?.nonStreamResponseTimeoutSeconds));
    // Reset provider and API format state
    if (initialRow) {
      setSelectedProvider(getProviderFromChannelType(initialRow.type) || 'openai');
      setSelectedApiFormat(
        getInitialApiFormatForChannel(
          initialRow.type,
          CHANNEL_CONFIGS[initialRow.type as ChannelType]?.apiFormat || OPENAI_CHAT_COMPLETIONS,
          initialRow.settings?.modelProtocols,
          initialRow.settings?.realtime
        )
      );
      setResponsesTransport(getResponsesTransportFromChannel(initialRow));
      setUseGeminiVertex(initialRow.type === 'gemini_vertex');
      setUseAnthropicAws(initialRow.type === 'anthropic_aws');
      setUseAnthropicGcp(initialRow.type === 'anthropic_gcp');
      setUseKimiCoding(initialRow.type === 'moonshot_coding');
    } else {
      setSelectedProvider('openai');
      setSelectedApiFormat(OPENAI_CHAT_COMPLETIONS);
      setResponsesTransport('http');
      setUseGeminiVertex(false);
      setUseAnthropicAws(false);
      setUseAnthropicGcp(false);
      setUseKimiCoding(false);
    }
  };

  // A controlled open change does not run the Dialog close handler, so discard
  // edits explicitly before switching to alias settings.
  const openModelMapping = () => {
    resetDialogState();
    onOpenModelMapping?.();
  };

  return (
    <>
      <Dialog
        open={open}
        onOpenChange={(state) => {
          if (!state) resetDialogState();
          onOpenChange(state);
        }}
      >
        <DialogContent
          className={`flex max-h-[90vh] flex-col overflow-hidden transition-all duration-300 ${showFetchedModelsPanel || showSupportedModelsPanel || showApiKeysPanel ? 'sm:max-w-6xl' : 'sm:max-w-4xl'}`}
        >
          <DialogHeader className='flex-shrink-0 text-left'>
            <DialogTitle>{isEdit ? t('channels.dialogs.edit.title') : t('channels.dialogs.create.title')}</DialogTitle>
            <DialogDescription>
              {isEdit ? t('channels.dialogs.edit.description') : t('channels.dialogs.create.description')}
            </DialogDescription>
          </DialogHeader>
          <div className='flex min-h-0 flex-1 overflow-hidden md:gap-4'>
            {/* Main Form Section */}
            <div
              className={`flex min-h-0 flex-1 flex-col overflow-hidden py-1 transition-all duration-300 ${showFetchedModelsPanel || showSupportedModelsPanel || showApiKeysPanel ? 'pr-2' : 'pr-0'}`}
            >
              <Form {...form}>
                <form id='channel-form' noValidate onSubmit={form.handleSubmit(onSubmit)} className='flex min-h-0 flex-1 flex-col space-y-6 p-0.5'>
                  {/* Provider Selection - Left Side */}
                  <div className='flex min-h-0 flex-1 flex-col gap-4 overflow-hidden md:flex-row md:gap-6'>
                    <div className='flex max-h-48 min-h-0 w-full flex-shrink-0 flex-col md:max-h-none md:w-60'>
                      <FormItem className='flex min-h-0 flex-1 flex-col space-y-2'>
                        <FormLabel className='text-base font-semibold'>{t('channels.dialogs.fields.provider.label')}</FormLabel>
                        <div
                          ref={setProviderListRef}
                          className={`flex-1 overflow-x-auto overflow-y-hidden pb-2 md:overflow-x-hidden md:overflow-y-auto md:pr-2 md:pb-0 ${isOAuthChannel ? 'cursor-not-allowed opacity-60' : ''}`}
                        >
                          <RadioGroup
                            value={selectedProvider}
                            onValueChange={handleProviderChange}
                            disabled={!!isOAuthChannel}
                            className='flex flex-row gap-2 md:flex-col md:space-y-2'
                          >
                            {availableProviders.map((provider) => {
                              const Icon = provider.icon;
                              const isSelected = provider.key === selectedProvider;
                              const isProviderDisabled =
                                isOAuthChannel || (isEdit && !isOAuthChannel && alwaysOAuthProviderKeys.includes(provider.key));
                              return (
                                <div
                                  key={provider.key}
                                  ref={(el) => {
                                    providerRefs.current[provider.key] = el;
                                  }}
                                  className={`flex shrink-0 items-center space-x-3 rounded-lg border p-3 transition-colors md:w-full ${
                                    isProviderDisabled
                                      ? isSelected
                                        ? 'border-primary bg-muted/80 cursor-not-allowed shadow-sm'
                                        : 'cursor-not-allowed opacity-60'
                                      : (isSelected ? 'border-primary bg-accent/40 shadow-sm' : '') + ' hover:bg-accent/50'
                                  }`}
                                >
                                  <RadioGroupItem
                                    value={provider.key}
                                    id={`provider-${provider.key}`}
                                    disabled={!!isProviderDisabled}
                                    data-testid={`provider-${provider.key}`}
                                  />
                                  {Icon && <Icon size={20} className='flex-shrink-0' />}
                                  <FormLabel
                                    htmlFor={`provider-${provider.key}`}
                                    className='flex-1 cursor-pointer font-normal whitespace-nowrap'
                                  >
                                    {provider.label}
                                  </FormLabel>
                                </div>
                              );
                            })}
                          </RadioGroup>
                        </div>
                      </FormItem>
                      {/* Hidden field to keep form type in sync */}
                      <FormField control={form.control} name='type' render={() => <input type='hidden' />} />
                    </div>

                    {/* Right Side - Form Fields */}
                    <div className='min-w-0 flex-1 space-y-6 overflow-y-auto md:pr-4 [&_[role=combobox]]:min-w-0 [&_[role=combobox]]:max-w-full [&_[data-slot=select-value]]:min-w-0'>
                      {selectedProvider !== 'jina' &&
                        selectedProvider !== 'codex' &&
                        selectedProvider !== 'claudecode' &&
                        selectedProvider !== 'typesafe' && (
                          <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                            <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                              {t('channels.dialogs.fields.apiFormat.label')}
                            </FormLabel>
                            <div className='max-w-64 space-y-1 md:col-span-6 md:max-w-none'>
                              <SelectDropdown
                                key={selectedProvider}
                                defaultValue={selectedApiFormatOption}
                                onValueChange={(value) => handleApiFormatChange(value as ApiFormatOption)}
                                disabled={!!isOAuthChannel}
                                placeholder={t('channels.dialogs.fields.apiFormat.placeholder')}
                                data-testid='api-format-select'
                                isControlled={true}
                                items={availableApiFormatOptions.map((format) => ({
                                  value: format,
                                  label: getApiFormatOptionLabel(format),
                                }))}
                              />
                              {selectedApiFormat === 'gemini/contents' && (
                                <div className='mt-3'>
                                  <label
                                    className={`flex items-center gap-2 text-sm ${isOAuthChannel ? 'cursor-not-allowed opacity-60' : 'cursor-pointer'}`}
                                  >
                                    <Checkbox
                                      checked={useGeminiVertex}
                                      onCheckedChange={(checked) => handleGeminiVertexChange(checked === true)}
                                      disabled={!!isOAuthChannel}
                                    />
                                    <span>{t('channels.dialogs.fields.apiFormat.geminiVertex.label')}</span>
                                  </label>
                                </div>
                              )}
                              {selectedApiFormat === 'anthropic/messages' && selectedProvider === 'anthropic' && (
                                <div className='mt-3 space-y-2'>
                                  <label
                                    className={`flex items-center gap-2 text-sm ${isOAuthChannel ? 'cursor-not-allowed opacity-60' : 'cursor-pointer'}`}
                                  >
                                    <Checkbox
                                      checked={useAnthropicAws}
                                      onCheckedChange={(checked) => handleAnthropicAwsChange(checked === true)}
                                      disabled={!!isOAuthChannel}
                                    />
                                    <span>{t('channels.dialogs.fields.apiFormat.anthropicAWS.label')}</span>
                                  </label>
                                  <label
                                    className={`flex items-center gap-2 text-sm ${isOAuthChannel ? 'cursor-not-allowed opacity-60' : 'cursor-pointer'}`}
                                  >
                                    <Checkbox
                                      checked={useAnthropicGcp}
                                      onCheckedChange={(checked) => handleAnthropicGcpChange(checked === true)}
                                      disabled={!!isOAuthChannel}
                                    />
                                    <span>{t('channels.dialogs.fields.apiFormat.anthropicGCP.label')}</span>
                                  </label>
                                </div>
                              )}
                              {selectedApiFormat === 'anthropic/messages' && selectedProvider === 'moonshot' && (
                                <div className='mt-3 space-y-2'>
                                  <label
                                    className={`flex items-center gap-2 text-sm ${isOAuthChannel ? 'cursor-not-allowed opacity-60' : 'cursor-pointer'}`}
                                  >
                                    <Checkbox
                                      checked={useKimiCoding}
                                      onCheckedChange={(checked) => handleKimiCodingChange(checked === true)}
                                      disabled={!!isOAuthChannel}
                                    />
                                    <span>{t('channels.dialogs.fields.apiFormat.kimiCoding.label')}</span>
                                  </label>
                                </div>
                              )}
                            </div>
                          </FormItem>
                        )}
                      {selectedProvider === 'codex' && (
                        <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                          <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                            {t('channels.dialogs.fields.apiFormat.label')}
                          </FormLabel>
                          <div className='space-y-1 md:col-span-6'>
                            <div className='flex min-h-9 items-center justify-between gap-4'>
                              <span className='text-sm'>{getApiFormatLabel(OPENAI_RESPONSES)}</span>
                              <label className='flex cursor-pointer items-center gap-2 text-sm'>
                                <Checkbox
                                  checked={codexResponsesWebSocket}
                                  onCheckedChange={(checked) => setCodexResponsesWebSocket(checked === true)}
                                  data-testid='codex-responses-websocket-checkbox'
                                />
                                <span>{t('channels.dialogs.fields.apiFormat.codexWebSocket.label')}</span>
                              </label>
                            </div>
                            {codexResponsesWebSocketURL && (
                              <p className='text-muted-foreground text-xs break-all' data-testid='codex-responses-websocket-url'>
                                {t('channels.dialogs.fields.apiFormat.codexWebSocket.derivedURL', { url: codexResponsesWebSocketURL })}
                              </p>
                            )}
                            {codexResponsesWebSocket && (
                              <label className='flex cursor-pointer items-center justify-between gap-4 py-2'>
                                <span className='space-y-1'>
                                  <span className='block text-sm font-medium'>{t('channels.endpoints.preferResponsesWebSocket.label')}</span>
                                  <span className='text-muted-foreground block text-xs'>
                                    {t('channels.endpoints.preferResponsesWebSocket.description')}
                                  </span>
                                </span>
                                <Switch
                                  checked={preferResponsesWebSocket ?? initialRow?.settings?.preferResponsesWebSocket ?? false}
                                  onCheckedChange={setPreferResponsesWebSocket}
                                  data-testid='codex-prefer-responses-websocket'
                                />
                              </label>
                            )}
                            {codexResponsesWebSocket &&
                              (initialCodexResponses.webSocketOnly || hasCodexResponsesWebSocketOverrideReplacement(initialRow)) && (
                                <p
                                  className='text-xs text-amber-600 dark:text-amber-400'
                                  data-testid='codex-responses-websocket-upgrade-note'
                                >
                                  {t(
                                    initialCodexResponses.webSocketOnly
                                      ? 'channels.dialogs.fields.apiFormat.codexWebSocket.legacyUpgrade'
                                      : 'channels.dialogs.fields.apiFormat.codexWebSocket.overrideReplacement'
                                  )}
                                </p>
                              )}
                          </div>
                        </FormItem>
                      )}

                      {selectedProvider === 'claudecode' && (
                        <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                          <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                            {t('channels.dialogs.fields.apiFormat.label')}
                          </FormLabel>
                          <div className='space-y-1 md:col-span-6'>
                            <div className='text-sm'>{getApiFormatLabel(ANTHROPIC_MESSAGES)}</div>
                            <p className='text-muted-foreground mt-1 text-xs'>{t('channels.dialogs.fields.apiFormat.editDisabled')}</p>
                          </div>
                        </FormItem>
                      )}

                      {selectedProvider === 'antigravity' && (
                        <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                          <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                            {t('channels.dialogs.fields.apiFormat.label')}
                          </FormLabel>
                          <div className='space-y-1 md:col-span-6'>
                            <div className='text-sm'>{getApiFormatLabel(GEMINI_CONTENTS)}</div>
                            <p className='text-muted-foreground mt-1 text-xs'>{t('channels.dialogs.fields.apiFormat.editDisabled')}</p>

                            <div className='mt-3 space-y-2'>
                              <div className='rounded-md border p-3'>
                                <div className='flex flex-wrap items-center gap-2'>
                                  <Button
                                    type='button'
                                    variant='secondary'
                                    onClick={() => antigravityOAuth.start()}
                                    disabled={antigravityOAuth.isStarting}
                                  >
                                    {antigravityOAuth.isStarting
                                      ? t('channels.dialogs.antigravity.buttons.starting')
                                      : t('channels.dialogs.antigravity.buttons.startOAuth')}
                                  </Button>
                                  {antigravityOAuth.authUrl && (
                                    <Button
                                      type='button'
                                      variant='ghost'
                                      onClick={() => window.open(antigravityOAuth.authUrl || '', '_blank', 'noopener,noreferrer')}
                                    >
                                      {t('channels.dialogs.antigravity.buttons.openOAuthLink')}
                                    </Button>
                                  )}
                                </div>

                                {antigravityOAuth.authUrl && (
                                  <div className='mt-3 space-y-2'>
                                    <FormLabel className='text-sm font-medium'>
                                      {t('channels.dialogs.antigravity.labels.authorizationUrl')}
                                    </FormLabel>
                                    <Textarea
                                      value={antigravityOAuth.authUrl}
                                      readOnly
                                      className='min-h-[60px] resize-none font-mono text-xs'
                                      placeholder={t('channels.dialogs.antigravity.placeholders.authorizationUrl')}
                                    />
                                  </div>
                                )}

                                <div className='mt-3 space-y-2'>
                                  <FormLabel className='text-sm font-medium'>
                                    {t('channels.dialogs.antigravity.labels.callbackUrl')}
                                  </FormLabel>
                                  <Textarea
                                    value={antigravityOAuth.callbackUrl}
                                    onChange={(e) => antigravityOAuth.setCallbackUrl(e.target.value)}
                                    placeholder={t('channels.dialogs.antigravity.placeholders.callbackUrl')}
                                    className='min-h-[80px] resize-y font-mono text-xs'
                                  />
                                  <Button
                                    type='button'
                                    onClick={() => antigravityOAuth.exchange()}
                                    disabled={antigravityOAuth.isExchanging || !antigravityOAuth.sessionId}
                                  >
                                    {antigravityOAuth.isExchanging
                                      ? t('channels.dialogs.antigravity.buttons.exchanging')
                                      : t('channels.dialogs.antigravity.buttons.exchangeAndFillApiKey')}
                                  </Button>
                                </div>

                                <p className='mt-2 text-xs text-amber-600 dark:text-amber-400'>{t('channels.dialogs.proxy.oauthHint')}</p>
                                <p className='text-muted-foreground mt-2 text-xs'>
                                  {t('channels.dialogs.fields.apiFormat.antigravity.description')}
                                </p>
                              </div>
                            </div>
                          </div>
                        </FormItem>
                      )}

                      {isCopilotType && (
                        <div className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                          <div className='col-span-2' />
                          <div className='space-y-4 md:col-span-6'>
                            <CopilotDeviceFlow
                              existingCredentials={form.watch('credentials.apiKey')}
                              onSuccess={(token) => {
                                // Store as OAuth JSON format expected by backend
                                const oauthCredentials = JSON.stringify({
                                  access_token: token,
                                  token_type: 'bearer',
                                });
                                form.setValue('credentials.apiKey', oauthCredentials, { shouldDirty: true, shouldValidate: true });
                              }}
                              onError={(error) => {
                                toast.error(error);
                              }}
                            />
                          </div>
                        </div>
                      )}
                      <FormField
                        control={form.control}
                        name='name'
                        render={({ field, fieldState }) => (
                          <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                            <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                              {t('channels.dialogs.fields.name.label')}
                            </FormLabel>
                            <div className='space-y-1 md:col-span-6'>
                              <Input
                                placeholder={t('channels.dialogs.fields.name.placeholder')}
                                autoComplete='off'
                                aria-invalid={!!fieldState.error}
                                data-testid='channel-name-input'
                                {...field}
                              />
                              <FormMessage />
                            </div>
                          </FormItem>
                        )}
                      />

                      {!isEdit && (
                        <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                          <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                            {t('channels.dialogs.proxy.fields.type.label')}
                          </FormLabel>
                          <div className='space-y-3 md:col-span-6'>
                            <Select value={proxyType} onValueChange={(value) => setProxyType(value as ProxyType)}>
                              <FormControl>
                                <SelectTrigger>
                                  <SelectValue placeholder={t('channels.dialogs.proxy.fields.type.placeholder')} />
                                </SelectTrigger>
                              </FormControl>
                              <SelectContent>
                                <SelectItem value={ProxyType.DISABLED}>{t('channels.dialogs.proxy.types.disabled')}</SelectItem>
                                <SelectItem value={ProxyType.ENVIRONMENT}>{t('channels.dialogs.proxy.types.environment')}</SelectItem>
                                <SelectItem value={ProxyType.URL}>{t('channels.dialogs.proxy.types.url')}</SelectItem>
                              </SelectContent>
                            </Select>

                            {proxyType === ProxyType.URL && proxyPresets.length > 0 && (
                              <div className='space-y-1'>
                                <FormLabel className='text-sm'>{t('channels.dialogs.proxy.presets.label')}</FormLabel>
                                <Select onValueChange={handleProxyPresetSelect}>
                                  <FormControl>
                                    <SelectTrigger>
                                      <SelectValue placeholder={t('channels.dialogs.proxy.presets.placeholder')} />
                                    </SelectTrigger>
                                  </FormControl>
                                  <SelectContent>
                                    {proxyPresets.map((preset) => (
                                      <SelectItem key={preset.url} value={preset.url}>
                                        {preset.name || preset.url}
                                      </SelectItem>
                                    ))}
                                  </SelectContent>
                                </Select>
                              </div>
                            )}

                            {proxyType === ProxyType.URL && (
                              <>
                                <div className='space-y-1'>
                                  <FormLabel className='text-sm'>{t('channels.dialogs.proxy.fields.url.label')}</FormLabel>
                                  <Input
                                    placeholder={t('channels.dialogs.proxy.fields.url.placeholder')}
                                    value={proxyUrl}
                                    onChange={(e) => setProxyUrl(e.target.value)}
                                  />
                                </div>

                                <div className='space-y-1'>
                                  <FormLabel className='text-sm'>{t('channels.dialogs.proxy.fields.username.label')}</FormLabel>
                                  <Input
                                    placeholder={t('channels.dialogs.proxy.fields.username.placeholder')}
                                    value={proxyUsername}
                                    onChange={(e) => setProxyUsername(e.target.value)}
                                  />
                                </div>

                                <div className='space-y-1'>
                                  <FormLabel className='text-sm'>{t('channels.dialogs.proxy.fields.password.label')}</FormLabel>
                                  <Input
                                    type='password'
                                    placeholder={t('channels.dialogs.proxy.fields.password.placeholder')}
                                    value={proxyPassword}
                                    onChange={(e) => setProxyPassword(e.target.value)}
                                  />
                                </div>
                              </>
                            )}
                          </div>
                        </FormItem>
                      )}

                      {(isCodexType || isClaudeCodeType) && (
                        <div className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                          <div className='col-span-2' />
                          <div className='space-y-4 md:col-span-6'>
                            <div className='space-y-3'>
                              <Tabs
                                value={authMode}
                                onValueChange={(value) => {
                                  const mode = value as 'official' | 'auth-json' | 'third-party';
                                  // Codex official and auth.json always use the canonical HTTPS Base URL;
                                  // returning to third-party restores the URL entered there.
                                  if (isCodexType && authMode === 'third-party') {
                                    codexThirdPartyBaseURLRef.current = form.getValues('baseURL') ?? '';
                                  }
                                  setAuthMode(mode);
                                  if (mode !== 'third-party') {
                                    const defaultURL = getDefaultBaseURL(selectedType || derivedChannelType);
                                    if (defaultURL) {
                                      form.setValue('baseURL', defaultURL);
                                    }
                                  } else if (isCodexType && codexThirdPartyBaseURLRef.current) {
                                    form.setValue('baseURL', codexThirdPartyBaseURLRef.current);
                                  }
                                }}
                              >
                                <TabsList className={`grid w-full ${isCodexType ? 'grid-cols-3' : 'grid-cols-2'}`}>
                                  <TabsTrigger value='official'>{t('channels.dialogs.authMode.official')}</TabsTrigger>
                                  {isCodexType && <TabsTrigger value='auth-json'>{t('channels.dialogs.authMode.authJson')}</TabsTrigger>}
                                  <TabsTrigger value='third-party'>{t('channels.dialogs.authMode.thirdParty')}</TabsTrigger>
                                </TabsList>
                              </Tabs>

                              {isCodexType && authMode === 'auth-json' && (
                                <div className='rounded-md border p-3'>
                                  <div className='space-y-2'>
                                    <FormLabel className='text-sm font-medium'>{t('channels.dialogs.codexAuthJson.label')}</FormLabel>
                                    <Textarea
                                      value={codexAuthJSONText}
                                      onChange={(e) => setCodexAuthJSONText(e.target.value)}
                                      placeholder={t('channels.dialogs.codexAuthJson.placeholder')}
                                      className='min-h-[160px] resize-y font-mono text-xs'
                                      data-testid='codex-auth-json-input'
                                    />
                                    <Button
                                      type='button'
                                      variant='secondary'
                                      onClick={applyCodexAuthJSON}
                                      data-testid='codex-auth-json-apply'
                                    >
                                      {t('channels.dialogs.codexAuthJson.applyButton')}
                                    </Button>
                                    <p className='text-muted-foreground text-xs'>{t('channels.dialogs.codexAuthJson.description')}</p>
                                  </div>
                                </div>
                              )}
                            </div>

                            {isCodexType && (
                              <div className='space-y-2'>
                                {authMode === 'official' &&
                                  renderOAuthSection(codexOAuth, t('channels.dialogs.fields.apiFormat.codex.description'))}
                              </div>
                            )}

                            {isClaudeCodeType && (
                              <div className='space-y-2'>
                                {authMode === 'official' &&
                                  renderOAuthSection(claudecodeOAuth, t('channels.dialogs.fields.apiFormat.claudecode.description'))}
                              </div>
                            )}
                          </div>
                        </div>
                      )}

                      {isXAISubscriptionType && (
                        <div className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                          <div className='col-span-2' />
                          <div className='space-y-4 md:col-span-6'>
                            {renderOAuthSection(xaiOAuth, t('channels.dialogs.fields.apiFormat.xaiSubscription.description'))}
                            <div className='rounded-md border p-3'>
                              <div className='space-y-2'>
                                <FormLabel htmlFor='xai-sso-token' className='text-sm font-medium'>
                                  {t('channels.dialogs.xaiSso.label')}
                                </FormLabel>
                                <Textarea
                                  id='xai-sso-token'
                                  value={xaiSSOToken}
                                  onChange={(event) => setXaiSSOToken(event.target.value)}
                                  spellCheck={false}
                                  autoComplete='off'
                                  placeholder={t('channels.dialogs.xaiSso.placeholder')}
                                  className='min-h-[96px] resize-y font-mono text-xs'
                                />
                                <Button
                                  type='button'
                                  variant='secondary'
                                  onClick={applyXAISSO}
                                  disabled={isImportingXAISSO || !xaiSSOToken.trim()}
                                >
                                  {isImportingXAISSO
                                    ? t('channels.dialogs.xaiSso.buttons.importing')
                                    : t('channels.dialogs.xaiSso.buttons.import')}
                                </Button>
                                <p className='text-muted-foreground text-xs'>{t('channels.dialogs.xaiSso.description')}</p>
                              </div>
                            </div>
                          </div>
                        </div>
                      )}

                      <FormField
                        control={form.control}
                        name='baseURL'
                        render={({ field, fieldState }) => {
                          const antigravityItems = ANTIGRAVITY_BASE_URLS.some((item) => item.value === field.value)
                            ? ANTIGRAVITY_BASE_URLS
                            : field.value
                              ? [...ANTIGRAVITY_BASE_URLS, { label: field.value, value: field.value }]
                              : ANTIGRAVITY_BASE_URLS;

                          return (
                            <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                              <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                {t('channels.dialogs.fields.baseURL.label')}
                              </FormLabel>
                              <div className='space-y-1 md:col-span-6'>
                                {selectedProvider === 'antigravity' ? (
                                  <SelectDropdown
                                    defaultValue={field.value || getDefaultBaseURL('antigravity')}
                                    onValueChange={field.onChange}
                                    items={antigravityItems}
                                    isControlled
                                    data-testid='channel-base-url-select'
                                  />
                                ) : (
                                  // Use type='url' (ignored by Bitwarden's field collector) and autoComplete='off'
                                  // so password managers do not treat Base URL as a login or password field.
                                  <Input
                                    {...field}
                                    type='url'
                                    value={isRealtimeProtocol(selectedApiFormat)
                                      ? getChannelBaseURLInputValue(selectedApiFormat, field.value, realtimeHost)
                                      : field.value ?? ''}
                                    onChange={isRealtimeProtocol(selectedApiFormat) ? (event) => setRealtimeHost(event.target.value) : field.onChange}
                                    placeholder={isRealtimeProtocol(selectedApiFormat) ? '' : baseURLPlaceholder}
                                    autoComplete='off'
                                    data-bwignore='true'
                                    data-1p-ignore='true'
                                    data-lpignore='true'
                                    data-form-type='other'
                                    aria-invalid={!isRealtimeProtocol(selectedApiFormat) && !!fieldState.error}
                                    data-testid='channel-base-url-input'
                                    disabled={
                                      (isCodexType && authMode !== 'third-party') ||
                                      (isClaudeCodeType && authMode === 'official') ||
                                      isXAISubscriptionType
                                    }
                                  />
                                )}
                                <FormMessage />
                              </div>
                            </FormItem>
                          );
                        }}
                      />

                      {selectedType === 'anthropic_gcp' && (
                        <>
                          <FormField
                            control={form.control}
                            name='credentials.gcp.region'
                            render={({ field }) => (
                              <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                                <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                  {t('channels.dialogs.fields.gcp.region.label')}
                                </FormLabel>
                                <div className='space-y-1 md:col-span-6'>
                                  <FormControl>
                                    <Input
                                      placeholder={t('channels.dialogs.fields.gcp.region.placeholder')}
                                      autoComplete='new-password'
                                      data-form-type='other'
                                      data-testid='channel-gcp-region-input'
                                      {...field}
                                    />
                                  </FormControl>
                                  <FormMessage />
                                </div>
                              </FormItem>
                            )}
                          />
                          <FormField
                            control={form.control}
                            name='credentials.gcp.projectID'
                            render={({ field }) => (
                              <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                                <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                  {t('channels.dialogs.fields.gcp.projectID.label')}
                                </FormLabel>
                                <div className='space-y-1 md:col-span-6'>
                                  <FormControl>
                                    <Input
                                      placeholder={t('channels.dialogs.fields.gcp.projectID.placeholder')}
                                      autoComplete='new-password'
                                      data-form-type='other'
                                      data-testid='channel-gcp-project-input'
                                      {...field}
                                    />
                                  </FormControl>
                                  <FormMessage />
                                </div>
                              </FormItem>
                            )}
                          />
                          <FormField
                            control={form.control}
                            name='credentials.gcp.jsonData'
                            render={({ field }) => (
                              <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                                <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                  {t('channels.dialogs.fields.gcp.jsonData.label')}
                                </FormLabel>
                                <div className='space-y-1 md:col-span-6'>
                                  <FormControl>
                                    <Textarea
                                      placeholder={t('channels.dialogs.fields.gcp.jsonData.placeholder')}
                                      className='min-h-[120px] resize-y font-mono text-sm'
                                      autoComplete='new-password'
                                      data-form-type='other'
                                      spellCheck={false}
                                      data-testid='channel-gcp-json-input'
                                      {...field}
                                      value={field.value ?? ''}
                                    />
                                  </FormControl>
                                  <FormDescription className='text-xs'>
                                    {t('channels.dialogs.fields.gcp.jsonData.description')}
                                  </FormDescription>
                                  <FormMessage />
                                </div>
                              </FormItem>
                            )}
                          />
                        </>
                      )}

                      {isGeminiVertex && (
                        <FormField
                          control={form.control}
                          name='credentials.vertexApiKeys'
                          render={({ fieldState }) => {
                            const apiKeyRows = vertexApiKeyFields.fields;
                            const watchedServiceAccounts = form.watch('credentials.vertexServiceAccounts');
                            const serviceAccountRows = vertexServiceAccountFields.fields.map((row, index) => ({
                              ...row,
                              ...watchedServiceAccounts?.[index],
                            }));
                            return (
                              <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                                <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                  {t('channels.dialogs.fields.vertexCredential.label')}
                                </FormLabel>
                                <div className='min-w-0 space-y-3 md:col-span-6'>
                                  {/* API key entries render first so the list order matches the management dialog. */}
                                  {apiKeyRows.map((_, index) => (
                                    <div
                                      className='grid gap-3 rounded-md border p-3'
                                      key={vertexApiKeyFields.fields[index]?.id ?? index}
                                    >
                                      <div className='flex items-center gap-2'>
                                        <Badge variant='secondary'>{t('channels.dialogs.fields.vertexCredential.apiKeyBadge')}</Badge>
                                      </div>
                                      <div className='grid gap-3 sm:grid-cols-[minmax(0,1fr)_11rem_auto] sm:items-end'>
                                        <FormField
                                          control={form.control}
                                          name={`credentials.vertexApiKeys.${index}.projectID`}
                                          render={({ field: rowField }) => (
                                            <FormItem className='grid gap-1.5'>
                                              <FormLabel className='text-muted-foreground text-xs font-medium'>
                                                {t('channels.dialogs.fields.vertexCredential.projectIDLabel')}
                                              </FormLabel>
                                              <FormControl>
                                                <Input
                                                  value={rowField.value}
                                                  onChange={(event) => rowField.onChange(event.target.value)}
                                                  placeholder={t('channels.dialogs.fields.vertexCredential.projectIDPlaceholder')}
                                                />
                                              </FormControl>
                                              <FormMessage />
                                            </FormItem>
                                          )}
                                        />
                                        <FormField
                                          control={form.control}
                                          name={`credentials.vertexApiKeys.${index}.region`}
                                          render={({ field: rowField }) => (
                                            <FormItem className='grid gap-1.5'>
                                              <FormLabel className='text-muted-foreground text-xs font-medium'>
                                                {t('channels.dialogs.fields.vertexCredential.regionLabel')}
                                              </FormLabel>
                                              <FormControl>
                                                <Input
                                                  value={rowField.value}
                                                  onChange={(event) => rowField.onChange(event.target.value)}
                                                  placeholder={VERTEX_DEFAULT_REGION}
                                                />
                                              </FormControl>
                                              <FormMessage />
                                            </FormItem>
                                          )}
                                        />
                                        <Button
                                          type='button'
                                          variant='ghost'
                                          size='icon'
                                          onClick={() => vertexApiKeyFields.remove(index)}
                                          aria-label={t('channels.dialogs.fields.vertexCredential.remove')}
                                        >
                                          <Trash2 className='h-4 w-4' />
                                        </Button>
                                      </div>
                                      <FormField
                                        control={form.control}
                                        name={`credentials.vertexApiKeys.${index}.apiKey`}
                                        render={({ field: rowField }) => (
                                          <FormItem className='grid gap-1.5'>
                                            <FormLabel className='text-muted-foreground text-xs font-medium'>
                                              {t('channels.dialogs.fields.vertexCredential.apiKeyLabel')}
                                            </FormLabel>
                                            <FormControl>
                                              <Input
                                                type='password'
                                                value={rowField.value}
                                                onChange={(event) => rowField.onChange(event.target.value)}
                                                placeholder={t('channels.dialogs.fields.vertexCredential.apiKeyPlaceholder')}
                                              />
                                            </FormControl>
                                            <FormMessage />
                                          </FormItem>
                                        )}
                                      />
                                    </div>
                                  ))}

                                  {/* Service account entries render second and keep the pasted JSON hidden until edited. */}
                                  {serviceAccountRows.map((row, index) => {
                                    const fieldID = vertexServiceAccountFields.fields[index]?.id ?? `service-account-${index}`;
                                    const identity = getVertexServiceAccountIdentity(row.jsonData);
                                    const isRevealed = row.jsonData.trim().length === 0 || revealedServiceAccountIds.has(fieldID);
                                    const revealJSON = () =>
                                      setRevealedServiceAccountIds((previous) => new Set(previous).add(fieldID));
                                    return (
                                      <div className='grid min-w-0 grid-cols-1 gap-3 rounded-md border p-3' key={fieldID}>
                                        <div className='flex flex-wrap items-center justify-between gap-2'>
                                          <Badge variant='secondary'>
                                            {t('channels.dialogs.fields.vertexCredential.serviceAccountBadge')}
                                          </Badge>
                                          <span className='text-muted-foreground truncate text-xs'>
                                            {identity.clientEmail ||
                                              t('channels.dialogs.fields.vertexCredential.serviceAccountMissing')}
                                          </span>
                                        </div>
                                        <div className='grid gap-3 sm:grid-cols-[minmax(0,1fr)_11rem_auto] sm:items-end'>
                                          <FormField
                                            control={form.control}
                                            name={`credentials.vertexServiceAccounts.${index}.projectID`}
                                            render={({ field: rowField }) => (
                                              <FormItem className='grid gap-1.5'>
                                                <FormLabel className='text-muted-foreground text-xs font-medium'>
                                                  {t('channels.dialogs.fields.vertexCredential.projectIDLabel')}
                                                </FormLabel>
                                                <FormControl>
                                                  <Input
                                                    value={rowField.value}
                                                    onChange={(event) => rowField.onChange(event.target.value)}
                                                    placeholder={t('channels.dialogs.fields.vertexCredential.projectIDPlaceholder')}
                                                  />
                                                </FormControl>
                                                <FormMessage />
                                              </FormItem>
                                            )}
                                          />
                                          <FormField
                                            control={form.control}
                                            name={`credentials.vertexServiceAccounts.${index}.region`}
                                            render={({ field: rowField }) => (
                                              <FormItem className='grid gap-1.5'>
                                                <FormLabel className='text-muted-foreground text-xs font-medium'>
                                                  {t('channels.dialogs.fields.vertexCredential.regionLabel')}
                                                </FormLabel>
                                                <FormControl>
                                                  <Input
                                                    value={rowField.value}
                                                    onChange={(event) => rowField.onChange(event.target.value)}
                                                    placeholder={VERTEX_DEFAULT_REGION}
                                                  />
                                                </FormControl>
                                                <FormMessage />
                                              </FormItem>
                                            )}
                                          />
                                          <Button
                                            type='button'
                                            variant='ghost'
                                            size='icon'
                                            onClick={() => vertexServiceAccountFields.remove(index)}
                                            aria-label={t('channels.dialogs.fields.vertexCredential.remove')}
                                          >
                                            <Trash2 className='h-4 w-4' />
                                          </Button>
                                        </div>
                                        <FormField
                                          control={form.control}
                                          name={`credentials.vertexServiceAccounts.${index}.jsonData`}
                                          render={({ field: rowField }) => (
                                            <FormItem className='grid min-w-0 grid-cols-1 gap-1.5'>
                                              <FormLabel className='text-muted-foreground text-xs font-medium'>
                                                {t('channels.dialogs.fields.vertexCredential.jsonLabel')}
                                              </FormLabel>
                                              {isRevealed ? (
                                                <>
                                                  <FormControl>
                                                    <Textarea
                                                      value={rowField.value}
                                                      onChange={(event) => {
                                                        revealJSON();
                                                        vertexJSONReads.current.delete(fieldID);
                                                        rowField.onChange(event.target.value);
                                                        const parsed = parseVertexServiceAccountJSON(event.target.value);
                                                        if (parsed.ok && !form.getValues(`credentials.vertexServiceAccounts.${index}.projectID`)?.trim()) {
                                                          form.setValue(`credentials.vertexServiceAccounts.${index}.projectID`, parsed.value.projectID, {
                                                            shouldDirty: true,
                                                            shouldValidate: true,
                                                          });
                                                        }
                                                      }}
                                                      onBlur={rowField.onBlur}
                                                      placeholder={t('channels.dialogs.fields.vertexCredential.jsonPlaceholder')}
                                                      rows={3}
                                                      wrap='off'
                                                      className='field-sizing-fixed min-h-0 min-w-0 max-w-full resize overflow-x-auto whitespace-pre font-mono text-xs'
                                                    />
                                                  </FormControl>
                                                  <div className='flex flex-wrap items-center gap-2'>
                                                    <Button type='button' variant='outline' size='sm' asChild>
                                                      <label className='cursor-pointer'>
                                                        <input
                                                          type='file'
                                                          accept='.json,application/json'
                                                          className='hidden'
                                                          onChange={(event) => {
                                                            const input = event.currentTarget;
                                                            const file = event.target.files?.[0];
                                                            event.target.value = '';
                                                            if (!file) return;
                                                            const readID = Symbol();
                                                            vertexJSONReads.current.set(fieldID, readID);
                                                            void file.text().then((text) => {
                                                              const currentIndex = vertexServiceAccountRowsRef.current.findIndex((field) => field.id === fieldID);
                                                              if (!input.isConnected || currentIndex < 0 || vertexJSONReads.current.get(fieldID) !== readID) return;
                                                              const parsed = parseVertexServiceAccountJSON(text);
                                                              if (!parsed.ok) {
                                                                toast.error(vertexServiceAccountParseErrorMessage(parsed.error));
                                                              }
                                                              form.setValue(`credentials.vertexServiceAccounts.${currentIndex}.jsonData`, text, {
                                                                shouldDirty: true,
                                                                shouldValidate: true,
                                                              });
                                                              if (parsed.ok && !form.getValues(`credentials.vertexServiceAccounts.${currentIndex}.projectID`)?.trim()) {
                                                                form.setValue(`credentials.vertexServiceAccounts.${currentIndex}.projectID`, parsed.value.projectID, {
                                                                  shouldDirty: true,
                                                                  shouldValidate: true,
                                                                });
                                                              }
                                                              revealJSON();
                                                            }).catch(() => {
                                                              if (input.isConnected && vertexJSONReads.current.get(fieldID) === readID) {
                                                                toast.error(t('channels.dialogs.fields.vertexCredential.readFileError'));
                                                              }
                                                            });
                                                          }}
                                                        />
                                                        <Upload className='mr-2 h-4 w-4' />
                                                        {t('channels.dialogs.fields.vertexCredential.loadFile')}
                                                      </label>
                                                    </Button>
                                                    {row.jsonData.trim().length > 0 && (
                                                      <Button
                                                        type='button'
                                                        variant='ghost'
                                                        size='sm'
                                                        onClick={() =>
                                                          setRevealedServiceAccountIds((previous) => {
                                                            const next = new Set(previous);
                                                            next.delete(fieldID);
                                                            return next;
                                                          })
                                                        }
                                                      >
                                                        {t('channels.dialogs.fields.vertexCredential.hideJSON')}
                                                      </Button>
                                                    )}
                                                  </div>
                                                </>
                                              ) : (
                                                <div className='flex flex-wrap items-center gap-2'>
                                                  <span className='text-muted-foreground text-xs'>
                                                    {t('channels.dialogs.fields.vertexCredential.jsonHidden')}
                                                  </span>
                                                  <Button type='button' variant='outline' size='sm' onClick={revealJSON}>
                                                    {t('channels.dialogs.fields.vertexCredential.editJSON')}
                                                  </Button>
                                                </div>
                                              )}
                                              <FormMessage />
                                            </FormItem>
                                          )}
                                        />
                                      </div>
                                    );
                                  })}

                                  <div className='flex flex-wrap gap-2'>
                                    <Button
                                      type='button'
                                      variant='secondary'
                                      onClick={() => vertexApiKeyFields.append(emptyVertexAPIKey())}
                                    >
                                      <Plus className='mr-2 h-4 w-4' />
                                      {t('channels.dialogs.fields.vertexCredential.addApiKey')}
                                    </Button>
                                    <Button
                                      type='button'
                                      variant='secondary'
                                      onClick={() => {
                                        vertexServiceAccountFields.append(emptyVertexServiceAccount());
                                        void form.trigger('credentials.vertexServiceAccounts');
                                      }}
                                    >
                                      <Plus className='mr-2 h-4 w-4' />
                                      {t('channels.dialogs.fields.vertexCredential.addServiceAccount')}
                                    </Button>
                                  </div>
                                  <FormDescription>{t('channels.dialogs.fields.vertexCredential.description')}</FormDescription>
                                  {fieldState.error?.root?.message ? (
                                    <p className='text-destructive text-sm' role='alert'>
                                      {fieldState.error.root.message}
                                    </p>
                                  ) : (
                                    <FormMessage />
                                  )}
                                </div>
                              </FormItem>
                            );
                          }}
                        />
                      )}

                      {!isGeminiVertex &&
                        (!(isCodexType || isClaudeCodeType || isCopilotType || isXAISubscriptionType) || authMode === 'third-party') &&
                        selectedProvider !== 'antigravity' &&
                        selectedType !== 'anthropic_gcp' && (
                          <FormField
                            control={form.control}
                            name='credentials.apiKeys'
                            render={({ field, fieldState }) => (
                              <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                                <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                  {t('channels.dialogs.fields.apiKey.label')}
                                </FormLabel>
                                <div className='space-y-1 md:col-span-6'>
                                  {isEdit ? (
                                    <div className='relative'>
                                      <Tooltip open={!showApiKey ? undefined : false}>
                                        <TooltipTrigger asChild>
                                          <Textarea
                                            value={
                                              showApiKey
                                                ? field.value?.join('\n') || ''
                                                : (field.value || [])
                                                    .map((k) => (k.length > 8 ? k.slice(0, 4) + '****' + k.slice(-4) : '****'))
                                                    .join('\n')
                                            }
                                            onChange={(e) => {
                                              if (!showApiKey) return;
                                              const keys = e.target.value.split('\n');
                                              field.onChange(keys);
                                            }}
                                            onBlur={() => {
                                              if (!showApiKey) return;
                                              field.onBlur();
                                            }}
                                            readOnly={!showApiKey}
                                            placeholder={t('channels.dialogs.fields.apiKey.editPlaceholder')}
                                            className='min-h-[80px] resize-y pr-10 font-mono text-sm md:col-span-6'
                                            autoComplete='off'
                                            data-bwignore='true'
                                            data-1p-ignore='true'
                                            data-lpignore='true'
                                            data-form-type='other'
                                            spellCheck={false}
                                            aria-invalid={!!fieldState.error}
                                            data-testid='channel-api-key-input'
                                          />
                                        </TooltipTrigger>
                                        <TooltipContent>
                                          <p>{t('channels.dialogs.fields.apiKey.revealToEditHint')}</p>
                                        </TooltipContent>
                                      </Tooltip>
                                      <div className='absolute top-2 right-2 flex flex-col gap-1'>
                                        <Button
                                          type='button'
                                          variant='ghost'
                                          size='sm'
                                          className='h-7 w-7 p-0'
                                          onClick={() => {
                                            const next = !showApiKey;
                                            setShowApiKey(next);

                                            if (!next) {
                                              setShowApiKeysPanel(false);
                                              return;
                                            }

                                            if (next) {
                                              setShowApiKeysPanel(true);
                                              setShowFetchedModelsPanel(false);
                                              setShowSupportedModelsPanel(false);
                                            }
                                          }}
                                        >
                                          {showApiKey ? <EyeOff className='h-4 w-4' /> : <Eye className='h-4 w-4' />}
                                        </Button>
                                        <Button
                                          type='button'
                                          variant='ghost'
                                          size='sm'
                                          className='h-7 w-7 p-0'
                                          onClick={async () => {
                                            const keys = field.value || [];
                                            if (keys.length > 0) {
                                              try {
                                                await copyTextToClipboard(keys.join('\n'));
                                                toast.success(t('channels.messages.credentialsCopied'));
                                              } catch {
                                                toast.error(t('common.errors.copyFailed'));
                                              }
                                            }
                                          }}
                                        >
                                          <Copy className='h-4 w-4' />
                                        </Button>
                                      </div>
                                      <p className='text-muted-foreground mt-1 text-xs'>
                                        {t('channels.dialogs.fields.apiKey.multiLineHint')}
                                      </p>
                                    </div>
                                  ) : (
                                    <>
                                      <Textarea
                                        value={field.value?.join('\n') || ''}
                                        onChange={(e) => {
                                          const keys = e.target.value.split('\n');
                                          field.onChange(keys);
                                        }}
                                        onBlur={() => field.onBlur()}
                                        placeholder={t('channels.dialogs.fields.apiKey.placeholder')}
                                        className='min-h-[80px] resize-y font-mono text-sm md:col-span-6'
                                        autoComplete='off'
                                        data-bwignore='true'
                                        data-1p-ignore='true'
                                        data-lpignore='true'
                                        data-form-type='other'
                                        spellCheck={false}
                                        aria-invalid={!!fieldState.error}
                                        data-testid='channel-api-key-input'
                                      />
                                      <p className='text-muted-foreground text-xs'>{t('channels.dialogs.fields.apiKey.multiLineHint')}</p>
                                    </>
                                  )}
                                  <FormMessage />
                                </div>
                              </FormItem>
                            )}
                          />
                        )}

                      <ApiKeyStrategyFields
                        value={apiKeyStrategy}
                        switchAfter={apiKeyRoundRobinSwitchAfter}
                        onChange={(value) => setApiKeyStrategy(value)}
                        onSwitchAfterChange={(value) => setApiKeyRoundRobinSwitchAfter(value)}
                      />

                      {isZenmuxType && (
                        <FormField
                          control={form.control}
                          name='credentials.managementApiKey'
                          render={({ field }) => (
                            <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                              <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                {t('channels.dialogs.fields.managementApiKey.label')}
                              </FormLabel>
                              <div className='space-y-1 md:col-span-6'>
                                <Input
                                  type='password'
                                  placeholder={t('channels.dialogs.fields.managementApiKey.placeholder')}
                                  autoComplete='off'
                                  data-bwignore='true'
                                  data-1p-ignore='true'
                                  data-lpignore='true'
                                  data-form-type='other'
                                  spellCheck={false}
                                  {...field}
                                  value={field.value ?? ''}
                                />
                                <p className='text-muted-foreground text-xs'>{t('channels.dialogs.fields.managementApiKey.hint')}</p>
                              </div>
                            </FormItem>
                          )}
                        />
                      )}

                      {isCommandCodeType && (
                        <FormField
                          control={form.control}
                          name='settings.providerQuota.commandCode.authCookie'
                          render={({ field, fieldState }) => (
                            <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                              <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                {t('channels.dialogs.fields.commandCodeQuota.authCookie.label')}
                              </FormLabel>
                              <div className='space-y-1 md:col-span-6'>
                                <div className='relative'>
                                  <Input
                                    type={showCommandCodeAuthCookie ? 'text' : 'password'}
                                    value={field.value ?? ''}
                                    onChange={field.onChange}
                                    onBlur={field.onBlur}
                                    placeholder={t('channels.dialogs.fields.commandCodeQuota.authCookie.placeholder')}
                                    autoComplete='off'
                                    data-bwignore='true'
                                    data-1p-ignore='true'
                                    data-lpignore='true'
                                    data-form-type='other'
                                    spellCheck={false}
                                    aria-invalid={!!fieldState.error}
                                    data-testid='channel-commandcode-auth-cookie-input'
                                    className='pr-10 font-mono text-xs'
                                  />
                                  <Button
                                    type='button'
                                    variant='ghost'
                                    size='sm'
                                    className='absolute top-0 right-0 h-full px-3'
                                    onClick={() => setShowCommandCodeAuthCookie((visible) => !visible)}
                                  >
                                    {showCommandCodeAuthCookie ? <EyeOff className='h-4 w-4' /> : <Eye className='h-4 w-4' />}
                                  </Button>
                                </div>
                                <FormDescription className='text-xs'>
                                  {t('channels.dialogs.fields.commandCodeQuota.authCookie.description')}
                                </FormDescription>
                                <FormMessage />
                              </div>
                            </FormItem>
                          )}
                        />
                      )}

                      {isOllamaType && (
                        <FormField
                          control={form.control}
                          name='settings.providerQuota.ollama.authCookie'
                          render={({ field, fieldState }) => (
                            <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                              <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                                {t('channels.dialogs.fields.ollamaQuota.authCookie.label')}
                              </FormLabel>
                              <div className='space-y-1 md:col-span-6'>
                                <div className='relative'>
                                  <Input
                                    type={showOllamaAuthCookie ? 'text' : 'password'}
                                    value={field.value ?? ''}
                                    onChange={field.onChange}
                                    onBlur={field.onBlur}
                                    placeholder={t('channels.dialogs.fields.ollamaQuota.authCookie.placeholder')}
                                    autoComplete='off'
                                    data-bwignore='true'
                                    data-1p-ignore='true'
                                    data-lpignore='true'
                                    data-form-type='other'
                                    spellCheck={false}
                                    aria-invalid={!!fieldState.error}
                                    data-testid='channel-ollama-auth-cookie-input'
                                    className='pr-10 font-mono text-xs'
                                  />
                                  <Button
                                    type='button'
                                    variant='ghost'
                                    size='sm'
                                    className='absolute top-0 right-0 h-full px-3'
                                    onClick={() => setShowOllamaAuthCookie((visible) => !visible)}
                                  >
                                    {showOllamaAuthCookie ? <EyeOff className='h-4 w-4' /> : <Eye className='h-4 w-4' />}
                                  </Button>
                                </div>
                                <FormDescription className='text-xs'>
                                  {t('channels.dialogs.fields.ollamaQuota.authCookie.description')}
                                </FormDescription>
                                <FormMessage />
                              </div>
                            </FormItem>
                          )}
                        />
                      )}

                      <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                          {t('channels.dialogs.fields.quotaRoutingMode.label')}
                        </FormLabel>
                        <div className='space-y-1 md:col-span-6'>
                          <Select value={quotaRoutingMode} onValueChange={(value) => setQuotaRoutingMode(value as ChannelQuotaRoutingMode)}>
                            <SelectTrigger>
                              <SelectValue placeholder={t('channels.dialogs.fields.quotaRoutingMode.options.INHERIT')} />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value='INHERIT'>
                                {quotaRoutingSettings?.defaultMode
                                  ? t('channels.dialogs.fields.quotaRoutingMode.options.INHERIT_WITH_MODE', {
                                      mode: t(`channels.dialogs.fields.quotaRoutingMode.options.${quotaRoutingSettings.defaultMode}`),
                                    })
                                  : t('channels.dialogs.fields.quotaRoutingMode.options.INHERIT')}
                              </SelectItem>
                              <SelectItem value='IGNORE_QUOTA'>
                                {t('channels.dialogs.fields.quotaRoutingMode.options.IGNORE_QUOTA')}
                              </SelectItem>
                              <SelectItem value='REMOVE_ON_EXHAUSTED'>
                                {t('channels.dialogs.fields.quotaRoutingMode.options.REMOVE_ON_EXHAUSTED')}
                              </SelectItem>
                              <SelectItem value='BACKPRESSURE'>
                                {t('channels.dialogs.fields.quotaRoutingMode.options.BACKPRESSURE')}
                              </SelectItem>
                            </SelectContent>
                          </Select>
                          <FormDescription className='text-xs'>
                            {t(`channels.dialogs.fields.quotaRoutingMode.descriptions.${quotaRoutingMode}`)}
                          </FormDescription>
                        </div>
                      </FormItem>

                      <FormField
                        control={form.control}
                        name='policies.stream'
                        render={({ field }) => (
                          <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                            <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                              {t('channels.dialogs.fields.streamPolicy.label')}
                            </FormLabel>
                            <div className='space-y-1 md:col-span-6'>
                              <SelectDropdown
                                defaultValue={(field.value as string) || 'unlimited'}
                                onValueChange={(value) => field.onChange(value)}
                                placeholder={t('channels.dialogs.fields.streamPolicy.placeholder')}
                                data-testid='channel-stream-policy-select'
                                isControlled={true}
                                items={[
                                  { value: 'unlimited', label: t('channels.dialogs.fields.streamPolicy.options.unlimited') },
                                  { value: 'require', label: t('channels.dialogs.fields.streamPolicy.options.require') },
                                  { value: 'forbid', label: t('channels.dialogs.fields.streamPolicy.options.forbid') },
                                ]}
                              />
                              <FormMessage />
                            </div>
                          </FormItem>
                        )}
                      />

                      <div className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                          {t('channels.dialogs.fields.supportedModels.label')}
                        </FormLabel>
                        <div className='space-y-2 md:col-span-6'>
                          <div className='flex gap-2'>
                            {useFetchedModels && fetchedModels.length > 20 ? (
                              <AutoComplete
                                items={fetchedModels.filter(isSuggestedModel).map((model) => ({ value: model, label: model }))}
                                selectedValue={newModel}
                                onSelectedValueChange={setNewModel}
                                searchValue={newModel}
                                onSearchValueChange={setNewModel}
                                onKeyDown={handleKeyDown}
                                placeholder={t('channels.dialogs.fields.supportedModels.description')}
                              />
                            ) : (
                              <Input
                                placeholder={t('channels.dialogs.fields.supportedModels.description')}
                                value={newModel}
                                onChange={(e) => setNewModel(e.target.value)}
                                onKeyDown={handleKeyDown}
                                className='flex-1'
                              />
                            )}
                            <Button type='button' onClick={addModel} size='sm'>
                              {t('channels.dialogs.buttons.add')}
                            </Button>
                            <Tooltip>
                              <TooltipTrigger asChild>
                                <Button type='button' onClick={batchAddModels} size='sm' variant='outline'>
                                  {t('channels.dialogs.buttons.batchAdd')}
                                </Button>
                              </TooltipTrigger>
                              <TooltipContent>
                                <p>{t('channels.dialogs.buttons.batchAddTooltip')}</p>
                              </TooltipContent>
                            </Tooltip>
                          </div>

                          {supportedModels.length === 0 && (
                            <p className='text-destructive text-sm'>{t('channels.dialogs.fields.supportedModels.required')}</p>
                          )}

                          {/* Supported models display - limited to 3 with expand button */}
                          <div className='flex flex-wrap items-center gap-1'>
                            {displayedSupportedModels.map((model) => (
                              <Badge key={model} variant='secondary' className='text-xs'>
                                {model}
                                <ManualModelBadge isManual={isModelManual(model)} className='ml-1' />
                                <button type='button' onClick={() => removeModel(model)} className='hover:text-destructive ml-1'>
                                  <X size={12} />
                                </button>
                              </Badge>
                            ))}
                            {supportedModels.length > MAX_MODELS_DISPLAY && !supportedModelsExpanded && (
                              <Button
                                type='button'
                                variant='ghost'
                                size='sm'
                                className='h-6 px-2 text-xs'
                                onClick={() => {
                                  setShowSupportedModelsPanel(true);
                                  setShowFetchedModelsPanel(false);
                                  setShowApiKeysPanel(false);
                                }}
                              >
                                <ChevronRight className='mr-1 h-3 w-3' />
                                {t('channels.dialogs.fields.supportedModels.showMore', {
                                  count: supportedModels.length - MAX_MODELS_DISPLAY,
                                })}
                              </Button>
                            )}
                          </div>

                          {/* Auto sync checkbox */}
                          <div className='pt-3'>
                            <FormField
                              control={form.control}
                              name='autoSyncSupportedModels'
                              render={({ field }) => (
                                <FormItem
                                  className={`flex items-center gap-2 ${isCodexType || isClaudeCodeType || isCopilotType ? 'opacity-60' : ''}`}
                                >
                                  {wrapUnsupported(
                                    isCodexType || isClaudeCodeType || isCopilotType,
                                    <Checkbox
                                      checked={field.value}
                                      onCheckedChange={field.onChange}
                                      data-testid='auto-sync-supported-models-checkbox'
                                      disabled={isCodexType || isClaudeCodeType || isCopilotType}
                                      className={isCodexType || isClaudeCodeType || isCopilotType ? 'pointer-events-none' : undefined}
                                    />,
                                    'inline-flex items-center'
                                  )}
                                  <div className='flex flex-1 items-center justify-between'>
                                    <div className='space-y-0.5'>
                                      <div className='flex items-center gap-1.5'>
                                        <FormLabel className='cursor-pointer text-sm font-normal'>
                                          {t('channels.dialogs.fields.autoSyncSupportedModels.label')}
                                        </FormLabel>
                                        <Tooltip>
                                          <TooltipTrigger asChild>
                                            <button
                                              type='button'
                                              className='text-muted-foreground hover:text-foreground inline-flex items-center'
                                              aria-label={t('channels.dialogs.fields.autoSyncSupportedModels.description')}
                                              data-testid='auto-sync-supported-models-tip'
                                            >
                                              <Info className='h-3.5 w-3.5' />
                                            </button>
                                          </TooltipTrigger>
                                          <TooltipContent>
                                            <p>{t('channels.dialogs.fields.autoSyncSupportedModels.description')}</p>
                                          </TooltipContent>
                                        </Tooltip>
                                      </div>
                                    </div>
                                    {isEdit && field.value && (
                                      <Button
                                        type='button'
                                        size='sm'
                                        variant='outline'
                                        onClick={handleSyncNow}
                                        disabled={syncChannelModels.isPending || updateChannelSettings.isPending}
                                      >
                                        <Play className={`mr-1 h-3 w-3 ${syncChannelModels.isPending ? 'animate-spin' : ''}`} />
                                        {syncChannelModels.isPending
                                          ? t('channels.dialogs.buttons.syncingNow')
                                          : t('channels.dialogs.buttons.syncNow')}
                                      </Button>
                                    )}
                                  </div>
                                </FormItem>
                              )}
                            />

                            {/* Auto sync model pattern */}
                            {form.watch('autoSyncSupportedModels') && (
                              <FormField
                                control={form.control}
                                name='autoSyncModelPattern'
                                render={({ field }) => (
                                  <FormItem className='mt-2 pl-6'>
                                    <FormLabel className='text-sm font-normal'>
                                      {t('channels.dialogs.fields.autoSyncModelPattern.label')}
                                    </FormLabel>
                                    <FormControl>
                                      <Input
                                        placeholder={t('channels.dialogs.fields.autoSyncModelPattern.placeholder')}
                                        {...field}
                                        value={field.value || ''}
                                        onChange={(e) => {
                                          const val = e.target.value;
                                          field.onChange(val);
                                          if (val === '') {
                                            setPatternError(null);
                                          } else if (isValidModelPattern(val)) {
                                            setPatternError(null);
                                          } else {
                                            setPatternError(t('channels.dialogs.fields.autoSyncModelPattern.invalid'));
                                          }
                                        }}
                                        className='font-mono text-sm'
                                      />
                                    </FormControl>
                                    <p className='text-muted-foreground text-xs'>
                                      {t('channels.dialogs.fields.autoSyncModelPattern.description')}
                                    </p>
                                    {patternError && <p className='text-destructive text-xs'>{patternError}</p>}
                                  </FormItem>
                                )}
                              />
                            )}
                          </div>

                          {/* Quick add models section */}
                          <div className='pt-3'>
                            <div className='mb-2 flex items-center justify-between'>
                              <span className='text-sm font-medium'>{t('channels.dialogs.fields.supportedModels.defaultModelsLabel')}</span>
                              <div className='flex items-center gap-2'>
                                <Button
                                  type='button'
                                  data-testid='fetch-channel-models'
                                  onClick={handleFetchModels}
                                  size='sm'
                                  variant='outline'
                                  disabled={!canFetchModels() || fetchModels.isPending}
                                >
                                  <RefreshCw className={`mr-1 h-4 w-4 ${fetchModels.isPending ? 'animate-spin' : ''}`} />
                                  {t('channels.dialogs.buttons.fetchModels')}
                                </Button>
                                <Button
                                  type='button'
                                  onClick={addSelectedDefaultModels}
                                  size='sm'
                                  variant='outline'
                                  disabled={activeDefaultSelection.length === 0}
                                  data-testid='add-selected-models-button'
                                >
                                  <Plus className='mr-1 h-4 w-4' />
                                  {t('channels.dialogs.buttons.addSelected')}
                                </Button>
                              </div>
                            </div>
                            <div className='flex flex-wrap gap-2'>
                              {quickModels.map((model: string) => (
                                <Badge
                                  key={model}
                                  variant={activeDefaultSelection.includes(model) ? 'default' : 'secondary'}
                                  className='cursor-pointer text-xs'
                                  onClick={() => toggleDefaultModel(model)}
                                  data-testid={`quick-model-${model}`}
                                >
                                  {model}
                                  {activeDefaultSelection.includes(model) && <span className='ml-1'>✓</span>}
                                </Badge>
                              ))}
                            </div>
                          </div>
                        </div>
                      </div>

                      <FormField
                        control={form.control}
                        name='defaultTestModel'
                        render={({ field }) => (
                          <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                            <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                              {t('channels.dialogs.fields.defaultTestModel.label')}
                            </FormLabel>
                            <div className='space-y-1 md:col-span-6'>
                              <SelectDropdown
                                defaultValue={field.value}
                                onValueChange={field.onChange}
                                items={supportedModels.map((model) => ({ value: model, label: model }))}
                                placeholder={t('channels.dialogs.fields.defaultTestModel.description')}
                                className='md:col-span-6'
                                disabled={supportedModels.length === 0}
                                isControlled={true}
                                data-testid='default-test-model-select'
                              />
                              <FormMessage />
                            </div>
                          </FormItem>
                        )}
                      />

                      <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                          {t('channels.dialogs.userAgentPassThrough.label')}
                        </FormLabel>
                        <div className='space-y-1 md:col-span-6'>
                          <Select
                            value={passThroughUserAgent === null ? 'inherit' : passThroughUserAgent ? 'enabled' : 'disabled'}
                            onValueChange={(value) => setPassThroughUserAgent(value === 'inherit' ? null : value === 'enabled')}
                          >
                            <SelectTrigger>
                              <SelectValue placeholder={t('channels.dialogs.userAgentPassThrough.inherit')} />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value='inherit'>{userAgentInheritLabel}</SelectItem>
                              <SelectItem value='enabled'>{t('channels.dialogs.userAgentPassThrough.enabled')}</SelectItem>
                              <SelectItem value='disabled'>{t('channels.dialogs.userAgentPassThrough.disabled')}</SelectItem>
                            </SelectContent>
                          </Select>
                        </div>
                      </FormItem>

                      <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                          {t('channels.dialogs.bodyPassThrough.label')}
                        </FormLabel>
                        <div className='space-y-2 md:col-span-6'>
                          <Select
                            value={passThroughBody === null ? 'inherit' : passThroughBody ? 'enabled' : 'disabled'}
                            onValueChange={(value) => setPassThroughBody(value === 'inherit' ? null : value === 'enabled')}
                          >
                            <SelectTrigger>
                              <SelectValue placeholder={t('channels.dialogs.bodyPassThrough.inherit')} />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value='inherit'>{passThroughInheritLabel}</SelectItem>
                              <SelectItem value='enabled'>{t('channels.dialogs.bodyPassThrough.enabled')}</SelectItem>
                              <SelectItem value='disabled'>{t('channels.dialogs.bodyPassThrough.disabled')}</SelectItem>
                            </SelectContent>
                          </Select>
                          {passThroughBody === true && (
                            <p className='text-xs text-amber-600 dark:text-amber-400'>{t('channels.dialogs.bodyPassThrough.warning')}</p>
                          )}
                        </div>
                      </FormItem>

                      <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <div className='flex items-center gap-1.5 pt-2 md:col-span-2 md:justify-start'>
                          <FormLabel className='font-medium whitespace-nowrap'>
                            {t('channels.dialogs.maxSingleChannelRetries.label')}
                          </FormLabel>
                          <Tooltip>
                            <TooltipTrigger asChild>
                              <button
                                type='button'
                                className='text-muted-foreground hover:text-foreground inline-flex items-center'
                                aria-label={t('channels.dialogs.maxSingleChannelRetries.tooltip')}
                              >
                                <Info className='h-3.5 w-3.5' />
                              </button>
                            </TooltipTrigger>
                            <TooltipContent className='max-w-sm'>
                              <p>{t('channels.dialogs.maxSingleChannelRetries.tooltip')}</p>
                            </TooltipContent>
                          </Tooltip>
                        </div>
                        <div className='md:col-span-6'>
                          <Input
                            value={maxSingleChannelRetriesText}
                            onChange={(event) => setMaxSingleChannelRetriesText(event.target.value)}
                            placeholder={t('channels.dialogs.maxSingleChannelRetries.placeholder')}
                            className='font-mono text-sm'
                          />
                        </div>
                      </FormItem>

                      <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <div className='flex items-center gap-1.5 pt-2 md:col-span-2 md:justify-start'>
                          <FormLabel className='font-medium'>{t('channels.dialogs.retryableStatusCodes.label')}</FormLabel>
                          <Tooltip>
                            <TooltipTrigger asChild>
                              <button
                                type='button'
                                className='text-muted-foreground hover:text-foreground inline-flex items-center'
                                aria-label={t('channels.dialogs.retryableStatusCodes.tooltip')}
                              >
                                <Info className='h-3.5 w-3.5' />
                              </button>
                            </TooltipTrigger>
                            <TooltipContent className='max-w-sm'>
                              <p>{t('channels.dialogs.retryableStatusCodes.tooltip')}</p>
                            </TooltipContent>
                          </Tooltip>
                        </div>
                        <div className='md:col-span-6'>
                          <Input
                            value={retryableStatusCodesText}
                            onChange={(event) => setRetryableStatusCodesText(event.target.value)}
                            placeholder={t('channels.dialogs.retryableStatusCodes.placeholder')}
                            className='font-mono text-sm'
                          />
                        </div>
                      </FormItem>

                      <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <div className='flex items-center gap-1.5 pt-2 md:col-span-2 md:justify-start'>
                          <FormLabel className='font-medium'>{t('channels.dialogs.retryableErrorPatterns.label')}</FormLabel>
                          <Tooltip>
                            <TooltipTrigger asChild>
                              <button
                                type='button'
                                className='text-muted-foreground hover:text-foreground inline-flex items-center'
                                aria-label={t('channels.dialogs.retryableErrorPatterns.description')}
                              >
                                <Info className='h-3.5 w-3.5' />
                              </button>
                            </TooltipTrigger>
                            <TooltipContent className='max-w-sm'>
                              <p>{t('channels.dialogs.retryableErrorPatterns.description')}</p>
                            </TooltipContent>
                          </Tooltip>
                        </div>
                        <div className='md:col-span-6'>
                          <Textarea
                            value={retryableErrorPatternsText}
                            onChange={(event) => setRetryableErrorPatternsText(event.target.value)}
                            placeholder={t('channels.dialogs.retryableErrorPatterns.placeholder')}
                            className='min-h-[88px] resize-y font-mono text-sm'
                          />
                        </div>
                      </FormItem>

                      <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                        <div className='flex items-center gap-1.5 pt-2 md:col-span-2 md:justify-start'>
                          <FormLabel className='font-medium'>{t('channels.dialogs.responseTimeout.label')}</FormLabel>
                          <Tooltip>
                            <TooltipTrigger asChild>
                              <button
                                type='button'
                                className='text-muted-foreground hover:text-foreground inline-flex items-center'
                                aria-label={t('channels.dialogs.responseTimeout.tooltip')}
                              >
                                <Info className='h-3.5 w-3.5' />
                              </button>
                            </TooltipTrigger>
                            <TooltipContent className='max-w-sm'>
                              <p>{t('channels.dialogs.responseTimeout.tooltip')}</p>
                            </TooltipContent>
                          </Tooltip>
                        </div>
                        <div className='space-y-3 md:col-span-6'>
                          <Select
                            value={responseTimeoutMode}
                            onValueChange={(value) => setResponseTimeoutMode(value as 'INHERIT' | 'CUSTOM')}
                          >
                            <SelectTrigger data-testid='response-timeout-mode'>
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value='INHERIT'>
                                {globalRetryPolicy
                                  ? t('channels.dialogs.responseTimeout.inheritWithValues', {
                                      stream: formatGlobalTimeoutSeconds(globalRetryPolicy.streamFirstEventTimeoutSeconds),
                                      nonStream: formatGlobalTimeoutSeconds(globalRetryPolicy.nonStreamResponseTimeoutSeconds),
                                    })
                                  : t('channels.dialogs.responseTimeout.inherit')}
                              </SelectItem>
                              <SelectItem value='CUSTOM'>{t('channels.dialogs.responseTimeout.custom')}</SelectItem>
                            </SelectContent>
                          </Select>
                          {responseTimeoutMode === 'CUSTOM' && (
                            <div className='grid grid-cols-1 gap-3 md:grid-cols-2'>
                              <div className='space-y-1'>
                                <span className='text-sm font-medium'>{t('channels.dialogs.responseTimeout.streamFirstEvent.label')}</span>
                                <div className='flex items-center gap-2'>
                                  <Input
                                    type='number'
                                    min={0}
                                    max={RESPONSE_TIMEOUT_MAX_SECONDS}
                                    value={streamFirstEventTimeoutText}
                                    onChange={(event) => setStreamFirstEventTimeoutText(event.target.value)}
                                    placeholder={formatGlobalTimeoutPlaceholder(globalRetryPolicy?.streamFirstEventTimeoutSeconds)}
                                    className='w-32'
                                    data-testid='response-timeout-stream-first-event'
                                  />
                                  <span className='text-muted-foreground text-sm'>s</span>
                                </div>
                                <p className='text-muted-foreground text-xs'>
                                  {t('channels.dialogs.responseTimeout.streamFirstEvent.description')}
                                </p>
                              </div>
                              <div className='space-y-1'>
                                <span className='text-sm font-medium'>{t('channels.dialogs.responseTimeout.nonStream.label')}</span>
                                <div className='flex items-center gap-2'>
                                  <Input
                                    type='number'
                                    min={0}
                                    max={RESPONSE_TIMEOUT_MAX_SECONDS}
                                    value={nonStreamResponseTimeoutText}
                                    onChange={(event) => setNonStreamResponseTimeoutText(event.target.value)}
                                    placeholder={formatGlobalTimeoutPlaceholder(globalRetryPolicy?.nonStreamResponseTimeoutSeconds)}
                                    className='w-32'
                                    data-testid='response-timeout-non-stream'
                                  />
                                  <span className='text-muted-foreground text-sm'>s</span>
                                </div>
                                <p className='text-muted-foreground text-xs'>
                                  {t('channels.dialogs.responseTimeout.nonStream.description')}
                                </p>
                              </div>
                            </div>
                          )}
                        </div>
                      </FormItem>

                      {isRealtimeProtocol(selectedApiFormat) && (
                        <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8' data-testid='channel-realtime-timeout'>
                          <div className='flex items-center gap-1.5 pt-2 md:col-span-2 md:justify-start'>
                            <FormLabel className='font-medium'>{t('channels.endpoints.realtime.handshakeTimeout')}</FormLabel>
                            <Tooltip>
                              <TooltipTrigger asChild>
                                <button
                                  type='button'
                                  className='text-muted-foreground hover:text-foreground inline-flex items-center'
                                  aria-label={t('channels.endpoints.realtime.handshakeTimeoutHint')}
                                >
                                  <Info className='h-3.5 w-3.5' />
                                </button>
                              </TooltipTrigger>
                              <TooltipContent className='max-w-sm'>
                                <p>{t('channels.endpoints.realtime.handshakeTimeoutHint')}</p>
                              </TooltipContent>
                            </Tooltip>
                          </div>
                          <div className='space-y-1 md:col-span-6'>
                            <Input
                              type='number'
                              min={1000}
                              max={60000}
                              value={realtimeTimeout}
                              placeholder={t('channels.endpoints.realtime.handshakeTimeoutPlaceholder')}
                              onChange={(event) => setRealtimeTimeout(event.target.value)}
                            />
                          </div>
                        </FormItem>
                      )}

                      {isRealtimeProtocol(selectedApiFormat) && (
                        <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8' data-testid='channel-realtime-client-events-per-second'>
                          <div className='flex items-center gap-1.5 pt-2 md:col-span-2 md:justify-start'>
                            <FormLabel className='font-medium'>{t('channels.endpoints.realtime.clientEventsPerSecond')}</FormLabel>
                            <Tooltip>
                              <TooltipTrigger asChild>
                                <button
                                  type='button'
                                  className='text-muted-foreground hover:text-foreground inline-flex items-center'
                                  aria-label={t('channels.endpoints.realtime.clientEventsPerSecondHint')}
                                >
                                  <Info className='h-3.5 w-3.5' />
                                </button>
                              </TooltipTrigger>
                              <TooltipContent className='max-w-sm'>
                                <p>{t('channels.endpoints.realtime.clientEventsPerSecondHint')}</p>
                              </TooltipContent>
                            </Tooltip>
                          </div>
                          <div className='space-y-1 md:col-span-6'>
                            <Input
                              type='number'
                              min={256}
                              max={4096}
                              step={1}
                              value={realtimeClientEventsPerSecond}
                              placeholder={t('channels.endpoints.realtime.clientEventsPerSecondPlaceholder')}
                              onChange={(event) => setRealtimeClientEventsPerSecond(event.target.value)}
                            />
                          </div>
                        </FormItem>
                      )}

                      <FormField
                        control={form.control}
                        name='tags'
                        render={({ field }) => (
                          <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                            <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                              {t('channels.dialogs.fields.tags.label')}
                            </FormLabel>
                            <div className='space-y-1 md:col-span-6'>
                              <TagsAutocompleteInput
                                value={field.value || []}
                                onChange={field.onChange}
                                placeholder={t('channels.dialogs.fields.tags.placeholder')}
                                suggestions={allTags}
                                isLoading={isLoadingTags}
                              />
                              <p className='text-muted-foreground text-xs'>{t('channels.dialogs.fields.tags.description')}</p>
                              <FormMessage />
                            </div>
                          </FormItem>
                        )}
                      />

                      <FormField
                        control={form.control}
                        name='remark'
                        render={({ field }) => (
                          <FormItem className='grid grid-cols-1 items-start gap-x-6 gap-y-2 md:grid-cols-8'>
                            <FormLabel className='pt-2 font-medium md:col-span-2 md:text-right'>
                              {t('channels.dialogs.fields.remark.label')}
                            </FormLabel>
                            <div className='space-y-1 md:col-span-6'>
                              <Textarea
                                placeholder={t('channels.dialogs.fields.remark.placeholder')}
                                className='min-h-[80px] resize-y'
                                {...field}
                                value={field.value || ''}
                              />
                              <p className='text-muted-foreground text-xs'>{t('channels.dialogs.fields.remark.description')}</p>
                              <FormMessage />
                            </div>
                          </FormItem>
                        )}
                      />
                    </div>
                  </div>
                </form>
              </Form>
            </div>

            {/* Expandable Side Panel */}
            <div
              className='border-border flex min-h-0 flex-col overflow-hidden border-l pt-1.5 pl-4 transition-all duration-300 ease-out'
              style={{
                width: showFetchedModelsPanel || showSupportedModelsPanel || showApiKeysPanel ? '400px' : '0px',
                opacity: showFetchedModelsPanel || showSupportedModelsPanel || showApiKeysPanel ? 1 : 0,
                paddingLeft: showFetchedModelsPanel || showSupportedModelsPanel || showApiKeysPanel ? '16px' : '0px',
              }}
            >
              {/* Fetched Models Panel Content */}
              <div
                className={`flex h-full min-h-0 flex-col transition-opacity duration-200 ${showFetchedModelsPanel ? 'opacity-100' : 'pointer-events-none absolute opacity-0'}`}
              >
                <div className='mb-3 flex items-center justify-between'>
                  <h3 className='text-sm font-semibold'>{t('channels.dialogs.fields.supportedModels.fetchedModelsLabel')}</h3>
                  <Button type='button' variant='ghost' size='sm' className='h-6 w-6 p-0' onClick={closeFetchedModelsPanel}>
                    <ChevronLeft className='h-4 w-4' />
                  </Button>
                </div>

                {modelCatalog?.version && (
                  <p className='text-muted-foreground mb-2 text-xs'>
                    {t('channels.messages.codexCatalogVersion', {
                      version: modelCatalog.version.version,
                      source: t(`channels.messages.codexCatalogVersionSources.${modelCatalog.version.source}`),
                    })}
                  </p>
                )}
                {modelCatalog?.provider === 'claudecode' && (
                  <p role='status' data-testid='claude-catalog-source' className='text-muted-foreground mb-2 text-xs'>
                    {modelCatalog.fallback
                      ? t(`channels.messages.claudeCatalogFallback.${modelCatalog.fallbackReason ?? 'UNAVAILABLE'}`)
                      : t('channels.messages.claudeCatalogLive', { count: fetchedModels.length })}
                  </p>
                )}
                {modelCatalog?.provider === 'codex' && modelCatalog.fallback && (
                  <p role='status' className='text-muted-foreground mb-2 text-xs'>
                    {modelCatalog.skippedReason
                      ? t(`channels.messages.codexCatalogFetchSkipped.${modelCatalog.skippedReason}`)
                      : t('channels.messages.codexCatalogFetchFallback')}
                  </p>
                )}

                {/* Search */}
                <div className='relative mb-3'>
                  <Search className='text-muted-foreground absolute top-1/2 left-2 h-4 w-4 -translate-y-1/2' />
                  <Input
                    placeholder={t('channels.dialogs.fields.supportedModels.searchPlaceholder')}
                    value={fetchedModelsSearch}
                    onChange={(e) => setFetchedModelsSearch(e.target.value)}
                    className='h-8 pl-8 text-sm'
                  />
                </div>

                {/* Filter and Actions */}
                <div className='mb-3 flex items-center justify-between gap-2'>
                  <div className='flex flex-col gap-1.5'>
                    <label className='flex cursor-pointer items-center gap-2 text-xs'>
                      <Checkbox
                        checked={showNotAddedModelsOnly}
                        onCheckedChange={(checked) => setShowNotAddedModelsOnly(checked === true)}
                      />
                      {t('channels.dialogs.fields.supportedModels.showNotAddedOnly')}
                    </label>
                    {watchedAutoSync && watchedAutoSyncPattern && !patternError && (
                      <label className='flex cursor-pointer items-center gap-2 text-xs'>
                        <Checkbox checked={applyPatternFilter} onCheckedChange={(checked) => setApplyPatternFilter(checked === true)} />
                        {t('channels.dialogs.fields.supportedModels.filterByPattern')}
                      </label>
                    )}
                  </div>
                  <div className='flex gap-1'>
                    <Button type='button' variant='outline' size='sm' className='h-6 px-2 text-xs' onClick={selectAllFilteredModels}>
                      {t('channels.dialogs.buttons.selectAll')}
                    </Button>
                    <Button type='button' variant='outline' size='sm' className='h-6 px-2 text-xs' onClick={deselectAllFetchedModels}>
                      {t('channels.dialogs.buttons.deselectAll')}
                    </Button>
                  </div>
                </div>

                {/* Model List */}
                <div ref={fetchedModelsParentRef} className='min-h-0 flex-1 overflow-auto pr-3'>
                  {fetchedModels.length === 0 && (
                    <p className='text-muted-foreground py-6 text-center text-xs'>{t('channels.dialogs.fetchModels.noModels')}</p>
                  )}
                  <div
                    style={{
                      height: `${fetchedModelsVirtualizer.getTotalSize()}px`,
                      width: '100%',
                      position: 'relative',
                    }}
                  >
                    {fetchedModelsVirtualizer.getVirtualItems().map((virtualItem) => {
                      const model = filteredFetchedModels[virtualItem.index];
                      const isAdded = supportedModels.includes(model);
                      const isSelected = selectedFetchedModels.includes(model);
                      const pricing = fetchedModelPrices[model];
                      const perMillionLabel = t('channels.dialogs.fetchModels.perMillion');
                      const summaryParts: string[] = [];
                      const addPrice = (itemCode: string, label: string) => {
                        const value = pricing?.items.find((item) => item.itemCode === itemCode)?.pricing.usagePerUnit;
                        if (value !== null && value !== undefined) {
                          summaryParts.push(`${label}: $${value}${perMillionLabel}`);
                        }
                      };
                      addPrice('prompt_tokens', t('channels.dialogs.fetchModels.input'));
                      addPrice('completion_tokens', t('channels.dialogs.fetchModels.output'));
                      addPrice('prompt_cached_tokens', t('channels.dialogs.fetchModels.cacheRead'));
                      const writeItem = pricing?.items.find((item) => item.itemCode === 'prompt_write_cached_tokens');
                      const writeValue = writeItem?.pricing.usagePerUnit;
                      const writeVariants = (writeItem?.promptWriteCacheVariants ?? [])
                        .map((variant) => {
                          const value = variant.pricing.usagePerUnit;
                          if (value === null || value === undefined) return null;
                          const label =
                            variant.variantCode === 'five_min'
                              ? t('channels.dialogs.fetchModels.fiveMin')
                              : t('channels.dialogs.fetchModels.oneHour');
                          return `${label}: $${value}${perMillionLabel}`;
                        })
                        .filter((variant): variant is string => variant !== null);
                      if (writeValue !== null && writeValue !== undefined) {
                        const variantsLabel = writeVariants.length > 0 ? ` (${writeVariants.join(', ')})` : '';
                        summaryParts.push(
                          `${t('channels.dialogs.fetchModels.cacheWrite')}: $${writeValue}${perMillionLabel}${variantsLabel}`
                        );
                      } else if (writeVariants.length > 0) {
                        summaryParts.push(`${t('channels.dialogs.fetchModels.cacheWrite')}: ${writeVariants.join(', ')}`);
                      }
                      const pricingSummary = summaryParts.length > 0 ? summaryParts.join(' · ') : null;
                      return (
                        <div
                          key={virtualItem.key}
                          style={{
                            position: 'absolute',
                            top: 0,
                            left: 0,
                            width: '100%',
                            height: `${virtualItem.size}px`,
                            transform: `translateY(${virtualItem.start}px)`,
                          }}
                        >
                          <FetchedModelItem
                            model={model}
                            isAdded={isAdded}
                            isSelected={isSelected}
                            disabled={isAdded && modelCatalog?.fallback === true}
                            onToggle={() => toggleFetchedModelSelection(model)}
                            addedLabel={t('channels.dialogs.fields.supportedModels.added')}
                            willRemoveLabel={t('channels.dialogs.fields.supportedModels.willRemove')}
                            pricingSummary={pricingSummary}
                            noPricingLabel={t('channels.dialogs.fetchModels.noPricing')}
                          />
                        </div>
                      );
                    })}
                  </div>
                </div>

                {/* Action Buttons */}
                <div className='mt-2 flex gap-2 border-t pt-2'>
                  <Button
                    type='button'
                    className='flex-1'
                    size='sm'
                    onClick={addSelectedFetchedModels}
                    disabled={selectedFetchedModels.length === 0}
                  >
                    {selectedFetchedModels.some((model) => supportedModels.includes(model))
                      ? t('channels.dialogs.buttons.confirmSelection')
                      : t('channels.dialogs.buttons.addSelectedCount', { count: selectedFetchedModels.length })}
                  </Button>
                  <Button
                    type='button'
                    variant='outline'
                    className='flex-1'
                    size='sm'
                    data-testid='clean-fetched-models'
                    onClick={removeDeprecatedModels}
                    disabled={modelCatalog?.fallback || deprecatedModelsCount === 0}
                  >
                    <Trash2 className='mr-1 h-4 w-4' />
                    {t('channels.dialogs.buttons.removeDeprecated', { count: deprecatedModelsCount })}
                  </Button>
                </div>
              </div>

              {showFetchedModelsPanel && showSupportedModelsPanel && <div className='border-border my-2 border-t' />}

              {/* API Keys Panel Content */}
              <div
                className={`flex h-full min-h-0 flex-col transition-opacity duration-200 ${showApiKeysPanel ? 'opacity-100' : 'pointer-events-none absolute opacity-0'}`}
              >
                <div className='mb-3 flex items-center justify-between'>
                  <h3 className='text-sm font-semibold'>{t('channels.dialogs.fields.apiKey.panelTitle', { count: apiKeysCount })}</h3>
                  <Button type='button' variant='ghost' size='sm' className='h-6 w-6 p-0' onClick={closeApiKeysPanel}>
                    <ChevronLeft className='h-4 w-4' />
                  </Button>
                </div>

                <p className='text-muted-foreground mb-3 text-xs'>{t('channels.dialogs.fields.apiKey.panelDescription')}</p>

                {/* Search */}
                <div className='relative mb-3'>
                  <Search className='text-muted-foreground absolute top-1/2 left-2 h-4 w-4 -translate-y-1/2' />
                  <Input
                    placeholder={t('channels.dialogs.fields.apiKey.searchPlaceholder')}
                    value={apiKeysSearch}
                    onChange={(e) => setApiKeysSearch(e.target.value)}
                    className='h-8 pl-8 text-sm'
                  />
                </div>

                {/* Keys List */}
                <ScrollArea className='min-h-0 flex-1' type='always'>
                  <div className='space-y-1 pr-3'>
                    {(() => {
                      const validKeys = [...new Set((apiKeys || []).map((key) => key.trim()).filter((key) => key.length > 0))];
                      const isLastKey = validKeys.length <= 1;
                      const enabledKeysCount = validKeys.filter((k) => savedAPIKeySet.has(k) && !disabledKeySet.has(k)).length;
                      return validKeys
                        .filter((k) => {
                          if (!apiKeysSearch.trim()) return true;
                          const search = apiKeysSearch.trim().toLowerCase();
                          return k.toLowerCase().includes(search) || k.slice(-4).toLowerCase().includes(search);
                        })
                        .map((key) => {
                          const isSelected = selectedKeysToRemove.has(key);
                          const isDisabled = disabledKeySet.has(key);
                          const isSavedKey = savedAPIKeySet.has(key);
                          const masked = key.length > 8 ? `${key.slice(0, 4)}****${key.slice(-4)}` : `****${key.slice(-4)}`;

                          return (
                            <div key={key} className='hover:bg-accent flex items-center justify-between gap-2 rounded-md p-2 text-sm'>
                              <div className='flex min-w-0 items-center gap-2'>
                                <Checkbox
                                  checked={isSelected}
                                  disabled={isLastKey}
                                  onCheckedChange={(checked) => {
                                    setSelectedKeysToRemove((prev) => {
                                      const next = new Set(prev);
                                      if (checked) {
                                        next.add(key);
                                      } else {
                                        next.delete(key);
                                      }
                                      return next;
                                    });
                                  }}
                                  aria-label={t('common.columns.selectRow')}
                                />

                                <div className='min-w-0'>
                                  <div className='flex min-w-0 items-center gap-2'>
                                    <code className='bg-muted shrink-0 rounded px-2 py-0.5 font-mono text-xs'>{masked}</code>
                                    {isDisabled && (
                                      <Badge variant='destructive' className='h-5 px-2 text-[10px]'>
                                        {t('channels.dialogs.fields.apiKey.disabled')}
                                      </Badge>
                                    )}
                                  </div>
                                  {isDisabled && (
                                    <p className='text-muted-foreground mt-1 text-xs'>{t('channels.dialogs.fields.apiKey.disabledHint')}</p>
                                  )}
                                </div>
                              </div>

                              <div className='flex items-center gap-1'>
                                {/* Disable / Enable button — only for keys saved in backend */}
                                {isSavedKey &&
                                  (isDisabled ? (
                                    <Popover
                                      open={confirmDisableKey === key}
                                      onOpenChange={(isOpen) => setConfirmDisableKey(isOpen ? key : null)}
                                    >
                                      <PopoverTrigger asChild>
                                        <Button type='button' variant='ghost' size='sm' className='h-7 w-7 p-0'>
                                          <RefreshCw className='h-4 w-4' />
                                        </Button>
                                      </PopoverTrigger>
                                      <PopoverContent className='w-72'>
                                        <div className='flex flex-col gap-3'>
                                          <p className='text-sm'>{t('channels.dialogs.fields.apiKey.confirmEnable')}</p>
                                          <div className='flex justify-end gap-2'>
                                            <Button size='sm' variant='outline' onClick={() => setConfirmDisableKey(null)}>
                                              {t('common.buttons.cancel')}
                                            </Button>
                                            <Button
                                              size='sm'
                                              onClick={async () => {
                                                if (!currentRow?.id) return;
                                                await enableAPIKey.mutateAsync({ channelID: currentRow.id, key });
                                                setConfirmDisableKey(null);
                                              }}
                                            >
                                              {t('common.buttons.confirm')}
                                            </Button>
                                          </div>
                                        </div>
                                      </PopoverContent>
                                    </Popover>
                                  ) : enabledKeysCount <= 1 ? (
                                    <Tooltip>
                                      <TooltipTrigger asChild>
                                        <span className='inline-flex'>
                                          <Button
                                            type='button'
                                            variant='ghost'
                                            size='sm'
                                            className='text-muted-foreground h-7 w-7 p-0'
                                            disabled
                                          >
                                            <Ban className='h-4 w-4' />
                                          </Button>
                                        </span>
                                      </TooltipTrigger>
                                      <TooltipContent>
                                        <p>{t('channels.dialogs.fields.apiKey.mustKeepOneEnabled')}</p>
                                      </TooltipContent>
                                    </Tooltip>
                                  ) : (
                                    <Popover
                                      open={confirmDisableKey === key}
                                      onOpenChange={(isOpen) => setConfirmDisableKey(isOpen ? key : null)}
                                    >
                                      <PopoverTrigger asChild>
                                        <Button
                                          type='button'
                                          variant='ghost'
                                          size='sm'
                                          className='h-7 w-7 p-0 text-orange-500'
                                          disabled={disableAPIKey.isPending || isFetchingDisabledKeys}
                                        >
                                          <Ban className='h-4 w-4' />
                                        </Button>
                                      </PopoverTrigger>
                                      <PopoverContent className='w-72'>
                                        <div className='flex flex-col gap-3'>
                                          <p className='text-sm'>{t('channels.dialogs.fields.apiKey.confirmDisable')}</p>
                                          <div className='flex justify-end gap-2'>
                                            <Button size='sm' variant='outline' onClick={() => setConfirmDisableKey(null)}>
                                              {t('common.buttons.cancel')}
                                            </Button>
                                            <Button
                                              size='sm'
                                              disabled={disableAPIKey.isPending || isFetchingDisabledKeys}
                                              onClick={async () => {
                                                if (!currentRow?.id) return;
                                                await disableAPIKey.mutateAsync({ channelID: currentRow.id, key });
                                                setConfirmDisableKey(null);
                                              }}
                                            >
                                              {t('common.buttons.confirm')}
                                            </Button>
                                          </div>
                                        </div>
                                      </PopoverContent>
                                    </Popover>
                                  ))}

                                {/* Delete button */}
                                {isLastKey ? (
                                  <Tooltip>
                                    <TooltipTrigger asChild>
                                      <span className='inline-flex'>
                                        <Button
                                          type='button'
                                          variant='ghost'
                                          size='sm'
                                          className='text-muted-foreground h-7 w-7 p-0'
                                          disabled
                                        >
                                          <Trash2 className='h-4 w-4' />
                                        </Button>
                                      </span>
                                    </TooltipTrigger>
                                    <TooltipContent>
                                      <p>{t('channels.dialogs.fields.apiKey.mustKeepOne')}</p>
                                    </TooltipContent>
                                  </Tooltip>
                                ) : (
                                  <Popover
                                    open={confirmRemoveKey === key}
                                    onOpenChange={(isOpen) => setConfirmRemoveKey(isOpen ? key : null)}
                                  >
                                    <PopoverTrigger asChild>
                                      <Button type='button' variant='ghost' size='sm' className='text-destructive h-7 w-7 p-0'>
                                        <Trash2 className='h-4 w-4' />
                                      </Button>
                                    </PopoverTrigger>
                                    <PopoverContent className='w-72'>
                                      <div className='flex flex-col gap-3'>
                                        <p className='text-sm'>{t('channels.dialogs.fields.apiKey.confirmRemoveSingle')}</p>
                                        <div className='flex justify-end gap-2'>
                                          <Button size='sm' variant='outline' onClick={() => setConfirmRemoveKey(null)}>
                                            {t('common.buttons.cancel')}
                                          </Button>
                                          <Button size='sm' variant='destructive' onClick={() => removeApiKeys([key])}>
                                            {t('common.buttons.confirm')}
                                          </Button>
                                        </div>
                                      </div>
                                    </PopoverContent>
                                  </Popover>
                                )}
                              </div>
                            </div>
                          );
                        });
                    })()}
                  </div>
                </ScrollArea>

                {/* Action Buttons */}
                <div className='mt-2 flex gap-2 border-t pt-2'>
                  <Popover open={confirmRemoveSelectedOpen} onOpenChange={setConfirmRemoveSelectedOpen}>
                    <PopoverTrigger asChild>
                      <Button type='button' variant='destructive' size='sm' className='flex-1' disabled={selectedKeysToRemove.size === 0}>
                        <Trash2 className='mr-1 h-4 w-4' />
                        {t('channels.dialogs.fields.apiKey.removeSelected', { count: selectedKeysToRemove.size })}
                      </Button>
                    </PopoverTrigger>
                    <PopoverContent className='w-80' align='end'>
                      <div className='flex flex-col gap-3'>
                        <p className='text-sm'>
                          {t('channels.dialogs.fields.apiKey.confirmRemoveSelected', { count: selectedKeysToRemove.size })}
                        </p>
                        <div className='flex justify-end gap-2'>
                          <Button size='sm' variant='outline' onClick={() => setConfirmRemoveSelectedOpen(false)}>
                            {t('common.buttons.cancel')}
                          </Button>
                          <Button size='sm' variant='destructive' onClick={() => removeApiKeys(Array.from(selectedKeysToRemove))}>
                            {t('common.buttons.confirm')}
                          </Button>
                        </div>
                      </div>
                    </PopoverContent>
                  </Popover>

                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    className='flex-1'
                    onClick={() => {
                      setSelectedKeysToRemove(new Set());
                      setConfirmRemoveSelectedOpen(false);
                      setConfirmRemoveKey(null);
                      setConfirmDisableKey(null);
                    }}
                    disabled={selectedKeysToRemove.size === 0}
                  >
                    {t('channels.dialogs.fields.apiKey.clearSelection')}
                  </Button>
                </div>
              </div>

              {/* Supported Models Panel Content */}
              <div
                className={`flex h-full min-h-0 flex-col transition-opacity duration-200 ${showSupportedModelsPanel ? 'opacity-100' : 'pointer-events-none absolute opacity-0'}`}
              >
                <div className='mb-3 flex items-center justify-between'>
                  <div className='flex items-center gap-2'>
                    <Button type='button' variant='ghost' size='sm' className='h-6 w-6 p-0' onClick={closeSupportedModelsPanel}>
                      <PanelLeft className='h-4 w-4' />
                    </Button>
                    <h3 className='text-sm font-semibold'>
                      {manualModels.length > 0
                        ? t('channels.dialogs.fields.supportedModels.allModelsWithManual', {
                            autoCount: Math.max(0, supportedModels.length - manualModels.length),
                            manualCount: manualModels.length,
                          })
                        : t('channels.dialogs.fields.supportedModels.allModels', { count: supportedModels.length })}
                    </h3>
                  </div>
                  <Popover open={showClearAllPopover} onOpenChange={setShowClearAllPopover}>
                    <PopoverTrigger asChild>
                      <Button type='button' variant='ghost' size='sm' className='h-6 w-6 p-0' disabled={supportedModels.length === 0}>
                        <X className='h-4 w-4' />
                      </Button>
                    </PopoverTrigger>
                    <PopoverContent className='border-destructive/50 bg-background w-80' align='end'>
                      <div className='space-y-3'>
                        <div className='space-y-1'>
                          <h4 className='leading-none font-medium'>{t('channels.dialogs.fields.supportedModels.clearAllTitle')}</h4>
                          <p className='text-muted-foreground text-sm'>
                            {t('channels.dialogs.fields.supportedModels.clearAllDescription', { count: supportedModels.length })}
                          </p>
                        </div>
                        <div className='flex justify-end gap-2'>
                          <Button type='button' variant='ghost' size='sm' onClick={() => setShowClearAllPopover(false)}>
                            {t('common.buttons.cancel')}
                          </Button>
                          <Button
                            type='button'
                            variant='destructive'
                            size='sm'
                            onClick={() => {
                              handleClearAllSupportedModels();
                              setShowClearAllPopover(false);
                            }}
                          >
                            {t('channels.dialogs.buttons.clearAll')}
                          </Button>
                        </div>
                      </div>
                    </PopoverContent>
                  </Popover>
                </div>

                {/* Search */}
                <div className='relative mb-3'>
                  <Search className='text-muted-foreground absolute top-1/2 left-2 h-4 w-4 -translate-y-1/2' />
                  <Input
                    placeholder={t('channels.modelPreview.search')}
                    value={supportedModelsSearch}
                    onChange={(e) => setSupportedModelsSearch(e.target.value)}
                    className='h-8 pl-8 text-sm'
                  />
                </div>

                {isEdit && onOpenModelMapping && channelPermissions.canWrite && (
                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    className='mb-3 shrink-0'
                    onClick={() => {
                      if (hasFormChanges || localSettingsSnapshot !== initialLocalSettings.current) {
                        setConfirmOpenModelMapping(true);
                      } else {
                        openModelMapping();
                      }
                    }}
                  >
                    {t('channels.modelPreview.openSettings')}
                  </Button>
                )}
                {modelPreview.isUpdating && (
                  <p role='status' className='text-muted-foreground mb-2 text-xs'>
                    {t('channels.modelPreview.loading')}
                  </p>
                )}
                {modelPreview.isError && (
                  <p role='alert' className='text-destructive mb-2 text-xs'>
                    {t('common.errors.loadFailed')}
                  </p>
                )}

                {/* Model List */}
                <div ref={supportedModelsParentRef} className='min-h-0 flex-1 overflow-auto pr-3'>
                  <div
                    style={{
                      height: `${supportedModelsVirtualizer.getTotalSize()}px`,
                      width: '100%',
                      position: 'relative',
                    }}
                  >
                    {supportedModelsVirtualizer.getVirtualItems().map((virtualItem) => {
                      const group = filteredSupportedModels[virtualItem.index];
                      const model = group.model;
                      return (
                        <div
                          key={virtualItem.key}
                          data-index={virtualItem.index}
                          ref={supportedModelsVirtualizer.measureElement}
                          style={{
                            position: 'absolute',
                            top: 0,
                            left: 0,
                            width: '100%',
                            transform: `translateY(${virtualItem.start}px)`,
                          }}
                        >
                          <SupportedModelItem model={model} isManual={isModelManual(model)} onRemove={() => removeModel(model)} />
                          {modelPreview.data && !modelPreview.isError && !modelPreview.isUpdating && <ChannelModelAliases group={group} />}
                        </div>
                      );
                    })}
                  </div>
                </div>
              </div>
            </div>
          </div>
          <DialogFooter pinned>
            <Button type='button' variant='outline' onClick={() => onOpenChange(false)}>
              {t('common.buttons.cancel')}
            </Button>
            <Button
              type='submit'
              form='channel-form'
              disabled={isSubmitting || supportedModels.length === 0}
              data-testid='channel-submit-button'
            >
              {isSubmitting
                ? isEdit
                  ? t('common.buttons.editing')
                  : t('common.buttons.creating')
                : isEdit
                  ? t('common.buttons.edit')
                  : t('common.buttons.create')}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={confirmOpenModelMapping}
        onOpenChange={setConfirmOpenModelMapping}
        title={t('channels.modelPreview.openSettings')}
        desc={t('channels.modelPreview.unsavedChanges')}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('channels.modelPreview.openSettings')}
        handleConfirm={() => {
          setConfirmOpenModelMapping(false);
          openModelMapping();
        }}
      />
    </>
  );
}
