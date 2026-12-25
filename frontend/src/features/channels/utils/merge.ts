// Utility functions for merging channel override configurations
// Mirrors backend merge logic in internal/server/biz/channel_merge.go
import type { ChannelSettings, OverrideOperation } from '../data/schema';

/**
 * Normalizes empty or whitespace-only parameter strings to "[]".
 * This ensures consistent representation across the system.
 */
export function normalizeOverrideParameters(params: string): string {
  if (!params || params.trim() === '') {
    return '[]';
  }
  return params;
}

/**
 * Merges override header operations with template header operations.
 * - For `set` ops: match by `path` (case-insensitive), template overrides existing
 * - Other ops (delete, rename, copy): always appended from template
 * - Existing ops not matched by template are preserved
 */
export function mergeOverrideHeaders(existing: OverrideOperation[], template: OverrideOperation[]): OverrideOperation[] {
  const result: OverrideOperation[] = [];

  const templateSetOpsByPath = new Map<string, number[]>();
  template.forEach((op, index) => {
    if (op.op === 'set' && op.path) {
      const normalizedPath = op.path.toLowerCase();
      const indices = templateSetOpsByPath.get(normalizedPath) || [];
      indices.push(index);
      templateSetOpsByPath.set(normalizedPath, indices);
    }
  });

  for (const existingOp of existing) {
    if (existingOp.op === 'set' && existingOp.path) {
      const normalizedPath = existingOp.path.toLowerCase();
      if (templateSetOpsByPath.has(normalizedPath)) {
        continue;
      }
    }
    result.push(existingOp);
  }

  for (const templateOp of template) {
    result.push(templateOp);
  }

  return result;
}

/**
 * Merges override body operations with template body operations.
 * - For `set`, `set_if_absent`, and `delete` ops: template paths replace matching existing ops
 * - Template ops are preserved in order because multiple conditions at the same path are meaningful
 * - For `rename`, `copy`, and array ops: always appended from template
 * - Existing ops not matched by template are preserved
 */
export function mergeOverrideOperations(existing: OverrideOperation[], template: OverrideOperation[]): OverrideOperation[] {
  const templateOpsByPath = new Map<string, OverrideOperation[]>();
  for (const op of template) {
    if (isReplacingBodyOverrideOperation(op)) {
      const replacements = templateOpsByPath.get(op.path) || [];
      replacements.push(op);
      templateOpsByPath.set(op.path, replacements);
    }
  }

  const result: OverrideOperation[] = [];
  const emittedTemplatePaths = new Set<string>();

  for (const existingOp of existing) {
    if (isReplacingBodyOverrideOperation(existingOp)) {
      const replacements = templateOpsByPath.get(existingOp.path);
      if (replacements) {
        if (!emittedTemplatePaths.has(existingOp.path)) {
          result.push(...replacements);
          emittedTemplatePaths.add(existingOp.path);
        }
        continue;
      }
    }
    result.push(existingOp);
  }

  for (const templateOp of template) {
    if (isReplacingBodyOverrideOperation(templateOp) && emittedTemplatePaths.has(templateOp.path)) {
      continue;
    }
    result.push(templateOp);
  }

  return result;
}

function isReplacingBodyOverrideOperation(op: OverrideOperation): boolean {
  return op.op === 'set' || op.op === 'set_if_absent' || op.op === 'delete';
}

export function mergeChannelSettingsForUpdate(
  existing: ChannelSettings | null | undefined,
  patch: Partial<ChannelSettings>
): ChannelSettings {
  const hasOwn = (key: keyof ChannelSettings) => Object.prototype.hasOwnProperty.call(patch, key);
  const pick = <K extends keyof ChannelSettings>(key: K, fallback: ChannelSettings[K]): ChannelSettings[K] => {
    if (!hasOwn(key)) {
      return fallback;
    }
    const value = patch[key];
    return value === undefined ? fallback : (value as ChannelSettings[K]);
  };

  return {
    realtime: pick('realtime', existing?.realtime ?? null),
    extraModelPrefix: pick('extraModelPrefix', existing?.extraModelPrefix ?? ''),
    modelMappings: pick('modelMappings', existing?.modelMappings ?? []),
    autoTrimedModelPrefixes: pick('autoTrimedModelPrefixes', existing?.autoTrimedModelPrefixes ?? []),
    hideOriginalModels: pick('hideOriginalModels', existing?.hideOriginalModels ?? false),
    hideMappedModels: pick('hideMappedModels', existing?.hideMappedModels ?? false),
    lowercaseModelId: pick('lowercaseModelId', existing?.lowercaseModelId ?? false),
    syncModelPrices: pick('syncModelPrices', existing?.syncModelPrices ?? false),
    bodyOverrideOperations: pick('bodyOverrideOperations', existing?.bodyOverrideOperations ?? []),
    headerOverrideOperations: pick('headerOverrideOperations', existing?.headerOverrideOperations ?? []),
    proxy: pick('proxy', existing?.proxy ?? null),
    transformOptions: pick('transformOptions', existing?.transformOptions ?? undefined),
    passThroughUserAgent: pick('passThroughUserAgent', existing?.passThroughUserAgent ?? null),
    passThroughBody: pick('passThroughBody', existing?.passThroughBody ?? null),
    preferResponsesWebSocket: pick('preferResponsesWebSocket', existing?.preferResponsesWebSocket ?? undefined),
    rateLimit: pick('rateLimit', existing?.rateLimit ?? null),
    retryableStatusCodes: pick('retryableStatusCodes', existing?.retryableStatusCodes ?? []),
    retryableErrorPatterns: pick('retryableErrorPatterns', existing?.retryableErrorPatterns ?? []),
    maxSingleChannelRetries: pick('maxSingleChannelRetries', existing?.maxSingleChannelRetries ?? null),

    responseTimeout: pick('responseTimeout', existing?.responseTimeout ?? null),
    modelProtocols: pick('modelProtocols', existing?.modelProtocols ?? []),
    apiKeyStrategy: pick('apiKeyStrategy', existing?.apiKeyStrategy ?? null),
    apiKeyRoundRobinSwitchAfter: pick('apiKeyRoundRobinSwitchAfter', existing?.apiKeyRoundRobinSwitchAfter ?? null),
    providerQuota: pick('providerQuota', existing?.providerQuota ?? null),
    commandCodeCompatibility: pick('commandCodeCompatibility', existing?.commandCodeCompatibility ?? null),
    quotaRoutingMode: pick('quotaRoutingMode', existing?.quotaRoutingMode ?? undefined),
  };
}

/**
 * Deep merges two JSON object strings.
 * - Both inputs must be JSON objects
 * - Nested objects are merged recursively
 * - Scalars and arrays are overwritten by template
 */
export function mergeOverrideParameters(existing: string, template: string): string {
  try {
    const existingObj = parseJSONObject(existing);
    const templateObj = parseJSONObject(template);

    const merged = deepMergeObjects(existingObj, templateObj);

    // Use compact format to match backend
    return JSON.stringify(merged);
  } catch {
    // If parsing fails, return template
    return template;
  }
}

function parseJSONObject(input: string): Record<string, any> {
  const trimmed = input.trim();
  if (!trimmed) {
    return {};
  }

  const parsed = JSON.parse(trimmed);

  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    throw new Error('Input must be a JSON object');
  }

  return parsed;
}

function deepMergeObjects(base: Record<string, any>, override: Record<string, any>): Record<string, any> {
  const result: Record<string, any> = { ...base };

  for (const [key, overrideVal] of Object.entries(override)) {
    const baseVal = result[key];

    // If both values are objects (and not arrays), merge recursively
    if (
      baseVal &&
      typeof baseVal === 'object' &&
      !Array.isArray(baseVal) &&
      overrideVal &&
      typeof overrideVal === 'object' &&
      !Array.isArray(overrideVal)
    ) {
      result[key] = deepMergeObjects(baseVal, overrideVal);
    } else {
      // Otherwise, override with template value
      result[key] = overrideVal;
    }
  }

  return result;
}
