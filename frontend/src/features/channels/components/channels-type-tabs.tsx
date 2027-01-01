import { useMemo, memo } from 'react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { useHorizontalScroll } from '@/hooks/use-horizontal-scroll';
import type { ChannelTypeCount } from '../data/channels';
import { CHANNEL_CONFIGS, getProvider } from '../data/config_channels';
import type { ChannelType } from '../data/schema';
import { selectVisibleChannelTypeGroups } from '../data/channel-tabs';

interface ChannelsTypeTabsProps {
  typeCounts: ChannelTypeCount[];
  selectedTab: string;
  onTabChange: (tab: string) => void;
  className?: string;
}

export const ChannelsTypeTabs = memo(function ChannelsTypeTabs({ typeCounts, selectedTab, onTabChange, className }: ChannelsTypeTabsProps) {
  const { t } = useTranslation();
  const scrollRef = useHorizontalScroll<HTMLDivElement>();

  const groupedTypes = useMemo(
    () => selectVisibleChannelTypeGroups(typeCounts, selectedTab, (type) => getProvider(type as ChannelType)),
    [typeCounts, selectedTab]
  );

  // Calculate total count for "all" tab
  const totalCount = useMemo(() => {
    return typeCounts.reduce((sum, { count }) => sum + count, 0);
  }, [typeCounts]);

  if (groupedTypes.length === 0) return null;

  // Get icon for a provider
  const getIcon = (provider: string) => {
    const config = CHANNEL_CONFIGS[provider as keyof typeof CHANNEL_CONFIGS];
    return config?.icon;
  };

  return (
    <div className={cn('mb-3 sm:mb-6 w-full overflow-hidden', className)}>
      <div
        ref={scrollRef}
        className='hide-scroll flex flex-nowrap items-center gap-2 overflow-x-auto scroll-smooth'
      >
        {/* All tab */}
        <button
          data-testid='channel-type-tab-all'
          aria-pressed={selectedTab === 'all'}
          onClick={() => onTabChange('all')}
          className={cn(
            'flex shrink-0 items-center gap-2 rounded-full px-4 py-1.5 text-sm font-medium whitespace-nowrap transition-all',
            selectedTab === 'all'
              ? 'bg-primary text-primary-foreground shadow-primary/20 shadow-md'
              : 'bg-card border-border text-foreground hover:border-primary hover:text-primary border'
          )}
        >
          {t('channels.tabs.all')}{' '}
          <span
            className={cn(
              'bg-muted text-muted-foreground ml-1 rounded-full px-1.5 text-xs',
              selectedTab === 'all' && 'bg-primary-foreground/20 text-primary-foreground'
            )}
          >
            {totalCount}
          </span>
        </button>

        {/* Type tabs */}
        {groupedTypes.map(({ provider, totalCount }) => {
          const Icon = getIcon(provider);
          return (
            <button
              key={provider}
              data-testid={`channel-type-tab-${provider}`}
              aria-pressed={selectedTab === provider}
              onClick={() => onTabChange(provider)}
              className={cn(
                'flex shrink-0 items-center gap-2 rounded-full px-4 py-1.5 text-sm font-medium whitespace-nowrap transition-all',
                selectedTab === provider
                  ? 'bg-primary text-primary-foreground shadow-primary/20 shadow-md'
                  : 'bg-card border-border text-foreground hover:border-primary hover:text-primary border'
              )}
            >
              {Icon && <Icon size={16} />}
              {t(`channels.types.${provider}`)}{' '}
              <span
                className={cn(
                  'bg-muted text-muted-foreground rounded-full px-1.5 text-xs',
                  selectedTab === provider && 'bg-primary-foreground/20 text-primary-foreground'
                )}
              >
                {totalCount}
              </span>
            </button>
          );
        })}
      </div>
    </div>
  );
});
