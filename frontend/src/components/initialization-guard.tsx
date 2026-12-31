import { useEffect } from 'react';
import { useState } from 'react';
import { useLocation, useRouter } from '@tanstack/react-router';
import { useAuthStore } from '@/stores/authStore';
import { Skeleton } from '@/components/ui/skeleton';
import { useSystemStatus } from '@/features/auth/data/initialization';

interface InitializationGuardProps {
  children: React.ReactNode;
}

export function InitializationGuard({ children }: InitializationGuardProps) {
  const router = useRouter();
  const isInitializationPage = useLocation({ select: ({ pathname }) => pathname === '/initialization' });
  const { data: systemStatus, isLoading, error } = useSystemStatus();
  const { accessToken } = useAuthStore((state) => state.auth);
  const [isNavigating, setIsNavigating] = useState(false);

  useEffect(() => {
    // Only redirect if we have data and system is not initialized
    if (systemStatus && !systemStatus.isInitialized && !isInitializationPage) {
      setIsNavigating(true);
      //@ts-ignore
      router.navigate({ to: '/initialization' }).finally(() => {
        setIsNavigating(false);
      });
    }
  }, [systemStatus, isInitializationPage, router]);

  // Once setup is complete the initialization form must not be reachable.
  const shouldLeaveInitialization = !!systemStatus?.isInitialized && isInitializationPage;

  useEffect(() => {
    if (shouldLeaveInitialization) {
      router.navigate({ to: accessToken ? '/' : '/sign-in', replace: true });
    }
  }, [shouldLeaveInitialization, accessToken, router]);

  // Show loading skeleton while checking system status
  if (isLoading) {
    return (
      <div className='flex h-screen items-center justify-center'>
        <div className='space-y-4'>
          <Skeleton className='h-8 w-48' />
          <Skeleton className='h-4 w-32' />
        </div>
      </div>
    );
  }

  // Show error if failed to check system status
  if (error) {
    return (
      <div className='flex h-screen items-center justify-center'>
        <div className='text-center'>
          <h1 className='text-2xl font-bold text-red-600'>System Error</h1>
          <p className='text-muted-foreground'>Failed to check system status</p>
        </div>
      </div>
    );
  }

  // If system is not initialized and we're not on initialization page, don't render children
  // But allow navigation to complete naturally
  if ((systemStatus && !systemStatus.isInitialized && !isInitializationPage) || isNavigating || shouldLeaveInitialization) {
    // Don't return null immediately - let the navigation complete
    // The useEffect will handle the redirect
    return (
      <div className='flex h-screen items-center justify-center'>
        <div className='space-y-4'>
          <Skeleton className='h-8 w-48' />
          <Skeleton className='h-4 w-32' />
        </div>
      </div>
    );
  }

  return <>{children}</>;
}
