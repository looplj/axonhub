// 职责: 启动全局根组件，并在公共 API key 用量页卸载账户标题查询。
// 关联文件:
//   frontend/src/features/system/data/system.ts
//   frontend/src/routes/(public)/api-key-usage.tsx
//   frontend/src/stores/authStore.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   useBrandSettings 内部 usePermissions 会无条件挂载 useMe；公共页不能只把查询标记为禁用。
import { useEffect } from 'react';
import { QueryClient } from '@tanstack/react-query';
import { createRootRouteWithContext, Outlet, useLocation } from '@tanstack/react-router';
import { useAuthStore } from '@/stores/authStore';
import { Toaster } from '@/components/ui/sonner';
import { CommandMenu } from '@/components/command-menu';
import { InitializationGuard } from '@/components/initialization-guard';
import { NavigationProgress } from '@/components/navigation-progress';
import GeneralError from '@/features/errors/general-error';
import NotFoundError from '@/features/errors/not-found-error';
import { useBrandSettings } from '@/features/system/data/system';

function AccountDocumentTitleSync() {
  const accessToken = useAuthStore((state) => state.auth.accessToken);
  const hasToken = Boolean(accessToken);
  const { data: brandSettings } = useBrandSettings({ enabled: hasToken });

  useEffect(() => {
    document.title = (hasToken && brandSettings?.title) || 'AxonHub';
  }, [brandSettings?.title, hasToken]);

  return null;
}

function DocumentTitleSync() {
  const isAPIKeyUsagePage = useLocation({
    select: (location) => location.pathname === '/api-key-usage',
  });

  useEffect(() => {
    if (isAPIKeyUsagePage) document.title = 'AxonHub';
  }, [isAPIKeyUsagePage]);

  // Unmount this branch entirely for credential-only usage. usePermissions
  // calls useMe unconditionally, and an expired user JWT must not affect this page.
  return isAPIKeyUsagePage ? null : <AccountDocumentTitleSync />;
}

export const Route = createRootRouteWithContext<{
  queryClient: QueryClient;
}>()({
  component: () => {
    return (
      <>
        <DocumentTitleSync />
        <NavigationProgress />
        <InitializationGuard>
          <Outlet />
        </InitializationGuard>
        <CommandMenu />
        <Toaster duration={3000} />
      </>
    );
  },
  notFoundComponent: NotFoundError,
  errorComponent: GeneralError,
});
