// 职责: 识别存档丢弃媒体占位符，防止将其作为可用媒体或完整请求回放。
// 关联文件:
//   frontend/src/features/requests/utils/curl-generator.ts
//   frontend/src/features/requests/components/request-conversation-viewer.tsx
//   frontend/src/features/traces/components/span-section.tsx
// 注意事项:
//   追踪格式转换可能为丢弃后的裸 Base64 字段重新拼接 data URL 前缀。
const DISCARDED_MEDIA = '[AxonHub: Base64 media discarded]';
const MIME_TYPE = /^[a-z0-9!#$&^_.+-]+\/[a-z0-9!#$&^_.+-]+$/i;

function hasMarker(value: string, start: number): boolean {
  if (!value.startsWith(DISCARDED_MEDIA, start)) return false;
  const end = start + DISCARDED_MEDIA.length;
  return value.length === end || (value[end] === ' ' && MIME_TYPE.test(value.slice(end + 1)));
}

export function isDiscardedMedia(value: unknown): boolean {
  if (typeof value !== 'string') return false;
  if (hasMarker(value, 0)) return true;
  if (!value.startsWith('data:')) return false;
  const comma = value.indexOf(',');
  return comma > 0 && hasMarker(value, comma + 1) && value.slice(comma - 7, comma).toLowerCase() === ';base64';
}

const mediaFields = ['image_url', 'video_url', 'audio_url', 'image', 'images', 'mask', 'file_data', 'input_reference', 'url', 'data'];

export function hasDiscardedMedia(value: unknown, field = ''): boolean {
  if (typeof value !== 'object' || value === null) return mediaFields.includes(field) && isDiscardedMedia(value);
  if (Array.isArray(value)) return value.some((item) => hasDiscardedMedia(item, field));
  const fields = value as Record<string, unknown>;
  for (const key in fields) {
    if (key === 'arguments' || key === 'args' || key === 'metadata' || (key === 'input' && fields.type === 'tool_use')) continue;
    if (Object.hasOwn(fields, key) && hasDiscardedMedia(fields[key], key)) return true;
  }
  return false;
}
