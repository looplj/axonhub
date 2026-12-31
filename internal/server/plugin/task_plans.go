// 职责: 按插件安装和提交范围管理任务计划，并将到期的计划持久化入队。
// 关联文件:
//   internal/server/plugin/tasks.go
//   internal/server/plugin/task_submission.go
//   internal/objects/plugin.go
//   internal/ent/schema/plugin_schedule.go
//   internal/server/gql/plugin.resolvers.go
// 注意事项:
//   计划修改与领取共用安装锁。已入队的参数是独立快照。

package plugin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/pluginschedule"
	"github.com/looplj/axonhub/internal/ent/pluginschedulerun"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

const maxTaskPlans = 64

func planBelongsTo(plan objects.PluginTaskPlan, submitter TaskSubmitter) bool {
	return plan.SubmitterID == submitter.UserID && lo.FromPtr(plan.ProjectID) == lo.FromPtr(submitter.ProjectID)
}

func (m *Manager) ListTaskPlans(ctx context.Context, installationID int, key string, submitter TaskSubmitter) ([]objects.PluginTaskPlan, error) {
	return authz.RunAsHost(ctx, m.db, "read plugin task plans", func(ctx context.Context) ([]objects.PluginTaskPlan, error) {
		row, err := m.client(ctx).PluginSchedule.Query().Where(
			pluginschedule.InstallationIDEQ(installationID), pluginschedule.KeyEQ(key),
		).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return lo.Filter(row.Plans, func(plan objects.PluginTaskPlan, _ int) bool {
			return planBelongsTo(plan, submitter)
		}), nil
	})
}

func (m *Manager) SaveTaskPlan(ctx context.Context, installationID int, key string, submitter TaskSubmitter, plan objects.PluginTaskPlan) (objects.PluginTaskPlan, error) {
	plan.Name = strings.TrimSpace(plan.Name)
	plan.Cron = strings.TrimSpace(plan.Cron)
	plan.Timezone = scheduleTimezone(strings.TrimSpace(plan.Timezone))
	if plan.Name == "" || len(plan.Name) > 128 {
		return objects.PluginTaskPlan{}, xerrors.ValidationError("plugin task plan name must contain 1 to 128 bytes")
	}
	if _, _, err := parsePluginSchedule(plan.Cron, plan.Timezone); err != nil {
		return objects.PluginTaskPlan{}, xerrors.ValidationError(err.Error())
	}
	input, err := validatedTaskInput(plan.Input)
	if err != nil {
		return objects.PluginTaskPlan{}, err
	}
	plan.Input = input
	plan.SubmitterID, plan.ProjectID = submitter.UserID, submitter.ProjectID
	err = m.editTaskPlans(ctx, installationID, key, func(ctx context.Context, row *ent.PluginSchedule) error {
		client := m.client(ctx)
		if err := checkTaskProject(ctx, client, plan.ProjectID); err != nil {
			return err
		}
		plan.LastSlot = time.Now().UTC().Truncate(time.Minute).Unix()
		if plan.ID == "" {
			if len(row.Plans) >= maxTaskPlans {
				return xerrors.ValidationError("plugin task has reached its plan limit")
			}
			plan.ID = uuid.NewString()
			row.Plans = append(row.Plans, plan)
		} else {
			index := findTaskPlan(row.Plans, plan.ID, submitter)
			if index < 0 {
				return errors.New("plugin task plan not found")
			}
			row.Plans[index] = plan
		}
		return client.PluginSchedule.UpdateOneID(row.ID).SetPlans(row.Plans).Exec(ctx)
	})
	return plan, err
}

func (m *Manager) DeleteTaskPlan(ctx context.Context, installationID int, key, planID string, submitter TaskSubmitter) error {
	return m.editTaskPlans(ctx, installationID, key, func(ctx context.Context, row *ent.PluginSchedule) error {
		index := findTaskPlan(row.Plans, planID, submitter)
		if index < 0 {
			return errors.New("plugin task plan not found")
		}
		client := m.client(ctx)
		if err := client.PluginSchedule.UpdateOneID(row.ID).SetPlans(slices.Delete(row.Plans, index, index+1)).Exec(ctx); err != nil {
			return err
		}
		_, err := client.PluginScheduleRun.Update().Where(
			pluginschedulerun.ScheduleIDEQ(row.ID), pluginschedulerun.PlanIDEQ(planID),
			pluginschedulerun.StatusEQ(runStatusQueued),
		).SetStatus("canceled").SetFinishedAt(time.Now().UTC()).Save(ctx)
		return err
	})
}

func findTaskPlan(plans []objects.PluginTaskPlan, planID string, submitter TaskSubmitter) int {
	return slices.IndexFunc(plans, func(plan objects.PluginTaskPlan) bool {
		return plan.ID == planID && planBelongsTo(plan, submitter)
	})
}

func (m *Manager) editTaskPlans(ctx context.Context, installationID int, key string, edit func(context.Context, *ent.PluginSchedule) error) error {
	_, err := authz.RunAsHost(ctx, m.db, "edit plugin task plans", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, m.runInTx(ctx, func(ctx context.Context) error {
			if err := m.lockInstallation(ctx, installationID); err != nil {
				return err
			}
			current, err := m.oneRecord(ctx, installationID)
			if err != nil {
				return err
			}
			if task, ok := current.Manifest.Tasks[key]; !ok || !task.AllowPageSubmit {
				return xerrors.ForbiddenError("plugin task does not allow page submission")
			}
			row, err := m.client(ctx).PluginSchedule.Query().Where(
				pluginschedule.InstallationIDEQ(installationID), pluginschedule.KeyEQ(key),
			).Only(ctx)
			if err != nil {
				return err
			}
			return edit(ctx, row)
		})
	})
	return err
}

func taskPlanDue(plan objects.PluginTaskPlan, slot time.Time) bool {
	if plan.Paused || plan.LastSlot >= slot.Unix() {
		return false
	}
	expr, loc, err := parsePluginSchedule(plan.Cron, plan.Timezone)
	return err == nil && expr.Next(slot.Add(-time.Minute).In(loc)).Equal(slot)
}

func (m *Manager) enqueueDueTaskPlans(ctx context.Context, installationID, scheduleID int, slot time.Time) error {
	return m.runInTx(ctx, func(ctx context.Context) error {
		if err := m.lockInstallation(ctx, installationID); err != nil {
			return err
		}
		now := time.Now().UTC()
		if !now.Truncate(time.Minute).Equal(slot) {
			return nil
		}
		current, err := m.oneRecord(ctx, installationID)
		if err != nil || !current.Enabled {
			return err
		}
		client := m.client(ctx)
		row, err := client.PluginSchedule.Get(ctx, scheduleID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !current.Manifest.Tasks[row.Key].AllowPageSubmit {
			return nil
		}
		changed := false
		for i, plan := range row.Plans {
			if !taskPlanDue(plan, slot) {
				continue
			}
			if err := checkTaskQueueCapacity(ctx, client, row.ID); err != nil {
				if errors.Is(err, errTaskQueueFull) {
					break
				}
				return err
			}
			if err := checkTaskProject(ctx, client, plan.ProjectID); err != nil {
				var coded *xerrors.CodedError
				if errors.As(err, &coded) && coded.Code == xerrors.ErrCodeForbidden {
					continue
				}
				return err
			}
			create := client.PluginScheduleRun.Create().SetScheduleID(row.ID).SetPlanID(plan.ID).
				SetScheduledAt(slot).SetQueuedAt(now).SetStartedAt(now).SetStatus(runStatusQueued).
				SetSubmitterID(plan.SubmitterID).SetNillableProjectID(plan.ProjectID)
			if len(plan.Input) != 0 {
				create.SetInput(plan.Input)
			}
			if err := create.Exec(ctx); err != nil {
				return err
			}
			row.Plans[i].LastSlot = slot.Unix()
			changed = true
		}
		if !changed {
			return nil
		}
		if err := client.PluginSchedule.UpdateOneID(row.ID).SetPlans(row.Plans).Exec(ctx); err != nil {
			return err
		}
		return pruneTaskHistory(ctx, client, row.ID)
	})
}
