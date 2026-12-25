import type { ProxyType } from './channels-proxy-dialog';

export type FetchModelsProxyType = 'disabled' | 'environment' | 'url';

export interface FetchModelsFormProxy {
  url?: string;
  username?: string;
  password?: string;
}

export interface FetchModelsProxyPayload extends FetchModelsFormProxy {
  type: FetchModelsProxyType;
}

// The create/duplicate dialog renders proxy controls, so the current form
// values are what the user selected. The edit dialog has no proxy editor: it
// must omit the override so the backend resolves the latest saved channel
// proxy instead of replaying the snapshot captured when the dialog opened.
export function buildFetchModelsProxy(params: {
  isEdit: boolean;
  proxyType: ProxyType;
  proxyConfig?: FetchModelsFormProxy;
}): FetchModelsProxyPayload | undefined {
  if (params.isEdit) {
    return undefined;
  }

  return {
    ...(params.proxyConfig ?? {}),
    type: params.proxyType as FetchModelsProxyType,
  };
}
