// 职责: 将请求体字节数格式化为表格展示文本。
// 关联文件:
//   frontend/src/features/requests/components/requests-columns.tsx
//   frontend/src/locales/en/requests.json
//   frontend/src/locales/zh-CN/requests.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

const BYTE_UNIT = 1024;
const MEGABYTE_UNIT = BYTE_UNIT * BYTE_UNIT;

export function formatRequestBodySize(bytes: number | null | undefined): string {
  if (bytes == null || !Number.isFinite(bytes) || bytes <= 0) {
    return '-';
  }

  if (bytes < BYTE_UNIT) {
    return `${Math.round(bytes)} B`;
  }

  if (bytes < MEGABYTE_UNIT) {
    return `${(bytes / BYTE_UNIT).toFixed(1)} KB`;
  }

  return `${(bytes / MEGABYTE_UNIT).toFixed(2)} MB`;
}
