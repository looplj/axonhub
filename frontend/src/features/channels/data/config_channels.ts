// 职责: 定义各渠道类型的默认 Base URL、模型、协议和图标。
// 关联文件:
//   frontend/src/features/channels/data/schema.ts
//   frontend/src/features/channels/data/config_providers.ts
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
  Claude,
  Cerebras,
  Qiniu,
  XiaomiMiMo,
  Fireworks,
  Ollama,
  AiHubMix,
  OpenCode,
  Groq,
  Cloudflare,
} from '@lobehub/icons';
import { AtlasCloudIcon } from '../components/atlas-cloud-icon';
import { CommandCodeIcon } from '../components/commandcode-icon';
import { EvolinkIcon } from '../components/evolink-icon';
import { FennoIcon } from '../components/fenno-icon';
import { TrustedRouterIcon } from '../components/trustedrouter-icon';
import { TypeSafeIcon } from '../components/typesafe-icon';
import { NanoGPTIcon } from '../components/nanogpt-icon';
import { BURNCLOUD_DEFAULT_MODELS } from './burncloud-models';
import { ApiFormat, ChannelType } from './schema';
import { isSuggestedModel } from '../../models/data/model-suggestions';

export const OPENAI_CHAT_COMPLETIONS: ApiFormat = 'openai/chat_completions';
export const OPENAI_RESPONSES: ApiFormat = 'openai/responses';
export const ANTHROPIC_MESSAGES: ApiFormat = 'anthropic/messages';
export const GEMINI_CONTENTS: ApiFormat = 'gemini/contents';
export const GEMINI_INTERACTIONS: ApiFormat = 'gemini/interactions';
export const GEMINI_EMBEDDINGS: ApiFormat = 'gemini/embeddings';
export const TYPESAFE_SYSTEMONE: ApiFormat = 'typesafe/systemone';

/**
 * Channel configuration interface
 */
export interface ChannelConfig {
  channelType: ChannelType;

  /** Default base URL for the channel type */
  baseURL: string;

  /** Default models available for quick selection */
  defaultModels: string[];

  /** API protocol format used when calling this channel */
  apiFormat: ApiFormat;

  /** Badge color classes for the channel type */
  color: string;

  /** Icon component for the channel type */
  icon: ComponentType<{ size?: number; className?: string }>;
}

/**
 * Unified channel configurations
 * Contains default base URLs and models for each channel type
 */
export const CHANNEL_CONFIGS: Record<ChannelType, ChannelConfig> = {
  openai: {
    channelType: 'openai',
    baseURL: 'https://api.openai.com/v1',
    defaultModels: ['gpt-5.6-sol', 'gpt-5.6-terra', 'gpt-5.6-luna'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-white-100 text-white-800 border-white-200',
    icon: OpenAI,
  },
  atlascloud: {
    channelType: 'atlascloud',
    baseURL: 'https://api.atlascloud.ai/v1',
    defaultModels: ['deepseek-v3', 'qwen-plus', 'kimi-k2', 'glm-4.7'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-sky-100 text-sky-800 border-sky-200',
    icon: AtlasCloudIcon,
  },
  qiniu: {
    channelType: 'qiniu',
    baseURL: 'https://api.qnaigc.com/v1',
    defaultModels: ['deepseek-v3'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Qiniu,
  },
  qiniu_anthropic: {
    channelType: 'qiniu_anthropic',
    baseURL: 'https://api.qnaigc.com',
    defaultModels: ['deepseek-v3'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Qiniu,
  },
  fenno: {
    channelType: 'fenno',
    baseURL: 'https://api.fenno.ai',
    defaultModels: ['gpt-5.2', 'gpt-5.2-codex'],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-[#EEF2FF] text-[#3155C6] border-[#C7D2FE]',
    icon: FennoIcon,
  },
  openai_responses: {
    channelType: 'openai_responses',
    baseURL: 'https://api.openai.com/v1',
    defaultModels: ['gpt-5.6-sol', 'gpt-5.6-terra', 'gpt-5.6-luna'],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: OpenAI,
  },
  codex: {
    channelType: 'codex',
    baseURL: 'https://chatgpt.com/backend-api/codex#',
    defaultModels: ['gpt-6.1-sol', 'gpt-6-luna', 'gpt-6-astra'],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-[#32746D] text-white border-[#32746D]',
    icon: OpenAI,
  },
  antigravity: {
    channelType: 'antigravity',
    baseURL: 'https://daily-cloudcode-pa.sandbox.googleapis.com',
    defaultModels: [], // Available models are discovered using the account's OAuth credentials.
    apiFormat: GEMINI_CONTENTS,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: Google,
  },
  deepseek: {
    channelType: 'deepseek',
    baseURL: 'https://api.deepseek.com/v1',
    defaultModels: ['deepseek-chat', 'deepseek-reasoner'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: DeepSeek,
  },
  deepseek_anthropic: {
    channelType: 'deepseek_anthropic',
    baseURL: 'https://api.deepseek.com/anthropic',
    defaultModels: ['deepseek-chat', 'deepseek-reasoner'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: DeepSeek,
  },
  deepinfra: {
    channelType: 'deepinfra',
    baseURL: 'https://api.deepinfra.com/v1/openai',
    defaultModels: ['deepseek-ai/DeepSeek-V3.2', 'moonshotai/Kimi-K2-Thinking'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: DeepInfra,
  },
  anthropic: {
    channelType: 'anthropic',
    baseURL: 'https://api.anthropic.com',
    defaultModels: ['claude-opus-5-5', 'claude-sonnet-5-5'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: Anthropic,
  },
  gemini_openai: {
    channelType: 'gemini_openai',
    baseURL: 'https://generativelanguage.googleapis.com/v1beta/openai',
    defaultModels: ['gemini-3.1-pro-preview', 'gemini-3.8-flash'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: Google,
  },
  gemini: {
    channelType: 'gemini',
    baseURL: 'https://generativelanguage.googleapis.com/v1beta',
    defaultModels: ['gemini-3.1-pro-preview', 'gemini-3.8-flash'],
    apiFormat: GEMINI_CONTENTS,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: Google,
  },
  gemini_vertex: {
    channelType: 'gemini_vertex',
    baseURL: 'https://aiplatform.googleapis.com/v1',
    defaultModels: ['gemini-3.1-pro-preview', 'gemini-3.8-flash'],
    apiFormat: GEMINI_CONTENTS,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: Google,
  },
  minimax: {
    channelType: 'minimax',
    baseURL: 'https://api.minimaxi.com/v1',
    defaultModels: ['MiniMax-M3.1-Flash', 'MiniMax-M3'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-red-100 text-red-800 border-red-200',
    icon: Minimax,
  },
  minimax_anthropic: {
    channelType: 'minimax_anthropic',
    baseURL: 'https://api.minimaxi.com/anthropic',
    defaultModels: ['MiniMax-M3.1-Flash', 'MiniMax-M3'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-red-100 text-red-800 border-red-200',
    icon: Minimax,
  },
  moonshot: {
    channelType: 'moonshot',
    baseURL: 'https://api.moonshot.cn/v1',
    defaultModels: ['kimi-k2-thinking', 'kimi-k2-0905-preview', 'kimi-k2-turbo-preview'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-black-100 text-black-800 border-black-200',
    icon: Moonshot,
  },
  moonshot_anthropic: {
    channelType: 'moonshot_anthropic',
    baseURL: 'https://api.moonshot.cn/anthropic',
    defaultModels: ['kimi-k2-thinking', 'kimi-k2-0905-preview', 'kimi-k2-turbo-preview'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-black-100 text-black-800 border-black-200',
    icon: Moonshot,
  },
  zhipu: {
    channelType: 'zhipu',
    baseURL: 'https://open.bigmodel.cn/api/paas/v4',
    defaultModels: ['glm-5.2', 'glm-5.1', 'glm-5', 'glm-5-turbo', 'glm-4.7', 'glm-4.5-air'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    icon: Zhipu,
  },
  zai: {
    channelType: 'zai',
    baseURL: 'https://api.z.ai/api/paas/v4',
    defaultModels: ['glm-5.2', 'glm-5.1', 'glm-5', 'glm-5-turbo', 'glm-4.7', 'glm-4.5-air'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-cyan-100 text-cyan-800 border-cyan-200',
    icon: ZAI,
  },
  zhipu_anthropic: {
    channelType: 'zhipu_anthropic',
    baseURL: 'https://open.bigmodel.cn/api/anthropic',
    defaultModels: ['glm-5.2', 'glm-5.1', 'glm-5', 'glm-5-turbo', 'glm-4.7', 'glm-4.5-air'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    icon: Zhipu,
  },
  zai_anthropic: {
    channelType: 'zai_anthropic',
    baseURL: 'https://api.z.ai/api/anthropic',
    defaultModels: ['glm-5.2', 'glm-5.1', 'glm-5', 'glm-5-turbo', 'glm-4.7', 'glm-4.5-air'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-cyan-100 text-cyan-800 border-cyan-200',
    icon: ZAI,
  },
  doubao: {
    channelType: 'doubao',
    baseURL: 'https://ark.cn-beijing.volces.com/api/v3',
    defaultModels: ['doubao-seed-1.6', 'doubao-seed-1.6-flash'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Doubao,
  },
  doubao_anthropic: {
    channelType: 'doubao_anthropic',
    baseURL: 'https://ark.cn-beijing.volces.com/api/compatible',
    defaultModels: ['doubao-seed-code-preview-251028'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Doubao,
  },

  vercel: {
    channelType: 'vercel',
    baseURL: 'https://ai-gateway.vercel.sh/v1',
    defaultModels: [
      'deepseek/deepseek-v3.2-exp-thinking',
      'deepseek/deepseek-v3.2-exp',
      'moonshotai/kimi-k2-thinking',
      'moonshotai/kimi-k2',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-black-100 text-black-800 border-black-200',
    icon: Vercel,
  },
  openrouter: {
    channelType: 'openrouter',
    baseURL: 'https://openrouter.ai/api/v1',
    defaultModels: [
      // Moonshot
      'moonshotai/kimi-k2-0905',

      // Zai
      'z-ai/glm-4.7',

      // Anthropic
      'anthropic/claude-opus-5.5',
      'anthropic/claude-sonnet-5.5',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: OpenRouter,
  },
  xiaomi: {
    channelType: 'xiaomi',
    baseURL: 'https://api.xiaomimimo.com/v1',
    defaultModels: [
      'mimo-v2.5-pro',
      'mimo-v2.5',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: XiaomiMiMo,
  },
  xiaomi_anthropic: {
    channelType: 'xiaomi_anthropic',
    baseURL: 'https://token-plan-cn.xiaomimimo.com/anthropic',
    defaultModels: [
      'mimo-v2.5-pro',
      'mimo-v2.5',
    ],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: XiaomiMiMo,
  },
  xai: {
    channelType: 'xai',
    baseURL: 'https://api.x.ai/v1',
    defaultModels: ['grok-4', 'grok-3', 'grok-3-mini', 'grok-code-fast', 'grok-4-fast-reasoning', 'grok-4-fast-non-reasoning'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-black-100 text-black-800 border-black-200',
    icon: XAI,
  },
  xai_responses: {
    channelType: 'xai_responses',
    baseURL: 'https://api.x.ai/v1',
    defaultModels: ['grok-4', 'grok-3', 'grok-3-mini', 'grok-code-fast', 'grok-4-fast-reasoning', 'grok-4-fast-non-reasoning'],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-black-100 text-black-800 border-black-200',
    icon: XAI,
  },
  xai_subscription: {
    channelType: 'xai_subscription',
    baseURL: 'https://cli-chat-proxy.grok.com/v1',
    defaultModels: [
      'grok-4.6',
      'grok-4.5',
      'grok-4.3',
      'grok-3-mini',
      'grok-3-mini-fast',
      'grok-build-0.1',
      'grok-composer-2.5-fast',
      'grok-4.20-0309-reasoning',
      'grok-4.20-0309-non-reasoning',
      'grok-4.20-multi-agent-0309',
    ],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-black-100 text-black-800 border-black-200',
    icon: XAI,
  },
  longcat: {
    channelType: 'longcat',
    baseURL: 'https://api.longcat.chat/openai/v1',
    defaultModels: ['LongCat-Flash-Chat', 'LongCat-Flash-Thinking'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: LongCat,
  },
  longcat_anthropic: {
    channelType: 'longcat_anthropic',
    baseURL: 'https://api.longcat.chat/anthropic',
    defaultModels: ['LongCat-Flash-Chat', 'LongCat-Flash-Thinking'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: LongCat,
  },
  ppio: {
    channelType: 'ppio',
    baseURL: 'https://api.ppinfra.com/openai/v1',
    defaultModels: [
      // DeepSeek
      'deepseek/deepseek-v3.2-exp',
      'deepseek/deepseek-v3.1',
      'deepseek/deepseek-r1-0528',

      // Qwen
      'qwen/qwen3-vl-235b-a22b-thinking',
      'qwen/qwen3-coder-480b-a35b-instruct',

      // Zai
      'zai-org/glm-4.6',
      'zai-org/glm-4.5',
      'zai-org/glm-4.5-air',

      // Moonshot
      'moonshotai/kimi-k2-0905',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: PPIO,
  },
  siliconflow: {
    channelType: 'siliconflow',
    baseURL: 'https://api.siliconflow.cn/v1',
    defaultModels: [
      // Zai
      'zai-org/GLM-4.6',
      'zai-org/GLM-4.5',
      'zai-org/GLM-4.5-air',

      // Qwen
      'Qwen/Qwen3-Coder-480B-A35B-Instruct',
      'Qwen/Qwen3-Coder-30B-A3B-Instruct',
      'Qwen/Qwen3-30B-A3B-Thinking-2507',
      'Qwen/Qwen3-235B-A22B-Instruct-2507',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    icon: SiliconCloud,
  },
  volcengine: {
    channelType: 'volcengine',
    baseURL: 'https://ark.cn-beijing.volces.com/api/v3',
    defaultModels: [
      'doubao-seed-2.0-mini',
      'doubao-seed-2.0-lite',
      'doubao-seed-2.0-code',
      'doubao-seed-2.0-pro',
      'deepseek-v4-pro',
      'deepseek-v4-flash',
      'deepseek-v3.2',
      'minimax-m2.7',
      'minimax-m3',
      'glm-5.1',
      'kimi-k2.6',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Volcengine,
  },
  volcengine_anthropic: {
    channelType: 'volcengine_anthropic',
    baseURL: 'https://ark.cn-beijing.volces.com/api/coding',
    defaultModels: [
      'doubao-seed-2.0-mini',
      'doubao-seed-2.0-lite',
      'doubao-seed-2.0-code',
      'doubao-seed-2.0-pro',
      'deepseek-v4-pro',
      'deepseek-v4-flash',
      'deepseek-v3.2',
      'minimax-m2.7',
      'minimax-m3',
      'glm-5.1',
      'kimi-k2.6',
    ],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Volcengine,
  },
  // Fake types for testing (not available for creation)
  anthropic_fake: {
    channelType: 'anthropic_fake',
    baseURL: 'https://api.anthropic.com/v1',
    defaultModels: [
      'claude-opus-4-1',
      'claude-opus-4-0',
      'claude-sonnet-4-0',
      'claude-sonnet-4-5',
      'claude-3-7-sonnet-latest',
      'claude-3-5-haiku-latest',
    ],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Anthropic,
  },
  openai_fake: {
    channelType: 'openai_fake',
    baseURL: 'https://api.openai.com/v1',
    defaultModels: ['gpt-3.5-turbo', 'gpt-4.5', 'gpt-4.1', 'gpt-4-turbo', 'gpt-4o', 'gpt-4o-mini', 'gpt-5'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-green-100 text-green-800 border-green-200',
    icon: OpenAI,
  },
  aihubmix: {
    channelType: 'aihubmix',
    baseURL: 'https://aihubmix.com/v1',
    defaultModels: [
      'deepseek-v3.2',
      // Google
      'gemini-3.8-flash',
      'gemini-3.1-pro-preview',
      // Anthropic
      'claude-sonnet-5-5',
      // OpenAI
      'gpt-5.6-sol',
      // Moonshot
      'kimi-k2.6',
      // Zai/GLM
      'glm-4.7',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: OpenAI,
  },
  aihubmix_anthropic: {
    channelType: 'aihubmix_anthropic',
    baseURL: 'https://aihubmix.com',
    defaultModels: ['deepseek-v3.2', 'claude-sonnet-5-5', 'gpt-5.6-sol', 'gemini-3.1-pro-preview'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: AiHubMix,
  },
  burncloud: {
    channelType: 'burncloud',
    baseURL: 'https://ai.burncloud.com/v1',
    defaultModels: BURNCLOUD_DEFAULT_MODELS,
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: BurnCloud,
  },
  modelscope: {
    channelType: 'modelscope',
    baseURL: 'https://api-inference.modelscope.cn/v1',
    defaultModels: ['qwen-plus', 'qwen-turbo', 'qwen-max', 'qwen2.5-72b-instruct'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    icon: ModelScope,
  },
  bailian: {
    channelType: 'bailian',
    baseURL: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
    defaultModels: [
      'qwen3.7-max',
      'qwen3.7-plus',
      'qwen3.6-plus',
      'qwen3.6-flash',
      'qwen3.5-plus',
      'qwen3-max-2026-01-23',
      'qwen3-coder-next',
      'qwen3-coder-plus',
      'deepseek-v4-pro',
      'deepseek-v4-flash',
      'deepseek-v3.2',
      'kimi-k2.6',
      'kimi-k2.5',
      'glm-5.1',
      'glm-5',
      'glm-4.7',
      'MiniMax-M2.5',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Bailian,
  },
  bailian_responses: {
    channelType: 'bailian_responses',
    baseURL: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
    // Models with full OpenAI Responses API compatibility (built-in tools / agent capabilities), in the order
    // listed by https://help.aliyun.com/zh/model-studio/compatibility-with-openai-responses-api.
    // Other Bailian text-generation models only get basic compatibility (agent capabilities are limited),
    // so they are not preselected here and can be added manually.
    defaultModels: [
      // Qwen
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
      // DeepSeek
      'deepseek-v4.1-flash',
      'deepseek-v4-pro',
      'deepseek-v4-pro-0813',
      'deepseek-v4-flash',
      'deepseek-v4-flash-0731',
      // GLM
      'glm-5.3',
      'glm-5.2',
      // Kimi
      'kimi-k3',
    ],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Bailian,
  },
  bailian_anthropic: {
    channelType: 'bailian_anthropic',
    baseURL: 'https://dashscope.aliyuncs.com/apps/anthropic',
    defaultModels: [
      'qwen3.7-max',
      'qwen3.7-plus',
      'qwen3.6-plus',
      'qwen3.6-flash',
      'qwen3.5-plus',
      'qwen3-max-2026-01-23',
      'qwen3-coder-next',
      'qwen3-coder-plus',
      'deepseek-v4-pro',
      'deepseek-v4-flash',
      'deepseek-v3.2',
      'kimi-k2.6',
      'kimi-k2.5',
      'glm-5.1',
      'glm-5',
      'glm-4.7',
      'MiniMax-M2.5',
    ],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: Bailian,
  },
  moonshot_coding: {
    channelType: 'moonshot_coding',
    baseURL: 'https://api.kimi.com/coding',
    defaultModels: ['kimi-k2-thinking', 'kimi-k2-0905-preview', 'kimi-k2-turbo-preview'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-black-100 text-black-800 border-black-200',
    icon: Moonshot,
  },
  anthropic_aws: {
    channelType: 'anthropic_aws',
    baseURL: 'https://bedrock-runtime.us-east-1.amazonaws.com',
    defaultModels: [
      'anthropic.claude-opus-5-5',
      'anthropic.claude-sonnet-5-5',
      'anthropic.claude-haiku-5-5',
    ],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Anthropic,
  },
  anthropic_gcp: {
    channelType: 'anthropic_gcp',
    baseURL: 'https://us-east5-aiplatform.googleapis.com',
    defaultModels: [
      'claude-opus-5-5',
      'claude-sonnet-5-5',
      'claude-haiku-5-5',
    ],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Anthropic,
  },
  jina: {
    channelType: 'jina',
    baseURL: 'https://api.jina.ai/v1',
    defaultModels: ['jina-embeddings-v3', 'jina-reranker-v3'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    icon: Jina,
  },
  typesafe: {
    channelType: 'typesafe',
    baseURL: 'https://api.typesafe.ai/v1',
    defaultModels: ['jev-latest', 'jev-preview', 'jev-1.13.0'],
    apiFormat: TYPESAFE_SYSTEMONE,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: TypeSafeIcon,
  },
  cloudflare: {
    channelType: 'cloudflare',
    baseURL: 'https://api.cloudflare.com/client/v4/accounts/<account_id>/ai',
    // Only models the default endpoints (chat completions + embeddings) can
    // serve: decision models need the System One endpoint and a model protocol
    // pin, so they are added by hand instead of being preset here.
    defaultModels: [
      '@cf/meta/llama-3.3-70b-instruct-fp8-fast',
      '@cf/meta/llama-3.1-8b-instruct',
      '@cf/baai/bge-m3',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Cloudflare,
  },
  github: {
    channelType: 'github',
    baseURL: 'https://models.github.ai/inference',
    defaultModels: [
      'openai/gpt-4.1',
      'openai/gpt-4o',
      'openai/gpt-4o-mini',
      'openai/o3',
      'openai/o4-mini',
      'anthropic/claude-sonnet-4',
      'anthropic/claude-3.5-sonnet',
      'meta/llama-4-scout-17b-16e-instruct',
      'meta/llama-4-maverick-17b-128e-instruct',
      'deepseek/DeepSeek-V3-0324',
      'mistral-ai/mistral-large-2411',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: Github,
  },
  github_copilot: {
    channelType: 'github_copilot',
    baseURL: 'https://api.githubcopilot.com',
    defaultModels: [],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-[#6e40c9] text-white border-[#6e40c9]',
    icon: Github,
  },
  claudecode: {
    channelType: 'claudecode',
    baseURL: 'https://api.anthropic.com/v1',
    defaultModels: ['claude-haiku-5-5', 'claude-sonnet-5-5', 'claude-opus-5-5'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Claude,
  },
  cerebras: {
    channelType: 'cerebras',
    baseURL: 'https://api.cerebras.ai/v1',
    defaultModels: ['llama3.1-8b', 'llama3.1-70b', 'llama-3.3-70b'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-[#F15928] text-white border-[#F15928]',
    icon: Cerebras,
  },
  nanogpt: {
    channelType: 'nanogpt',
    baseURL: 'https://nano-gpt.com/api/v1',
    defaultModels: ['hidream', 'flux-kontext', 'zai-org/glm-4.7:thinking', 'zai-org/glm-4.7', 'zai-org/glm-4.6'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-gradient-to-br from-[#015a9e] to-[#11e9bb] text-slate-900 border-transparent',
    icon: NanoGPTIcon,
  },
  nanogpt_responses: {
    channelType: 'nanogpt_responses',
    baseURL: 'https://nano-gpt.com/api/v1',
    defaultModels: ['hidream', 'flux-kontext', 'zai-org/glm-4.7:thinking', 'zai-org/glm-4.7', 'zai-org/glm-4.6'],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-gradient-to-br from-[#015a9e] to-[#11e9bb] text-slate-900 border-transparent',
    icon: NanoGPTIcon,
  },
  fireworks: {
    channelType: 'fireworks',
    baseURL: 'https://api.fireworks.ai/inference/v1',
    defaultModels: ['accounts/fireworks/models/minimax-m2p5', 'accounts/fireworks/models/glm-5', 'accounts/fireworks/models/kimi-k2p5'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Fireworks,
  },
  opencode_go: {
    channelType: 'opencode_go',
    baseURL: 'https://opencode.ai/zen/go',
    defaultModels: ['glm-5.1', 'glm-5', 'kimi-k2.5', 'kimi-k2.6', 'deepseek-v4-pro', 'deepseek-v4-flash', 'mimo-v2.5', 'mimo-v2.5-pro'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: OpenCode,
  },
  opencode_go_anthropic: {
    channelType: 'opencode_go_anthropic',
    baseURL: 'https://opencode.ai/zen/go',
    defaultModels: ['minimax-m3', 'minimax-m2.7', 'minimax-m2.5', 'qwen3.7-max', 'qwen3.7-plus', 'qwen3.6-plus'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: OpenCode,
  },
  opencode: {
    channelType: 'opencode',
    baseURL: 'https://opencode.ai/inference/openai/v1',
    defaultModels: ['deepseek-v4.1-flash', 'deepseek-v4-pro', 'glm-5.3', 'kimi-k3', 'minimax-m3', 'qwen3.8-max', 'mistral-large-4', 'big-pickle'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: OpenCode,
  },
  opencode_responses: {
    channelType: 'opencode_responses',
    baseURL: 'https://opencode.ai/inference/openai/v1',
    defaultModels: ['gpt-6-luna', 'gpt-6-sol', 'gpt-6.1-sol', 'gpt-5.6-luna', 'gpt-5.6-sol', 'gpt-5.6-terra', 'gpt-5.5', 'grok-4.7'],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: OpenCode,
  },
  opencode_anthropic: {
    channelType: 'opencode_anthropic',
    baseURL: 'https://opencode.ai/inference/anthropic',
    defaultModels: ['claude-sonnet-5-5', 'claude-opus-5-5', 'claude-haiku-5-5', 'claude-opus-5', 'qwen3.8-flash', 'qwen3.6-plus'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: OpenCode,
  },
  ollama: {
    channelType: 'ollama',
    baseURL: 'https://ollama.com',
    defaultModels: ['llama3.2', 'llama3.1', 'llama3', 'mistral', 'codellama', 'gemma2', 'qwen2.5'],
    apiFormat: 'ollama/chat' as ApiFormat,
    color: 'bg-slate-100 text-slate-800 border-slate-200',
    icon: Ollama,
  },
  ollama_anthropic: {
    channelType: 'ollama_anthropic',
    baseURL: 'https://ollama.com',
    defaultModels: ['llama3.2', 'llama3.1', 'llama3', 'mistral', 'codellama', 'gemma2', 'qwen2.5'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-slate-100 text-slate-800 border-slate-200',
    icon: Ollama,
  },
  evolink: {
    channelType: 'evolink',
    baseURL: 'https://direct.evolink.ai/v1',
    defaultModels: [
      'gpt-5.2',
      'gpt-5.4',
      'gpt-5.5',
      'deepseek-v4-pro',
      'deepseek-v4-flash',
      'gemini-3.0-pro',
      'gemini-3.0-flash',
      'minimax-m3',
      'doubao-seed-2.0',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: EvolinkIcon,
  },
  evolink_anthropic: {
    channelType: 'evolink_anthropic',
    baseURL: 'https://direct.evolink.ai',
    defaultModels: [
      'claude-opus-4-8',
      'claude-opus-4-7',
      'claude-sonnet-4-6',
      'claude-haiku-4-5-20251001',
    ],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-indigo-100 text-indigo-800 border-indigo-200',
    icon: EvolinkIcon,
  },
  cline: {
    channelType: 'cline',
    baseURL: 'https://api.cline.bot/api/v1',
    defaultModels: [
      'cline-pass/deepseek-v4-flash',
      'cline-pass/deepseek-v4-pro',
      'cline-pass/qwen3.7-plus',
      'cline-pass/qwen3.7-max',
      'cline-pass/kimi-k2.7-code',
      'cline-pass/kimi-k2.6',
      'cline-pass/glm-5.2',
      'cline-pass/mimo-v2.5',
      'cline-pass/mimo-v2.5-pro',
      'cline-pass/minimax-m3',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-purple-100 text-purple-800 border-purple-200',
    icon: Cline,
  },
  mistral_vibe: {
    channelType: 'mistral_vibe',
    baseURL: 'https://api.mistral.ai/v1',
    defaultModels: ['mistral-large-4-0', 'mistral-vibe-cli-latest'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Mistral,
  },
  mistral_studio: {
    channelType: 'mistral_studio',
    baseURL: 'https://api.mistral.ai/v1',
    defaultModels: ['mistral-small-latest', 'mistral-large-latest'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Mistral,
  },
  groq: {
    channelType: 'groq',
    baseURL: 'https://api.groq.com/openai/v1',
    defaultModels: [
      'openai/gpt-oss-120b',
      'openai/gpt-oss-20b',
      'whisper-large-v3',
      'whisper-large-v3-turbo',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-orange-100 text-orange-800 border-orange-200',
    icon: Groq,
  },
  zenmux: {
    channelType: 'zenmux',
    baseURL: 'https://zenmux.ai/api/v1',
    defaultModels: ['openai/gpt-5.6-sol', 'anthropic/claude-sonnet-5.5'],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: ZenMux,
  },
  zenmux_responses: {
    channelType: 'zenmux_responses',
    baseURL: 'https://zenmux.ai/api/v1',
    defaultModels: ['openai/gpt-5.6-sol'],
    apiFormat: OPENAI_RESPONSES,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: ZenMux,
  },
  zenmux_anthropic: {
    channelType: 'zenmux_anthropic',
    baseURL: 'https://zenmux.ai/api/anthropic',
    defaultModels: ['anthropic/claude-sonnet-5.5'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: ZenMux,
  },
  zenmux_gemini: {
    channelType: 'zenmux_gemini',
    baseURL: 'https://zenmux.ai/api/vertex-ai',
    defaultModels: ['google/gemini-3.1-pro-preview'],
    apiFormat: GEMINI_CONTENTS,
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: ZenMux,
  },
  zenmux_video: {
    channelType: 'zenmux_video',
    baseURL: 'https://zenmux.ai/api/v1',
    defaultModels: [],
    apiFormat: 'zenmux/video',
    color: 'bg-gray-100 text-gray-800 border-gray-200',
    icon: ZenMux,
  },
  commandcode: {
    channelType: 'commandcode',
    baseURL: 'https://api.commandcode.ai/provider/v1',
    defaultModels: [],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-cyan-100 text-cyan-800 border-cyan-200',
    icon: CommandCodeIcon,
  },
  commandcode_anthropic: {
    channelType: 'commandcode_anthropic',
    baseURL: 'https://api.commandcode.ai/provider/v1',
    defaultModels: [],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-cyan-100 text-cyan-800 border-cyan-200',
    icon: CommandCodeIcon,
  },
  trustedrouter: {
    channelType: 'trustedrouter',
    baseURL: 'https://api.trustedrouter.com/v1',
    defaultModels: [
      'anthropic/claude-opus-5.6',
      'anthropic/claude-sonnet-5.6',
      'openai/gpt-6.3-astra',
      'openai/gpt-6.2-sol',
      'google/gemini-4-neon',
      'google/gemini-3.8-flash',
      'x-ai/grok-4.7',
      'deepseek/deepseek-v4.1-flash',
      'qwen/qwen3.8-max',
      'moonshotai/kimi-k3.1-pro',
      'z-ai/glm-5.4',
      'mistralai/mistral-large-4',
      'meta/muse-spark-1.3',
      'minimax/minimax-m4',
    ],
    apiFormat: OPENAI_CHAT_COMPLETIONS,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: TrustedRouterIcon,
  },
  trustedrouter_anthropic: {
    channelType: 'trustedrouter_anthropic',
    baseURL: 'https://api.trustedrouter.com',
    defaultModels: ['anthropic/claude-opus-5.6', 'anthropic/claude-sonnet-5.6', 'anthropic/claude-haiku-5.5'],
    apiFormat: ANTHROPIC_MESSAGES,
    color: 'bg-blue-100 text-blue-800 border-blue-200',
    icon: TrustedRouterIcon,
  },
};

/**
 * Get default base URL for a channel type
 */
export const getDefaultBaseURL = (channelType: ChannelType): string => {
  return CHANNEL_CONFIGS[channelType]?.baseURL || '';
};

/**
 * Get default models for a channel type
 */
export const getDefaultModels = (channelType: ChannelType): string[] => {
  return (CHANNEL_CONFIGS[channelType]?.defaultModels || []).filter(isSuggestedModel);
};

/**
 * Provider type for grouping channel types
 */
export type Provider =
  | 'openai'
  | 'atlascloud'
  | 'qiniu'
  | 'fenno'
  | 'cline'
  | 'mistral_vibe'
  | 'mistral_studio'
  | 'anthropic'
  | 'claudecode'
  | 'deepseek'
  | 'deepinfra'
  | 'gemini'
  | 'moonshot'
  | 'zhipu'
  | 'zai'
  | 'doubao'
  | 'minimax'
  | 'longcat'
  | 'xiaomi'
  | 'xai'
  | 'xai_subscription'
  | 'openrouter'
  | 'vercel'
  | 'ppio'
  | 'siliconflow'
  | 'volcengine'
  | 'aihubmix'
  | 'burncloud'
  | 'modelscope'
  | 'bailian'
  | 'jina'
  | 'typesafe'
  | 'cloudflare'
  | 'github'
  | 'github_copilot'
  | 'cerebras'
  | 'codex'
  | 'antigravity'
  | 'nanogpt'
  | 'fireworks'
  | 'opencode_go'
  | 'opencode'
  | 'ollama'
  | 'evolink'
  | 'groq'
  | 'zenmux'
  | 'commandcode'
  | 'trustedrouter';

/**
 * Map channel type to provider
 */
export const CHANNEL_TYPE_TO_PROVIDER: Record<ChannelType, Provider> = {
  openai: 'openai',
  openai_responses: 'openai',
  atlascloud: 'atlascloud',
  qiniu: 'qiniu',
  qiniu_anthropic: 'qiniu',
  fenno: 'fenno',
  cline: 'cline',
  mistral_vibe: 'mistral_vibe',
  mistral_studio: 'mistral_studio',
  openai_fake: 'openai',
  anthropic: 'anthropic',
  anthropic_aws: 'anthropic',
  anthropic_gcp: 'anthropic',
  anthropic_fake: 'anthropic',
  deepseek: 'deepseek',
  deepseek_anthropic: 'deepseek',
  deepinfra: 'deepinfra',
  gemini: 'gemini',
  gemini_openai: 'gemini',
  gemini_vertex: 'gemini',
  moonshot: 'moonshot',
  moonshot_anthropic: 'moonshot',
  zhipu: 'zhipu',
  zhipu_anthropic: 'zhipu',
  zai: 'zai',
  zai_anthropic: 'zai',
  doubao: 'doubao',
  doubao_anthropic: 'doubao',
  minimax: 'minimax',
  minimax_anthropic: 'minimax',
  longcat: 'longcat',
  longcat_anthropic: 'longcat',
  xiaomi: 'xiaomi',
  xiaomi_anthropic: 'xiaomi',
  xai: 'xai',
  xai_responses: 'xai',
  xai_subscription: 'xai_subscription',
  openrouter: 'openrouter',
  vercel: 'vercel',
  ppio: 'ppio',
  siliconflow: 'siliconflow',
  volcengine: 'volcengine',
  volcengine_anthropic: 'volcengine',
  aihubmix: 'aihubmix',
  aihubmix_anthropic: 'aihubmix',
  burncloud: 'burncloud',
  modelscope: 'modelscope',
  bailian: 'bailian',
  bailian_responses: 'bailian',
  bailian_anthropic: 'bailian',
  moonshot_coding: 'moonshot',
  jina: 'jina',
  typesafe: 'typesafe',
  cloudflare: 'cloudflare',
  github: 'github',
  github_copilot: 'github_copilot',
  codex: 'codex',
  claudecode: 'claudecode',
  cerebras: 'cerebras',
  antigravity: 'antigravity',
  nanogpt: 'nanogpt',
  nanogpt_responses: 'nanogpt',
  fireworks: 'fireworks',
  opencode_go: 'opencode_go',
  opencode_go_anthropic: 'opencode_go',
  opencode: 'opencode',
  opencode_responses: 'opencode',
  opencode_anthropic: 'opencode',
  ollama: 'ollama',
  ollama_anthropic: 'ollama',
  evolink: 'evolink',
  evolink_anthropic: 'evolink',
  groq: 'groq',
  zenmux: 'zenmux',
  zenmux_responses: 'zenmux',
  zenmux_anthropic: 'zenmux',
  zenmux_gemini: 'zenmux',
  zenmux_video: 'zenmux',
  commandcode: 'commandcode',
  commandcode_anthropic: 'commandcode',
  trustedrouter: 'trustedrouter',
  trustedrouter_anthropic: 'trustedrouter',
};

/**
 * Get provider for a channel type
 */
export const getProvider = (channelType: ChannelType): Provider => {
  return CHANNEL_TYPE_TO_PROVIDER[channelType];
};
