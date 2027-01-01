// 职责: 按供应商分组渠道类型，并提供供应商图标与配色。
// 关联文件:
//   frontend/src/features/channels/data/config_channels.ts
//   frontend/src/features/channels/data/schema.ts
//   frontend/src/locales/en/channels.json
//   frontend/src/locales/zh-CN/channels.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
import type { ComponentType } from 'react';
import {
  OpenAI,
  Anthropic,
  Cline,
  Mistral,
  Google,
  DeepSeek,
  Doubao,
  Moonshot,
  Zhipu,
  OpenRouter,
  ZenMux,
  XAI,
  Volcengine,
  SiliconCloud,
  PPIO,
  ZAI,
  LongCat,
  Minimax,
  BurnCloud,
  Vercel,
  ModelScope,
  Bailian,
  Jina,
  DeepInfra,
  Github,
  AiHubMix,
  Cerebras,
  Claude,
  Qiniu,
  XiaomiMiMo,
  Fireworks,
  Ollama,
  OpenCode,
  Groq,
  Cloudflare,
} from '@lobehub/icons';
import { AtlasCloudIcon } from '../components/atlas-cloud-icon';
import { CommandCodeIcon } from '../components/commandcode-icon';
import { EvolinkIcon } from '../components/evolink-icon';
import { FennoIcon } from '../components/fenno-icon';
import { QuickSilverProIcon } from '../components/quicksilverpro-icon';
import { TypeSafeIcon } from '../components/typesafe-icon';
import { NanoGPTIcon } from '../components/nanogpt-icon';
import { CHANNEL_CONFIGS } from './config_channels';
import {
  getApiFormatsForProvider as getApiFormatsForProviderFromConfigs,
  getChannelTypeForApiFormat as getChannelTypeForApiFormatFromConfigs,
  type ProtocolConfigs,
} from './protocol-options';
import { ApiFormat, ChannelType } from './schema';

export interface ProviderConfig {
  provider: string;
  icon: ComponentType<{ size?: number; className?: string }>;
  color: string;
  /** Channel types supported by this provider, ordered by API format preference */
  channelTypes: ChannelType[];
}

/**
 * Provider configurations - groups channel types by provider
 * Each provider can support multiple API formats (channel types)
 */
export const PROVIDER_CONFIGS: Record<string, ProviderConfig> = {
  openai: {
    provider: 'openai',
    icon: OpenAI,
    color: 'bg-white-100 text-white-800 border-white-200',
    channelTypes: ['openai', 'openai_responses'],
  },
  atlascloud: {
    provider: 'atlascloud',
    icon: AtlasCloudIcon,
    color: 'bg-sky-100 text-sky-800 border-sky-200',
    channelTypes: ['atlascloud'],
  },
  qiniu: {
    provider: 'qiniu',
    icon: Qiniu,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    channelTypes: ['qiniu_anthropic', 'qiniu'],
  },
  fenno: {
    provider: 'fenno',
    icon: FennoIcon,
    color: 'bg-[#EEF2FF] text-[#3155C6] border-[#C7D2FE]',
    channelTypes: ['fenno'],
  },
  deepseek: {
    provider: 'deepseek',
    icon: DeepSeek,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    channelTypes: ['deepseek_anthropic', 'deepseek'],
  },
  gemini: {
    provider: 'gemini',
    icon: Google,
    color: 'bg-green-100 text-green-800 border-green-200',
    channelTypes: ['gemini', 'gemini_vertex', 'gemini_openai'],
  },
  anthropic: {
    provider: 'anthropic',
    icon: Anthropic,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['anthropic', 'anthropic_aws', 'anthropic_gcp'],
  },
  moonshot: {
    provider: 'moonshot',
    icon: Moonshot,
    color: 'bg-black-100 text-black-800 border-black-200',
    channelTypes: ['moonshot_anthropic', 'moonshot', 'moonshot_coding'],
  },
  zhipu: {
    provider: 'zhipu',
    icon: Zhipu,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    channelTypes: ['zhipu_anthropic', 'zhipu'],
  },
  minimax: {
    provider: 'minimax',
    icon: Minimax,
    color: 'bg-red-100 text-red-800 border-red-200',
    channelTypes: ['minimax_anthropic', 'minimax'],
  },
  claudecode: {
    provider: 'claudecode',
    icon: Claude,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['claudecode'],
  },
  codex: {
    provider: 'codex',
    icon: OpenAI,
    color: 'bg-[#32746D] text-white border-[#32746D]',
    channelTypes: ['codex'],
  },
  antigravity: {
    provider: 'antigravity',
    icon: Google,
    color: 'bg-green-100 text-green-800 border-green-200',
    channelTypes: ['antigravity'],
  },
  zai: {
    provider: 'zai',
    icon: ZAI,
    color: 'bg-cyan-100 text-cyan-800 border-cyan-200',
    channelTypes: ['zai', 'zai_anthropic'],
  },
  doubao: {
    provider: 'doubao',
    icon: Doubao,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    channelTypes: ['doubao_anthropic', 'doubao'],
  },
  longcat: {
    provider: 'longcat',
    icon: LongCat,
    color: 'bg-green-100 text-green-800 border-green-200',
    channelTypes: ['longcat', 'longcat_anthropic'],
  },
  jina: {
    provider: 'jina',
    icon: Jina,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    channelTypes: ['jina'],
  },
  typesafe: {
    provider: 'typesafe',
    icon: TypeSafeIcon,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    channelTypes: ['typesafe'],
  },
  cloudflare: {
    provider: 'cloudflare',
    icon: Cloudflare,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['cloudflare'],
  },
  xai: {
    provider: 'xai',
    icon: XAI,
    color: 'bg-black-100 text-black-800 border-black-200',
    channelTypes: ['xai', 'xai_responses'],
  },
  xai_subscription: {
    provider: 'xai_subscription',
    icon: XAI,
    color: 'bg-black-100 text-black-800 border-black-200',
    channelTypes: ['xai_subscription'],
  },
  burncloud: {
    provider: 'burncloud',
    icon: BurnCloud,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['burncloud'],
  },
  github: {
    provider: 'github',
    icon: Github,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    channelTypes: ['github'],
  },
  github_copilot: {
    provider: 'github_copilot',
    icon: Github,
    color: 'bg-[#6e40c9] text-white border-[#6e40c9]',
    channelTypes: ['github_copilot'],
  },
  ppio: {
    provider: 'ppio',
    icon: PPIO,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    channelTypes: ['ppio'],
  },
  siliconflow: {
    provider: 'siliconflow',
    icon: SiliconCloud,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    channelTypes: ['siliconflow'],
  },
  volcengine: {
    provider: 'volcengine',
    icon: Volcengine,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    channelTypes: ['volcengine_anthropic', 'volcengine'],
  },
  aihubmix: {
    provider: 'aihubmix',
    icon: AiHubMix,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    channelTypes: ['aihubmix_anthropic', 'aihubmix'],
  },
  modelscope: {
    provider: 'modelscope',
    icon: ModelScope,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    channelTypes: ['modelscope'],
  },
  bailian: {
    provider: 'bailian',
    icon: Bailian,
    color: 'bg-green-100 text-green-800 border-green-200',
    channelTypes: ['bailian', 'bailian_anthropic', 'bailian_responses'],
  },
  openrouter: {
    provider: 'openrouter',
    icon: OpenRouter,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    channelTypes: ['openrouter'],
  },
  xiaomi: {
    provider: 'xiaomi',
    icon: XiaomiMiMo,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['xiaomi_anthropic', 'xiaomi'],
  },
  vercel: {
    provider: 'vercel',
    icon: Vercel,
    color: 'bg-black-100 text-black-800 border-black-200',
    channelTypes: ['vercel'],
  },
  deepinfra: {
    provider: 'deepinfra',
    icon: DeepInfra,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    channelTypes: ['deepinfra'],
  },
  cerebras: {
    provider: 'cerebras',
    icon: Cerebras,
    color: 'bg-[#F15928] text-white border-[#F15928]',
    channelTypes: ['cerebras'],
  },
  nanogpt: {
    provider: 'nanogpt',
    icon: NanoGPTIcon,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    channelTypes: ['nanogpt', 'nanogpt_responses'],
  },
  fireworks: {
    provider: 'fireworks',
    icon: Fireworks,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['fireworks'],
  },
  opencode_go: {
    provider: 'opencode_go',
    icon: OpenCode,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    channelTypes: ['opencode_go', 'opencode_go_anthropic'],
  },
  opencode: {
    provider: 'opencode',
    icon: OpenCode,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    channelTypes: ['opencode', 'opencode_responses', 'opencode_anthropic'],
  },
  ollama: {
    provider: 'ollama',
    icon: Ollama,
    color: 'bg-slate-100 text-slate-800 border-slate-200',
    channelTypes: ['ollama', 'ollama_anthropic'],
  },
  evolink: {
    provider: 'evolink',
    icon: EvolinkIcon,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    channelTypes: ['evolink', 'evolink_anthropic'],
  },
  quicksilverpro: {
    provider: 'quicksilverpro',
    icon: QuickSilverProIcon,
    color: 'bg-slate-100 text-slate-800 border-slate-200',
    channelTypes: ['quicksilverpro', 'quicksilverpro_anthropic'],
  },
  cline: {
    provider: 'cline',
    icon: Cline,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    channelTypes: ['cline'],
  },
  mistral_vibe: {
    provider: 'mistral_vibe',
    icon: Mistral,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['mistral_vibe'],
  },
  mistral_studio: {
    provider: 'mistral_studio',
    icon: Mistral,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['mistral_studio'],
  },
  groq: {
    provider: 'groq',
    icon: Groq,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    channelTypes: ['groq'],
  },
  zenmux: {
    provider: 'zenmux',
    icon: ZenMux,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    channelTypes: ['zenmux', 'zenmux_responses', 'zenmux_anthropic', 'zenmux_gemini', 'zenmux_video'],
  },
  commandcode: {
    provider: 'commandcode',
    icon: CommandCodeIcon,
    color: 'bg-cyan-100 text-cyan-800 border-cyan-200',
    channelTypes: ['commandcode', 'commandcode_anthropic'],
  },
};

const protocolConfigs: ProtocolConfigs = {
  providerConfigs: PROVIDER_CONFIGS,
  channelConfigs: CHANNEL_CONFIGS,
};

/**
 * Get provider key from channel type
 */
export const getProviderFromChannelType = (channelType: ChannelType): string | undefined => {
  for (const [providerKey, config] of Object.entries(PROVIDER_CONFIGS)) {
    if (config.channelTypes.includes(channelType)) {
      return providerKey;
    }
  }
  return undefined;
};

/**
 * Get channel type for a provider with specific API format
 */
export const getChannelTypeForApiFormat = (provider: string, apiFormat: ApiFormat): ChannelType | undefined => {
  return getChannelTypeForApiFormatFromConfigs(provider, apiFormat, protocolConfigs);
};

/**
 * Get available API formats for a provider
 */
export const getApiFormatsForProvider = (provider: string): ApiFormat[] => {
  return getApiFormatsForProviderFromConfigs(provider, protocolConfigs);
};
