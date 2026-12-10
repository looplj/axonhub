// 职责: 为渠道模型价格弹窗计算「模型库美元价格 → 系统货币」的默认汇率。
// 关联文件:
//   frontend/src/features/channels/components/channels-model-price-dialog.tsx
//   frontend/src/features/system/data/system.ts
// 注意事项:
//   模型库价格是美元；系统货币为 USD（或尚未加载）时不能换算，默认汇率必须是 1。
//   7.14 仅作为 CNY 的 USD→CNY 兜底值；用户通过「设为默认」保存的有效汇率优先。

export const USD_TO_CNY_FALLBACK_RATE = 7.14;

export function isValidDefaultExchangeRate(rate: unknown): rate is number {
  return typeof rate === 'number' && Number.isFinite(rate) && rate > 0;
}

export function getFallbackExchangeRate(currencyCode?: string | null): number {
  return currencyCode?.toUpperCase() === 'CNY' ? USD_TO_CNY_FALLBACK_RATE : 1;
}

export function resolveDefaultExchangeRate(stored: unknown, currencyCode?: string | null): number {
  return isValidDefaultExchangeRate(stored) ? stored : getFallbackExchangeRate(currencyCode);
}
