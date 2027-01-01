import { CHANNEL_CONFIGS } from '@/features/channels/data/config_channels';
import { ApiFormat } from '@/features/channels/data/schema';
import { appPath } from '@/lib/app-path';
import { hasDiscardedMedia } from '@/lib/discarded-media';
import { getApiPath } from './curl-paths';
import { escapeShellValue } from './curl-shell';

export type ChannelType = keyof typeof CHANNEL_CONFIGS;

export interface CurlGeneratorOptions {
  headers?: Record<string, unknown>;
  body?: unknown;
  baseUrl?: string;
  requestURL?: string;
  apiFormat?: ApiFormat;
  channelType?: ChannelType;
}

function getApiFormatFromChannelType(channelType?: ChannelType): ApiFormat | undefined {
  if (!channelType) return undefined;
  return CHANNEL_CONFIGS[channelType]?.apiFormat;
}

function resolveExecutionURL(options: CurlGeneratorOptions, apiFormat?: ApiFormat, body?: unknown, channelType?: ChannelType): string {
  if (options.requestURL) {
    return options.requestURL;
  }

  if (options.baseUrl?.endsWith('##')) {
    return options.baseUrl.slice(0, -2).replace(/\/+$/, '');
  }

  const apiPath = getApiPath(apiFormat, body, channelType);

  if (options.baseUrl) {
    const baseUrlWithoutMarker = options.baseUrl.endsWith('#')
      ? options.baseUrl.slice(0, -1)
      : options.baseUrl;
    const cleanBaseUrl = baseUrlWithoutMarker.replace(/\/+$/, '');
    // Avoid path duplication: if baseUrl ends with a prefix of apiPath, strip the overlap.
    let combinedPath = apiPath;
    for (let i = 1; i <= apiPath.length; i++) {
      const prefix = apiPath.substring(0, i);
      if (cleanBaseUrl.endsWith(prefix)) {
        combinedPath = apiPath.substring(i);
      }
    }
    return `${cleanBaseUrl}${combinedPath}`;
  }

  return `${typeof window !== 'undefined' ? window.location.origin : ''}${appPath(apiPath)}`;
}

export function generateCurlCommand(options: CurlGeneratorOptions): string | null {
  const { headers, body, baseUrl, requestURL, apiFormat, channelType } = options;

  const parsedBody = typeof body === 'string' ? safeJsonParse(body) : body;
  if (hasDiscardedMedia(parsedBody ?? body)) return null;

  const resolvedApiFormat = inferApiFormat(apiFormat || getApiFormatFromChannelType(channelType), parsedBody);
  const url = resolveExecutionURL({ baseUrl, requestURL }, resolvedApiFormat, parsedBody, channelType);

  if (resolvedApiFormat === 'openai/responses-ws') {
    return generateResponsesWebSocketCommand(headers, parsedBody, url);
  }

  const curlParts = [`curl '${escapeShellValue(url)}'`];

  // Audio transcription/translation use multipart/form-data, not JSON.
  const isMultipartAudio = resolvedApiFormat === 'openai/audio_transcriptions' || resolvedApiFormat === 'openai/audio_translations';
  const isMultipartImage = resolvedApiFormat === 'openai/image_edit' || resolvedApiFormat === 'openai/image_variation';

  if (headers && typeof headers === 'object') {
    const skipHeaders = ['content-length', 'host', 'connection', 'accept-encoding', 'transfer-encoding'];
    // For multipart, curl -F generates its own Content-Type with a fresh boundary;
    // the logged header carries a stale boundary and must be dropped.
    if (isMultipartAudio || isMultipartImage) {
      skipHeaders.push('content-type');
    }
    Object.entries(headers).forEach(([key, value]) => {
      if (!skipHeaders.includes(key.toLowerCase()) && value) {
        const headerValue = String(value).replace(/'/g, "'\\''");
        curlParts.push(`  -H '${key}: ${headerValue}'`);
      }
    });
  }

  if (body && isMultipartAudio) {
    // The logged body replaces the binary file with a placeholder; emit -F flags
    // so the generated cURL is reproducible (user supplies a local file path).
    if (isRecord(parsedBody)) {
      Object.entries(parsedBody).forEach(([key, value]) => {
        if (key === 'file') {
          curlParts.push(`  -F 'file=@/path/to/audio.mp3'`);
          return;
        }
        const values = Array.isArray(value) ? value : [value];
        values.forEach((v) => {
          const fieldValue = escapeShellValue(formatFormValue(v));
          curlParts.push(`  -F '${key}=${fieldValue}'`);
        });
      });
    }
  } else if (body && isMultipartImage) {
    appendImageFormParts(curlParts, parsedBody, resolvedApiFormat);
  } else if (body) {
    const bodyStr = typeof body === 'string' ? body : JSON.stringify(body);
    const escapedBody = bodyStr.replace(/'/g, "'\\''");
    curlParts.push(`  -d '${escapedBody}'`);
  }

  return curlParts.join(' \\\n');
}

function generateResponsesWebSocketCommand(headers: Record<string, unknown> | undefined, body: unknown, url: string): string {
  const websocketURL = toWebSocketURL(url);
  const commandParts = [`npx wscat -c '${escapeShellValue(websocketURL)}'`];

  if (headers && typeof headers === 'object') {
    const skipHeaders = [
      'content-length',
      'host',
      'connection',
      'upgrade',
      'accept-encoding',
      'transfer-encoding',
      'sec-websocket-key',
      'sec-websocket-version',
      'sec-websocket-extensions',
    ];
    Object.entries(headers).forEach(([key, value]) => {
      if (!skipHeaders.includes(key.toLowerCase()) && value) {
        commandParts.push(`  -H '${escapeShellValue(`${key}: ${String(value)}`)}'`);
      }
    });
  }

  const payload: Record<string, unknown> = isRecord(body) ? { ...body } : { input: body };
  delete payload.stream;
  if (!payload.type) {
    payload.type = 'response.create';
  }
  const bodyValue = JSON.stringify(payload) ?? '{}';
  commandParts.push(`  -x '${escapeShellValue(bodyValue)}'`);

  return commandParts.join(' \\\n');
}

function toWebSocketURL(url: string): string {
  if (url.startsWith('https://')) return `wss://${url.slice('https://'.length)}`;
  if (url.startsWith('http://')) return `ws://${url.slice('http://'.length)}`;
  return url;
}

function safeJsonParse(value: string): unknown {
  try {
    return JSON.parse(value);
  } catch {
    return undefined;
  }
}

function inferApiFormat(apiFormat: ApiFormat | undefined, body: unknown): ApiFormat | undefined {
  if (!isImageMultipartBody(body)) {
    return apiFormat;
  }

  if (apiFormat && apiFormat !== 'openai/chat_completions' && apiFormat !== 'openai/responses') {
    return apiFormat;
  }

  return isRecord(body) && typeof body.prompt === 'string' && body.prompt.trim() !== '' ? 'openai/image_edit' : 'openai/image_variation';
}

function isImageMultipartBody(body: unknown): boolean {
  if (!isRecord(body)) {
    return false;
  }

  return 'formFiles' in body || 'image' in body || 'mask' in body;
}

function appendImageFormParts(curlParts: string[], body: unknown, apiFormat: ApiFormat): void {
  if (!isRecord(body)) {
    return;
  }

  const imageCount = getImageCount(body);
  const imageField = apiFormat === 'openai/image_edit' && imageCount > 1 ? 'image[]' : 'image';

  appendImageFileParts(curlParts, imageField, body);

  if ('mask' in body) {
    curlParts.push(`  -F 'mask=@/path/to/mask.png'`);
  }

  Object.entries(body).forEach(([key, value]) => {
    if (key === 'formFiles' || key === 'image' || key === 'mask' || value == null || value === '') {
      return;
    }

    const values = Array.isArray(value) ? value : [value];
    values.forEach((v) => {
      const fieldValue = escapeShellValue(formatFormValue(v));
      curlParts.push(`  -F '${key}=${fieldValue}'`);
    });
  });
}

function appendImageFileParts(curlParts: string[], imageField: string, body: Record<string, unknown>): void {
  if (Array.isArray(body.formFiles)) {
    body.formFiles.forEach((file, index) => {
      const filename =
        isRecord(file) && typeof file.filename === 'string' && file.filename !== '' ? file.filename : `image_${index + 1}.png`;
      curlParts.push(`  -F '${imageField}=@${escapeShellValue(`/path/to/${filename}`)}'`);
    });
    return;
  }

  if (Array.isArray(body.image)) {
    body.image.forEach((_, index) => {
      curlParts.push(`  -F '${imageField}=@/path/to/image_${index + 1}.png'`);
    });
    return;
  }

  if ('image' in body) {
    curlParts.push(`  -F '${imageField}=@/path/to/image.png'`);
  }
}

function getImageCount(body: Record<string, unknown>): number {
  if (Array.isArray(body.formFiles)) {
    return body.formFiles.length;
  }

  if (Array.isArray(body.image)) {
    return body.image.length;
  }

  return 'image' in body ? 1 : 0;
}

function formatFormValue(value: unknown): string {
  if (typeof value === 'string') {
    return value;
  }

  return JSON.stringify(value) ?? String(value);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

export function generateRequestCurl(headers: Record<string, unknown> | undefined, body: unknown, apiFormat?: ApiFormat): string | null {
  return generateCurlCommand({
    headers,
    body,
    apiFormat: apiFormat || 'openai/chat_completions',
  });
}

export function generateExecutionCurl(
  headers: Record<string, unknown> | undefined,
  body: unknown,
  channel?: { baseURL?: string; type?: ChannelType },
  apiFormat?: ApiFormat,
  requestURL?: string
): string | null {
  return generateCurlCommand({
    headers,
    body,
    baseUrl: channel?.baseURL,
    channelType: channel?.type,
    apiFormat,
    requestURL,
  });
}
