// 职责: 将日历字段中的日期字符串转换为本地日期，避免时区偏移。
// 关联文件:
//   frontend/src/components/price-schedule-editor.tsx
//   frontend/src/features/models/components/models-action-dialog.tsx
// 注意事项:
//   YYYY-MM 和 YYYY-MM-DD 按本地时间解析；其他字符串保持原 Date 解析行为。
export function parseCalendarDate(value: string): Date {
  const match = /^(\d{4})-(\d{2})(?:-(\d{2}))?$/.exec(value);
  if (!match) return new Date(value);

  const year = Number(match[1]);
  const date = new Date(year, Number(match[2]) - 1, Number(match[3] ?? 1));
  if (year < 100) date.setFullYear(year);
  return date;
}
