// 职责: 为渠道模型价格弹窗计算「模型库美元价格 → 系统货币」的默认汇率。
// 关联文件:
//   frontend/src/features/channels/components/channels-model-price-dialog.tsx
//   frontend/src/features/system/data/system.ts
// 注意事项:
//   模型库价格是美元；系统货币为 USD 等非 CNY 时不换算，默认汇率是 1。
//   系统货币未知（尚未加载，或无 read_settings 权限）时返回 null，不能猜默认值。
//   7.14 仅作为 CNY 的 USD→CNY 兜底值；用户通过「设为默认」保存的有效汇率优先。

export const USD_TO_CNY_FALLBACK_RATE = 7.14;

export function isValidDefaultExchangeRate(rate: unknown): rate is number {
  return typeof rate === 'number' && Number.isFinite(rate) && rate > 0;
}

function getFallbackExchangeRate(currencyCode: string): number {
  return currencyCode.toUpperCase() === 'CNY' ? USD_TO_CNY_FALLBACK_RATE : 1;
}

export function resolveDefaultExchangeRate(stored: unknown, currencyCode?: string | null): number | null {
  if (isValidDefaultExchangeRate(stored)) return stored;
  return currencyCode ? getFallbackExchangeRate(currencyCode) : null;
}
