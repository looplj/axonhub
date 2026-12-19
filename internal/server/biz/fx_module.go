package biz

import (
	"context"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

var Module = fx.Module("biz",
	fx.Provide(NewLiveStreamRegistry),
	fx.Provide(NewSystemService),
	fx.Provide(NewWebhookNotifier),
	fx.Provide(NewAuthService),
	fx.Provide(NewChannelService),
	fx.Provide(NewRequestServiceWithWriteBehind),
	fx.Invoke(func(lc fx.Lifecycle, svc *RequestService) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.StartWriteBehind(ctx)
			},
			OnStop: func(ctx context.Context) error {
				svc.StopWriteBehind(ctx)
				return nil
			},
		})
	}),
	fx.Provide(NewUsageLogService),
	fx.Provide(NewVideoService),
	fx.Provide(NewUserService),
	fx.Provide(NewInvitationService),
	fx.Provide(NewAPIKeyService),
	fx.Provide(NewProjectService),
	fx.Provide(NewRoleService),
	fx.Provide(NewThreadService),
	fx.Provide(NewTraceService),
	fx.Invoke(func(lc fx.Lifecycle, svc *TraceService) {
		lc.Append(fx.Hook{OnStop: func(context.Context) error { svc.identities.stop(); return nil }})
	}),
	fx.Provide(NewDataStorageService),
	fx.Provide(NewChannelOverrideTemplateService),
	fx.Provide(NewModelService),
	fx.Provide(NewModelCacheService),
	fx.Invoke(func(lc fx.Lifecycle, svc *ModelCacheService) {
		lc.Append(fx.Hook{OnStop: func(context.Context) error { svc.Stop(); return nil }})
	}),
	fx.Provide(NewChannelProbeService),
	fx.Provide(NewPromptService),
	fx.Provide(NewPromptProtectionRuleService),
	fx.Provide(NewQuotaService),
	fx.Provide(NewProviderQuotaService),
	fx.Provide(NewOIDCService),
	fx.Provide(NewAPIKeyProfileTemplateService),
	fx.Provide(NewCatalogService),
	fx.Invoke(func(channelSvc *ChannelService, quotaSvc *ProviderQuotaService) {
		channelSvc.SetChannelProviderQuotaInvalidator(quotaSvc)
		quotaSvc.SetQuotaKeyReconciler(channelSvc)
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *APIKeyService) {
		lc.Append(fx.Hook{
			OnStop: func(ctx context.Context) error {
				svc.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, registry *LiveStreamRegistry) {
		var cancel context.CancelFunc
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				var bgCtx context.Context
				bgCtx, cancel = context.WithCancel(context.Background())
				registry.StartSweeper(bgCtx)
				return nil
			},
			OnStop: func(ctx context.Context) error {
				if cancel != nil {
					cancel()
				}
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *ChannelService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				svc.loadCodexRelease(ctx)
				go func() {
					defer func() {
						if r := recover(); r != nil {
							log.Error(context.Background(), "refreshCodexRelease panicked", log.Any("panic", r))
						}
					}()
					svc.refreshCodexRelease(context.Background())
				}()
				go func() {
					defer func() {
						if r := recover(); r != nil {
							log.Error(context.Background(), "initChannelPerformances panicked", log.Any("panic", r))
						}
					}()
					svc.initChannelPerformances(context.Background())
				}()
				return svc.RegisterScheduledTasks(ctx, s)
			},
			OnStop: func(ctx context.Context) error {
				svc.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *DataStorageService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.RegisterScheduledTasks(ctx, s)
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *ChannelProbeService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.RegisterScheduledTasks(ctx, s)
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *PromptService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.RegisterScheduledTasks(ctx, s)
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *PromptProtectionRuleService) {
		lc.Append(fx.Hook{
			OnStop: func(ctx context.Context) error {
				svc.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *ProviderQuotaService, channelSvc *ChannelService, systemSvc *SystemService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				if err := svc.RegisterScheduledTasks(ctx, s); err != nil {
					return err
				}
				go func() {
					migrationCtx := context.Background()
					if err := (&quotaRoutingMigrator{system: systemSvc, channels: channelSvc}).Migrate(migrationCtx); err != nil {
						log.Error(migrationCtx, "quota routing migration failed", log.Cause(err))
						return
					}
				}()
				return nil
			},
		})
	}),
)
