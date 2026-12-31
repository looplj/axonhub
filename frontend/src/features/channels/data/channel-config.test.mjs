import assert from 'node:assert/strict';
import test from 'node:test';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

const dataDir = import.meta.dirname;
const srcRoot = join(dataDir, '..', '..', '..');

function read(relativePath) {
  return readFileSync(join(srcRoot, relativePath), 'utf8');
}

function parseLocale(locale) {
  return JSON.parse(read(`locales/${locale}/channels.json`));
}

test('Cline is available as a channel type in frontend schemas and configs', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');

  assert.match(schema, /channelTypeSchema[\s\S]*'cline'/, 'channelTypeSchema should accept cline');
  assert.match(channelsConfig, /cline:\s*{[\s\S]*channelType:\s*'cline'/, 'CHANNEL_CONFIGS should define cline');
  assert.match(channelsConfig, /cline:\s*{[\s\S]*baseURL:\s*'https:\/\/api\.cline\.bot\/api\/v1'/, 'Cline should use the documented API base URL');
  assert.match(channelsConfig, /cline:\s*{[\s\S]*apiFormat:\s*OPENAI_CHAT_COMPLETIONS/, 'Cline should use OpenAI Chat Completions in the UI');
  assert.match(channelsConfig, /CHANNEL_TYPE_TO_PROVIDER[\s\S]*cline:\s*'cline'/, 'Cline should map to the Cline provider');
  assert.match(providersConfig, /cline:\s*{[\s\S]*channelTypes:\s*\[\s*'cline'\s*\]/, 'PROVIDER_CONFIGS should expose a Cline provider');
});

test('Qiniu exposes OpenAI and Anthropic channel variants after AtlasCloud', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');

  assert.match(schema, /channelTypeSchema[\s\S]*'qiniu'[\s\S]*'qiniu_anthropic'/);
  assert.match(channelsConfig, /qiniu:\s*{[\s\S]*baseURL:\s*'https:\/\/api\.qnaigc\.com\/v1'[\s\S]*apiFormat:\s*OPENAI_CHAT_COMPLETIONS/);
  assert.match(channelsConfig, /qiniu_anthropic:\s*{[\s\S]*baseURL:\s*'https:\/\/api\.qnaigc\.com'[\s\S]*apiFormat:\s*ANTHROPIC_MESSAGES/);
  assert.match(providersConfig, /qiniu:\s*{[\s\S]*channelTypes:\s*\[\s*'qiniu_anthropic',\s*'qiniu'\s*\]/);
  assert.ok(channelsConfig.indexOf('atlascloud:') < channelsConfig.indexOf('qiniu:'));
  assert.ok(providersConfig.indexOf('atlascloud:') < providersConfig.indexOf('qiniu:'));
});

test('Fenno exposes a third-party Codex channel', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');

  assert.match(schema, /channelTypeSchema[\s\S]*'fenno'/);
  assert.match(channelsConfig, /fenno:\s*{[\s\S]*baseURL:\s*'https:\/\/api\.fenno\.ai'[\s\S]*apiFormat:\s*OPENAI_RESPONSES[\s\S]*icon:\s*FennoIcon/);
  assert.match(channelsConfig, /fenno:\s*{[\s\S]*color:\s*'bg-\[#EEF2FF\] text-\[#3155C6\] border-\[#C7D2FE\]'/);
  assert.match(providersConfig, /fenno:\s*{[\s\S]*icon:\s*FennoIcon[\s\S]*channelTypes:\s*\[\s*'fenno'\s*\]/);
  const fennoIcon = read('features/channels/components/fenno-icon.tsx');
  assert.match(fennoIcon, /@\/assets\/fenno-icon\.webp/);
  assert.doesNotMatch(fennoIcon, /https?:\/\//);
  assert.ok(existsSync(join(srcRoot, 'assets/fenno-icon.webp')));
  assert.ok(channelsConfig.indexOf('qiniu_anthropic:') < channelsConfig.indexOf('fenno:'));
  assert.ok(providersConfig.indexOf('qiniu:') < providersConfig.indexOf('fenno:'));
});

test('Bailian exposes native Responses with the officially documented fully compatible models', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');

  assert.match(schema, /channelTypeSchema[\s\S]*'bailian_responses'/);
  assert.match(
    channelsConfig,
    /bailian_responses:\s*{[\s\S]*baseURL:\s*'https:\/\/dashscope\.aliyuncs\.com\/compatible-mode\/v1'[\s\S]*apiFormat:\s*OPENAI_RESPONSES/
  );
  assert.match(providersConfig, /bailian:\s*{[\s\S]*channelTypes:\s*\[\s*'bailian',\s*'bailian_anthropic',\s*'bailian_responses'\s*\]/);

  const configBlock = channelsConfig.match(/bailian_responses:\s*{([\s\S]*?)\n  },\n  bailian_anthropic:/)?.[1] ?? '';
  const modelsBlock = configBlock.match(/defaultModels:\s*\[([\s\S]*?)\]/)?.[1] ?? '';
  const models = [...modelsBlock.matchAll(/'([^']+)'/g)].map((match) => match[1]);
  assert.deepEqual(models, [
    'qwen3.8-max',
    'qwen3.8-max-0902',
    'qwen3.8-flash',
    'qwen3.8-2.4t-a95b',
    'qwen3.8-27b',
    'qwen3.8-omni-flash',
    'qwen3.7-max',
    'qwen3.7-max-2026-05-20',
    'qwen3.7-max-2026-06-08',
    'qwen3.7-max-2026-05-17',
    'qwen3.7-max-preview',
    'qwen3-max',
    'qwen3-max-2026-01-23',
    'qwen3.7-plus',
    'qwen3.7-plus-2026-05-26',
    'qwen3.6-plus',
    'qwen3.6-plus-2026-04-02',
    'qwen3.5-plus',
    'qwen3.5-plus-2026-04-20',
    'qwen3.5-plus-2026-02-15',
    'qwen3.7-flash',
    'qwen3.7-flash-2026-07-15',
    'qwen3.6-flash',
    'qwen3.6-flash-2026-04-16',
    'qwen3.5-flash',
    'qwen3.5-flash-2026-02-23',
    'qwen3.6-35b-a3b',
    'qwen3.5-397b-a17b',
    'qwen3.5-122b-a10b',
    'qwen3.5-27b',
    'qwen3.5-35b-a3b',
    'deepseek-v4.1-flash',
    'deepseek-v4-pro',
    'deepseek-v4-pro-0813',
    'deepseek-v4-flash',
    'deepseek-v4-flash-0731',
    'glm-5.3',
    'glm-5.2',
    'kimi-k3',
  ]);

  const en = parseLocale('en');
  const zh = parseLocale('zh-CN');
  assert.equal(en['channels.types.bailian_responses'], 'Bailian (Responses)');
  assert.equal(zh['channels.types.bailian_responses'], '百炼 (Responses)');
});

test('OpenCode Console exposes OpenAI, Responses, and Anthropic channel variants', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');

  for (const type of ['opencode', 'opencode_responses', 'opencode_anthropic']) {
    assert.match(schema, new RegExp(`'${type}'`), `channelTypeSchema should accept ${type}`);
    assert.match(channelsConfig, new RegExp(`${type}:\\s*{`), `CHANNEL_CONFIGS should define ${type}`);
    assert.match(providersConfig, new RegExp(`channelTypes:.*'${type}'`), `PROVIDER_CONFIGS should group ${type}`);
  }
  assert.match(
    channelsConfig,
    /opencode:\s*{[\s\S]*baseURL:\s*'https:\/\/opencode\.ai\/inference\/openai\/v1'[\s\S]*apiFormat:\s*OPENAI_CHAT_COMPLETIONS/
  );
  assert.match(
    channelsConfig,
    /opencode_responses:\s*{[\s\S]*baseURL:\s*'https:\/\/opencode\.ai\/inference\/openai\/v1'[\s\S]*apiFormat:\s*OPENAI_RESPONSES/
  );
  assert.match(
    channelsConfig,
    /opencode_anthropic:\s*{[\s\S]*baseURL:\s*'https:\/\/opencode\.ai\/inference\/anthropic'[\s\S]*apiFormat:\s*ANTHROPIC_MESSAGES/
  );
  assert.match(
    channelsConfig,
    /CHANNEL_TYPE_TO_PROVIDER[\s\S]*opencode:\s*'opencode'[\s\S]*opencode_responses:\s*'opencode'[\s\S]*opencode_anthropic:\s*'opencode'/
  );
  assert.match(
    providersConfig,
    /opencode:\s*{[\s\S]*provider:\s*'opencode'[\s\S]*channelTypes:\s*\[\s*'opencode',\s*'opencode_responses',\s*'opencode_anthropic'\s*\]/
  );

  for (const locale of ['en', 'zh-CN']) {
    const messages = parseLocale(locale);
    assert.equal(messages['channels.types.opencode'], 'OpenCode Console');
    assert.equal(messages['channels.providers.opencode'], 'OpenCode Console');
    assert.match(messages['channels.dialogs.bulkImport.supportedTypes'], /opencode, opencode_responses, opencode_anthropic/);
  }
});

test('Cline has localized channel and provider labels', () => {
  for (const locale of ['en', 'zh-CN']) {
    const messages = parseLocale(locale);

    assert.equal(messages['channels.types.cline'], 'Cline');
    assert.equal(messages['channels.providers.cline'], 'Cline');
  }
});

test('xAI subscription is exposed as an OAuth Responses channel', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');
  const channelColumns = read('features/channels/components/channels-columns.tsx');

  assert.match(schema, /channelTypeSchema[\s\S]*'xai_subscription'/);
  assert.equal((schema.match(/data\.type === 'xai_subscription'/g) ?? []).length, 1, 'create schema should validate xAI OAuth credentials');
  assert.match(schema, /effectiveType === 'xai_subscription'/, 'update schema should validate xAI OAuth credentials');
  assert.match(
    schema,
    /requiresJSON\s*=\s*isCopilot\s*\|\|\s*type\s*===\s*'xai_subscription'[\s\S]*if\s*\(requiresJSON\s*&&\s*!apiKey\.trim\(\)\.startsWith\('\{'\)\)/,
    'xAI subscription should reject a plain API key before the generic JSON early return'
  );
  assert.match(
    channelsConfig,
    /xai_subscription:\s*{[\s\S]*baseURL:\s*'https:\/\/cli-chat-proxy\.grok\.com\/v1'[\s\S]*apiFormat:\s*OPENAI_RESPONSES/
  );
  assert.match(providersConfig, /xai_subscription:\s*{[\s\S]*channelTypes:\s*\[\s*'xai_subscription'\s*\]/);
  assert.match(
    channelColumns,
    /channel\.type !== 'xai_subscription'\s*&&\s*\([\s\S]*setOpen\('endpoints'\)/,
    'xAI subscription channels should not expose an endpoint editor that the server rejects'
  );
});

test('channel table shows normalized provider quota for any channel type', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsData = read('features/channels/data/channels.ts');
  const channelColumns = read('features/channels/components/channels-columns.tsx');

  assert.match(schema, /providerQuotaStatus:\s*providerQuotaStatusSchema\.optional\(\)\.nullable\(\)/);
  assert.match(
    channelsData,
    /providerQuotaStatus\s*\{[\s\S]*status[\s\S]*quotaData[\s\S]*providerType[\s\S]*\}/,
    'channel list query should load the persisted provider quota status'
  );
  assert.doesNotMatch(channelColumns, /OAUTH_CHANNEL_TYPES/, 'quota rendering must not use an OAuth channel type allowlist');
  assert.match(channelColumns, /100\s*-\s*usageRatio\s*\*\s*100/, 'the table should display remaining quota percentage');
  assert.match(channelColumns, /QUOTA_VISIBLE_LIMIT\s*=\s*5/, 'quota cells should initially show at most five rows');
  assert.match(channelColumns, /isExpanded\s*\?\s*limits\s*:\s*limits\.slice\(0,\s*QUOTA_VISIBLE_LIMIT\)/);
  assert.match(channelColumns, /channels\.quota\.expand/);
  assert.match(channelColumns, /channels\.quota\.collapse/);
  assert.match(channelColumns, /parseQuotaLimits/, 'the table should consume the shared normalized-limit parser');
  assert.doesNotMatch(channelColumns, /data\.billing|data\.windows|data\.models|data\.rate_limit/, 'the table must not parse raw provider payloads');
});

test('quota selection follows quota column visibility and preserves normalized fields', () => {
  const channelsData = read('features/channels/data/channels.ts');
  const channelIndex = read('features/channels/index.tsx');
  const channelColumns = read('features/channels/components/channels-columns.tsx');
  const enSystem = JSON.parse(read('locales/en/system.json'));
  const zhSystem = JSON.parse(read('locales/zh-CN/system.json'));

  assert.match(channelsData, /providerQuotaStatus\s*\{[\s\S]*status[\s\S]*nextResetAt[\s\S]*ready[\s\S]*quotaData[\s\S]*providerType[\s\S]*accountKey[\s\S]*\}/);
  assert.match(
    channelsData,
    /isChannelColumnVisible\(columnVisibility, 'quota'\)\s*\?\s*CHANNEL_QUERY_QUOTA_SELECTION\s*:\s*''/,
    'hiding quota must remove only the quota selection'
  );
  assert.match(channelsData, /const \{ columnVisibility, \.\.\.queryInput \} = variables \?\? \{\};/);
  assert.match(channelsData, /channelListColumnVisibilitySchema\s*=\s*z\.record\(z\.string\(\),\s*z\.boolean\(\)\)/);
  assert.match(channelIndex, /parseChannelColumnVisibility\(JSON\.parse\(stored\)\)/, 'persisted column state must be parsed as boolean visibility');
  assert.match(channelColumns, /quotaWindowLabel\(limit\.window,\s*t\)/, 'window labels should use the active locale');
  assert.equal(enSystem['quota.window.5h'], '5h window');
  assert.equal(enSystem['quota.window.7d'], '7d window');
  assert.equal(enSystem['quota.window.cycle'], 'Cycle window');
  assert.equal(zhSystem['quota.window.5h'], '5小时窗口');
  assert.equal(zhSystem['quota.window.7d'], '7天窗口');
  assert.equal(zhSystem['quota.window.cycle'], '周期窗口');
  assert.equal(enSystem['quota.window.search_hourly'], 'Search · hourly');
  assert.equal(zhSystem['quota.window.search_hourly'], '搜索 · 每小时');
  assert.equal(enSystem['quota.label.search_requests'], 'Search requests');
  assert.equal(zhSystem['quota.label.search_requests'], '搜索请求');
});

test('filter-only model column stays hidden while model filtering remains configured', () => {
  const channelsData = read('features/channels/data/channels.ts');
  const channelColumns = read('features/channels/components/channels-columns.tsx');
  const channelsConfig = read('features/channels/data/config_channels.ts');

  assert.match(channelsData, /DEFAULT_CHANNEL_COLUMN_VISIBILITY[\s\S]*model:\s*false/);
  assert.match(channelsData, /\.\.\.parsed\.data,\s*model:\s*false/);
  assert.match(
    channelColumns,
    /id:\s*'model'[\s\S]*?accessorFn:\s*\(\)\s*=>\s*''[\s\S]*?header:\s*\(\)\s*=>\s*null[\s\S]*?cell:\s*\(\)\s*=>\s*null[\s\S]*?filterFn:\s*\(\)\s*=>\s*true[\s\S]*?enableColumnFilter:\s*false[\s\S]*?enableGlobalFilter:\s*false/,
    'the virtual model column must render nothing while keeping its server-side filtering hooks'
  );
  assert.match(channelsConfig, /zenmux_gemini:\s*\{[\s\S]*icon:\s*ZenMux/);
});

test('ZenMux quota schema accepts all channel variants without row grouping', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsData = read('features/channels/data/channels.ts');

  for (const type of ['zenmux', 'zenmux_responses', 'zenmux_anthropic', 'zenmux_gemini', 'zenmux_video']) {
    assert.match(schema, new RegExp(`'${type}'`), `channel schema should accept ${type}`);
  }
  assert.match(schema, /providerQuotaStatusSchema[\s\S]*quotaData:\s*z\.record\(z\.string\(\),\s*z\.unknown\(\)\)/);
  assert.doesNotMatch(channelsData, /accountKey[\s\S]*(?:group|dedup|unique)/i, 'channel query must not deduplicate shared quota accounts');
});

test('channel proxy connection reuse setting is submitted, echoed, and localized', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsData = read('features/channels/data/channels.ts');
  const proxyDialog = read('features/channels/components/channels-proxy-dialog.tsx');

  assert.match(
    schema,
    /proxyConfigSchema[\s\S]*disableConnectionReuse:\s*z\.boolean\(\)\.optional\(\)/,
    'ProxyConfig schema should accept disableConnectionReuse'
  );

  const proxySelections = channelsData.match(/proxy\s*\{[\s\S]*?\}/g) ?? [];
  assert.equal(proxySelections.length, 6, 'all channel proxy selections should be covered by this assertion');
  for (const selection of proxySelections) {
    assert.match(selection, /disableConnectionReuse/, 'channel proxy queries should echo disableConnectionReuse');
  }
  assert.match(channelsData, /proxy\?:\s*ProxyConfig;/, 'channel test input should use the shared ProxyConfig type');

  assert.match(proxyDialog, /name='disableConnectionReuse'/, 'proxy dialog should render the connection reuse switch');
  const submitSection = proxyDialog.slice(proxyDialog.indexOf('const onSubmit'), proxyDialog.indexOf('const handleTest'));
  const testSection = proxyDialog.slice(proxyDialog.indexOf('const handleTest'), proxyDialog.indexOf('return ('));
  assert.match(
    submitSection,
    /const proxyConfig[\s\S]*disableConnectionReuse:\s*values\.disableConnectionReuse/,
    'channel save payload should send disableConnectionReuse'
  );
  assert.match(
    testSection,
    /const proxyConfig[\s\S]*disableConnectionReuse:\s*values\.disableConnectionReuse/,
    'channel test payload should send disableConnectionReuse'
  );
  const presetPayload = submitSection.match(/saveProxyPreset\.mutate\(\{[\s\S]*?\}\);/)?.[0] ?? '';
  assert.doesNotMatch(presetPayload, /disableConnectionReuse/, 'proxy presets should remain address and credential only');
  assert.match(
    proxyDialog,
    /channels\.dialogs\.proxy\.fields\.disableConnectionReuse\.description/,
    'proxy dialog should render the explanatory text below the option'
  );

  const en = parseLocale('en');
  assert.equal(en['channels.dialogs.proxy.fields.disableConnectionReuse.label'], 'Use a new proxy connection for every request');
  assert.equal(
    en['channels.dialogs.proxy.fields.disableConnectionReuse.description'],
    'Enable this for proxy pools such as Resin that rotate nodes per connection. Each request will create a new proxy connection, increasing CONNECT and TLS handshake overhead.'
  );

  const zh = parseLocale('zh-CN');
  assert.equal(zh['channels.dialogs.proxy.fields.disableConnectionReuse.label'], '每次请求使用新的代理连接');
  assert.equal(
    zh['channels.dialogs.proxy.fields.disableConnectionReuse.description'],
    '适用于 Resin 等按连接切换节点的代理池。开启后每个请求都会重新建立代理连接，并增加 CONNECT 与 TLS 握手开销。'
  );
});
test('Command Code exposes OpenAI and Anthropic channel variants with shared base URL', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');
  const systemQuotas = read('features/system/data/quotas.ts');
  const dialog = read('features/channels/components/channels-action-dialog.tsx');

  assert.match(schema, /channelTypeSchema[\s\S]*'commandcode'[\s\S]*'commandcode_anthropic'/);
  assert.match(
    schema,
    /commandCodeQuotaSettingsSchema[\s\S]*authCookie:[\s\S]*z\.string\(\)\.optional\(\)\.nullable\(\)/,
    'schema should model the Command Code quota cookie'
  );
  assert.match(schema, /channelSettingsSchema[\s\S]*providerQuota:[\s\S]*channelProviderQuotaSettingsSchema/);
  assert.match(
    channelsConfig,
    /commandcode:\s*{[\s\S]*?channelType:\s*'commandcode'[\s\S]*?baseURL:\s*'https:\/\/api\.commandcode\.ai\/provider\/v1'[\s\S]*?defaultModels:\s*\[\][\s\S]*?apiFormat:\s*OPENAI_CHAT_COMPLETIONS,/,
    'commandcode should use the shared base URL with OpenAI chat completions and no static models'
  );
  assert.match(
    channelsConfig,
    /commandcode_anthropic:\s*{[\s\S]*?channelType:\s*'commandcode_anthropic'[\s\S]*?baseURL:\s*'https:\/\/api\.commandcode\.ai\/provider\/v1'[\s\S]*?defaultModels:\s*\[\][\s\S]*?apiFormat:\s*ANTHROPIC_MESSAGES,/,
    'commandcode_anthropic should use the shared base URL with Anthropic messages and no static models'
  );
  assert.match(channelsConfig, /CHANNEL_TYPE_TO_PROVIDER[\s\S]*commandcode_anthropic:\s*'commandcode'/);
  assert.match(
    providersConfig,
    /commandcode:\s*{[\s\S]*channelTypes:\s*\[\s*'commandcode',\s*'commandcode_anthropic'\s*\]/,
    'PROVIDER_CONFIGS should group both Command Code channel types'
  );
  assert.match(
    systemQuotas,
    /type:\s*'commandcode'\s*\|\s*'commandcode_anthropic';[\s\S]*quotaData: ProviderCommandCodeQuotaData/,
    'quota parsing should type Command Code channels with ProviderCommandCodeQuotaData'
  );
  assert.match(
    dialog,
    /settings\.providerQuota\.commandCode\.authCookie/,
    'the channel dialog should bind the quota cookie input to settings.providerQuota.commandCode.authCookie'
  );
});

test('Command Code has localized channel, provider, cookie field, and quota labels', () => {
  for (const locale of ['en', 'zh-CN']) {
    const channels = parseLocale(locale);
    const system = JSON.parse(read(`locales/${locale}/system.json`));

    assert.equal(channels['channels.types.commandcode'], 'Command Code');
    assert.equal(channels['channels.providers.commandcode'], 'Command Code');
    assert.ok(channels['channels.types.commandcode_anthropic']);
    assert.ok(channels['channels.dialogs.fields.commandCodeQuota.authCookie.placeholder'].includes('__Secure-commandcode_prod_.session_token'));
    assert.ok(channels['channels.dialogs.fields.commandCodeQuota.authCookie.description']);
    assert.ok(system['quota.label.commandcode.top_up']);
    assert.ok(system['quota.label.commandcode.no_windows']);
    assert.ok(system['system.quota.collection.providers.commandcode']);
  }
});

test('Ollama exposes OpenAI and Anthropic channel variants with a quota cookie field', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');
  const systemQuotas = read('features/system/data/quotas.ts');
  const dialog = read('features/channels/components/channels-action-dialog.tsx');

  assert.match(schema, /channelTypeSchema[\s\S]*'ollama'[\s\S]*'ollama_anthropic'/);
  assert.match(
    schema,
    /ollamaQuotaSettingsSchema[\s\S]*authCookie:[\s\S]*z\.string\(\)\.optional\(\)\.nullable\(\)/,
    'schema should model the Ollama quota cookie'
  );
  assert.match(channelsConfig, /CHANNEL_TYPE_TO_PROVIDER[\s\S]*ollama_anthropic:\s*'ollama'/);
  assert.match(
    providersConfig,
    /ollama:\s*{[\s\S]*channelTypes:\s*\[\s*'ollama',\s*'ollama_anthropic'\s*\]/,
    'PROVIDER_CONFIGS should group both Ollama channel types'
  );
  assert.match(
    systemQuotas,
    /type:\s*'ollama'\s*\|\s*'ollama_anthropic';[\s\S]*quotaData: ProviderOllamaQuotaData/,
    'quota parsing should type Ollama channels with ProviderOllamaQuotaData'
  );
  assert.match(
    dialog,
    /settings\.providerQuota\.ollama\.authCookie/,
    'the channel dialog should bind the quota cookie input to settings.providerQuota.ollama.authCookie'
  );
});

test('Cloudflare Workers AI is available as a channel type in frontend schemas and configs', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');
  const protocolOptions = read('features/channels/data/protocol-options.ts');

  assert.match(schema, /channelTypeSchema[\s\S]*'cloudflare'/, 'channelTypeSchema should accept cloudflare');
  assert.match(
    channelsConfig,
    /cloudflare:\s*{[\s\S]*?channelType:\s*'cloudflare'[\s\S]*?baseURL:\s*'https:\/\/api\.cloudflare\.com\/client\/v4\/accounts\/<account_id>\/ai'[\s\S]*?apiFormat:\s*OPENAI_CHAT_COMPLETIONS,/,
    'Cloudflare should use the account-scoped Workers AI base URL with OpenAI chat completions'
  );
  assert.match(
    channelsConfig,
    /CHANNEL_TYPE_TO_PROVIDER[\s\S]*cloudflare:\s*'cloudflare'/,
    'Cloudflare should map to the Cloudflare provider'
  );
  assert.match(
    providersConfig,
    /cloudflare:\s*{[\s\S]*?channelTypes:\s*\[\s*'cloudflare'\s*\]/,
    'PROVIDER_CONFIGS should expose a Cloudflare provider'
  );
  assert.match(
    protocolOptions,
    /systemOneCompatibleChannelTypes:[\s\S]*'cloudflare'/,
    'Cloudflare should be included among channels with configurable System One endpoints'
  );
  assert.match(
    schema,
    /Replace placeholders such as <account_id> with real values/,
    'the channel base URL should reject unresolved placeholders'
  );
  assert.doesNotMatch(
    channelsConfig,
    /@cf\/cloudflare\/clef/,
    'Cloudflare default models must be servable by the default endpoints'
  );
});

test('Cloudflare has localized channel and provider labels', () => {
  for (const locale of ['en', 'zh-CN']) {
    const channels = parseLocale(locale);

    assert.equal(channels['channels.types.cloudflare'], 'Cloudflare');
    assert.equal(channels['channels.providers.cloudflare'], 'Cloudflare');
  }
});

test('QuickSilver Pro exposes OpenAI and Anthropic channel variants', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');

  for (const type of ['quicksilverpro', 'quicksilverpro_anthropic']) {
    assert.match(schema, new RegExp(`channelTypeSchema[\\s\\S]*'${type}'`), `channelTypeSchema should accept ${type}`);
    assert.match(
      channelsConfig,
      new RegExp(`CHANNEL_TYPE_TO_PROVIDER[\\s\\S]*${type}:\\s*'quicksilverpro'`),
      `${type} should map to the QuickSilver Pro provider`
    );
  }
  assert.match(
    channelsConfig,
    /quicksilverpro:\s*{[\s\S]*?baseURL:\s*'https:\/\/api\.quicksilverpro\.io\/v1'[\s\S]*?apiFormat:\s*OPENAI_CHAT_COMPLETIONS,/
  );
  assert.match(
    channelsConfig,
    /quicksilverpro_anthropic:\s*{[\s\S]*?baseURL:\s*'https:\/\/api\.quicksilverpro\.io'[\s\S]*?apiFormat:\s*ANTHROPIC_MESSAGES,/
  );
  assert.match(providersConfig, /quicksilverpro:\s*{[\s\S]*?channelTypes:\s*\[\s*'quicksilverpro',\s*'quicksilverpro_anthropic'\s*\]/);

  for (const locale of ['en', 'zh-CN']) {
    const channels = parseLocale(locale);

    assert.equal(channels['channels.types.quicksilverpro'], 'QuickSilver Pro');
    assert.match(channels['channels.types.quicksilverpro_anthropic'], /^QuickSilver Pro.*Anthropic/);
    assert.equal(channels['channels.providers.quicksilverpro'], 'QuickSilver Pro');
  }
});

test('Mistral Studio and Mistral Vibe are available as channel types in frontend schemas, configs, and locales', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const providersConfig = read('features/channels/data/config_providers.ts');
  const protocolOptions = read('features/channels/data/protocol-options.ts');

  for (const type of ['mistral_studio', 'mistral_vibe']) {
    assert.match(schema, new RegExp(`channelTypeSchema[\\s\\S]*'${type}'`), `channelTypeSchema should accept ${type}`);
    assert.match(
      channelsConfig,
      new RegExp(`${type}:\\s*\\{[\\s\\S]*?channelType:\\s*'${type}'[\\s\\S]*?baseURL:\\s*'https:\\/\\/api\\.mistral\\.ai\\/v1'[\\s\\S]*?apiFormat:\\s*OPENAI_CHAT_COMPLETIONS,`),
      `${type} should use the official API base URL with OpenAI chat completions`
    );
    assert.match(
      channelsConfig,
      new RegExp(`CHANNEL_TYPE_TO_PROVIDER[\\s\\S]*${type}:\\s*'${type}'`),
      `${type} should map to its own provider`
    );
    assert.match(
      providersConfig,
      new RegExp(`${type}:\\s*\\{[\\s\\S]*?channelTypes:\\s*\\[\\s*'${type}'\\s*\\]`),
      `PROVIDER_CONFIGS should expose ${type}`
    );
    assert.match(
      protocolOptions,
      new RegExp(`systemOneCompatibleChannelTypes:[\\s\\S]*'${type}'`),
      `${type} should be included among channels with configurable System One endpoints`
    );
  }
  assert.doesNotMatch(schema, /'mistral'/, 'legacy mistral channel type should be replaced');

  for (const locale of ['en', 'zh-CN']) {
    const channels = parseLocale(locale);

    assert.equal(channels['channels.types.mistral_studio'], 'Mistral Studio');
    assert.equal(channels['channels.providers.mistral_studio'], 'Mistral Studio');
    assert.equal(channels['channels.types.mistral_vibe'], 'Mistral Vibe');
    assert.equal(channels['channels.providers.mistral_vibe'], 'Mistral Vibe');
  }
});

test('Ollama has localized channel, provider, and cookie-field labels', () => {
  for (const locale of ['en', 'zh-CN']) {
    const channels = parseLocale(locale);

    assert.equal(channels['channels.types.ollama'], 'Ollama');
    assert.equal(channels['channels.providers.ollama'], 'Ollama');
    assert.ok(channels['channels.types.ollama_anthropic']);
    assert.ok(channels['channels.dialogs.fields.ollamaQuota.authCookie.placeholder'].includes('__Secure-session'));
    assert.ok(channels['channels.dialogs.fields.ollamaQuota.authCookie.description']);
  }
});

test('Anthropic channel defaults do not preload retiring Claude models', () => {
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const retiring = new Set(['claude-sonnet-4-5', 'claude-opus-4-5']);

  for (const key of ['anthropic', 'claudecode']) {
    const block = channelsConfig.match(new RegExp(`\\n  ${key}: {([\\s\\S]*?)\\n  },`))?.[1] ?? '';
    const modelsBlock = block.match(/defaultModels:\s*\[([\s\S]*?)\]/)?.[1] ?? '';
    const models = [...modelsBlock.matchAll(/'([^']+)'/g)].map((match) => match[1]);
    assert.ok(models.length > 0, `${key} should define default models`);
    assert.deepEqual(
      models.filter((model) => retiring.has(model)),
      [],
      `${key} defaults should not include retiring models`
    );
  }
});

test('Gemini channels default to current models, not the retired 2.5 family', () => {
  const channelsConfig = read('features/channels/data/config_channels.ts');

  for (const channel of ['gemini_openai', 'gemini', 'gemini_vertex']) {
    const match = channelsConfig.match(new RegExp(`\\n  ${channel}: {[\\s\\S]*?defaultModels: \\[([^\\]]*)\\]`));
    assert.ok(match, `${channel} should define defaultModels`);
    assert.doesNotMatch(match[1], /gemini-2\.5/, `${channel} should not default to retired gemini-2.5 models`);
    assert.match(match[1], /gemini-3\.1-pro-preview/);
    assert.match(match[1], /gemini-3\.8-flash/);
  }
});

test('OpenAI and ZenMux Gemini channels default to current models, not retired ones', () => {
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const defaultsOf = (channel) => {
    const match = channelsConfig.match(new RegExp(`\\n  ${channel}: {[\\s\\S]*?defaultModels: \\[([^\\]]*)\\]`));
    assert.ok(match, `${channel} should define defaultModels`);
    return match[1];
  };

  for (const channel of ['openai', 'openai_responses']) {
    const models = defaultsOf(channel);
    assert.doesNotMatch(models, /'gpt-4o|'gpt-5'|'gpt-5\.1'/, `${channel} should not default to retired OpenAI models`);
    assert.match(models, /gpt-5\.6-sol/);
  }

  assert.doesNotMatch(defaultsOf('zenmux_gemini'), /gemini-2\.5/);
  assert.match(defaultsOf('zenmux_gemini'), /gemini-3\.1-pro-preview/);
});

test('Claude, ZenMux, AiHubMix and OpenRouter channels default to current models, not retired ones', () => {
  const channelsConfig = read('features/channels/data/config_channels.ts');
  const defaultsOf = (channel) => {
    const match = channelsConfig.match(new RegExp(`\\n  ${channel}: {[\\s\\S]*?defaultModels: (\\[[^\\]]*\\]|[A-Z_]+)`));
    assert.ok(match, `${channel} should define defaultModels`);
    return match[1];
  };

  assert.match(defaultsOf('anthropic_aws'), /anthropic\.claude-opus-5-5/);
  assert.doesNotMatch(defaultsOf('anthropic_aws'), /claude-(opus-4|sonnet-4|3-)/);
  assert.match(defaultsOf('anthropic_gcp'), /'claude-opus-5-5'/);
  assert.doesNotMatch(defaultsOf('anthropic_gcp'), /claude-(opus-4|sonnet-4|3-)/);

  for (const channel of ['zenmux', 'zenmux_responses']) {
    assert.doesNotMatch(defaultsOf(channel), /gpt-5'/, `${channel} should not default to retiring gpt-5`);
    assert.match(defaultsOf(channel), /openai\/gpt-5\.6-sol/);
  }
  for (const channel of ['zenmux', 'zenmux_anthropic']) {
    assert.doesNotMatch(defaultsOf(channel), /claude-sonnet-4/);
  }

  assert.doesNotMatch(defaultsOf('aihubmix_anthropic'), /claude-sonnet-4|gpt-4o/);
  assert.doesNotMatch(defaultsOf('aihubmix'), /claude-sonnet-4|gpt-4o|'gemini-3-(pro|flash)'|DeepSeek-V3\.2-Exp|Kimi-K2-0905/);
  assert.match(defaultsOf('aihubmix'), /'gemini-3\.8-flash'/);
  assert.doesNotMatch(defaultsOf('aihubmix'), /gemini-3\.6-flash/);
  assert.match(defaultsOf('aihubmix'), /'claude-sonnet-5-5'/);
  assert.match(defaultsOf('aihubmix'), /'gpt-5\.6-sol'/);
  assert.doesNotMatch(defaultsOf('aihubmix_anthropic'), /gemini-3-pro|DeepSeek-V3\.2-Exp/);

  assert.doesNotMatch(defaultsOf('openrouter'), /claude-(opus|sonnet)-4'|kimi-k2:free/);
  assert.match(defaultsOf('openrouter'), /anthropic\/claude-opus-5\.5/);
  assert.match(defaultsOf('openrouter'), /anthropic\/claude-sonnet-5\.5/);
});

test('Image pruning transform options are wired across schema, GraphQL queries, dialog, and locales for all channels', () => {
  const schema = read('features/channels/data/schema.ts');
  const channelsGql = read('features/channels/data/channels.ts');
  const dialog = read('features/channels/components/channels-transform-options-dialog.tsx');
  const en = parseLocale('en');
  const zh = parseLocale('zh-CN');

  assert.match(schema, /transformOptionsSchema[\s\S]*maxImages:\s*z\.number\(\)\.int\(\)\.positive\(\)\.nullish\(\)/);
  assert.match(schema, /transformOptionsSchema[\s\S]*imagePruneBatchSize:\s*z\.number\(\)\.int\(\)\.positive\(\)\.nullish\(\)/);

  const transformOptionBlocks = [...channelsGql.matchAll(/transformOptions\s*\{([\s\S]*?)\n\s*\}/g)];
  assert.ok(transformOptionBlocks.length >= 7, 'expected all channel GraphQL operations to select transformOptions');
  for (const [, block] of transformOptionBlocks) {
    assert.match(block, /\bmaxImages\b/, 'every transformOptions GraphQL selection must include maxImages');
    assert.match(block, /\bimagePruneBatchSize\b/, 'every transformOptions GraphQL selection must include imagePruneBatchSize');
  }

  assert.doesNotMatch(dialog, /currentRow\.type === 'mistral(?:_studio|_vibe)?'/);
  assert.match(dialog, /name='maxImages'/);
  assert.match(dialog, /name='imagePruneBatchSize'/);

  const keys = [
    'channels.dialogs.fields.transformOptions.maxImages.label',
    'channels.dialogs.fields.transformOptions.maxImages.placeholder',
    'channels.dialogs.fields.transformOptions.maxImages.description',
    'channels.dialogs.fields.transformOptions.maxImages.invalid',
    'channels.dialogs.fields.transformOptions.imagePruneBatchSize.label',
    'channels.dialogs.fields.transformOptions.imagePruneBatchSize.placeholder',
    'channels.dialogs.fields.transformOptions.imagePruneBatchSize.description',
    'channels.dialogs.fields.transformOptions.imagePruneBatchSize.invalid',
    'channels.dialogs.fields.transformOptions.imagePruneBatchSize.exceedsMax',
  ];
  for (const key of keys) {
    assert.ok(typeof en[key] === 'string' && en[key].trim().length > 0, `en missing ${key}`);
    assert.ok(typeof zh[key] === 'string' && zh[key].trim().length > 0, `zh-CN missing ${key}`);
  }
});
