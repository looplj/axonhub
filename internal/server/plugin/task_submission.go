// 职责: 持久化手动任务的提交参数，并按提交者和项目读取运行状态。
// 关联文件:
//   internal/server/plugin/tasks.go
//   internal/server/plugin/task_manifest.go
//   internal/server/gql/plugin.resolvers.go
//   internal/ent/schema/plugin_schedule.go
// 注意事项:
//   提交身份用于审计和历史隔离。后台脚本继续使用插件安装身份。

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/pluginschedule"
	"github.com/looplj/axonhub/internal/ent/pluginschedulerun"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

const (
	maxTaskInputBytes = 16 << 10
	maxQueuedTaskRuns = 20
)

type TaskSubmitter struct {
	UserID    int
	ProjectID *int
}

type TaskSubmission struct {
	Submitter TaskSubmitter
	Input     objects.JSONRawMessage
	FromPage  bool
}

// EnqueueTask persists work for a submitter authorized by the calling endpoint.
func (m *Manager) EnqueueTask(ctx context.Context, installationID int, key string, submission TaskSubmission) (*ent.PluginScheduleRun, error) {
	if submission.Submitter.UserID <= 0 {
		return nil, xerrors.ForbiddenError("plugin task requires a signed-in submitter")
	}
	if activeTaskPlugin(m.Current(), installationID) == nil {
		return nil, errors.New("plugin is not active")
	}
	input, err := validatedTaskInput(submission.Input)
	if err != nil {
		return nil, err
	}

	return authz.RunAsHost(ctx, m.db, "enqueue plugin task", func(ctx context.Context) (*ent.PluginScheduleRun, error) {
		var run *ent.PluginScheduleRun
		err := m.runInTx(ctx, func(ctx context.Context) error {
			// Serialize with disable, removal, and other submissions before checking the manifest.
			if err := m.lockInstallation(ctx, installationID); err != nil {
				return err
			}
			current, err := m.oneRecord(ctx, installationID)
			if err != nil {
				return err
			}
			if !current.Enabled {
				return errors.New("plugin is not active")
			}
			task, ok := current.Manifest.Tasks[key]
			if !ok {
				return errors.New("plugin task not found")
			}
			if submission.FromPage && !task.AllowPageSubmit {
				return xerrors.ForbiddenError("plugin task does not allow page submission")
			}

			client := m.client(ctx)
			if err := checkTaskProject(ctx, client, submission.Submitter.ProjectID); err != nil {
				return err
			}
			row, err := client.PluginSchedule.Query().Where(
				pluginschedule.InstallationIDEQ(installationID), pluginschedule.KeyEQ(key),
			).Only(ctx)
			if err != nil {
				return err
			}
			if err := checkTaskQueueCapacity(ctx, client, row.ID); err != nil {
				return err
			}
			now := time.Now().UTC()
			create := client.PluginScheduleRun.Create().SetScheduleID(row.ID).
				SetSubmitterID(submission.Submitter.UserID).SetNillableProjectID(submission.Submitter.ProjectID).
				SetQueuedAt(now).SetStartedAt(now).SetStatus(runStatusQueued)
			if len(input) != 0 {
				create.SetInput(input)
			}
			run, err = create.Save(ctx)
			if err != nil {
				return err
			}
			return pruneTaskHistory(ctx, client, row.ID)
		})
		if err != nil {
			return nil, err
		}
		return run, nil
	})
}

func validatedTaskInput(value objects.JSONRawMessage) (objects.JSONRawMessage, error) {
	if len(value) > maxTaskInputBytes {
		return nil, xerrors.ValidationError("plugin task input exceeds 16 KiB")
	}
	input := bytes.TrimSpace(value)
	if len(input) > 0 && (input[0] != '{' || !json.Valid(input)) {
		return nil, xerrors.ValidationError("plugin task input must be a JSON object")
	}
	return input, nil
}

func checkTaskProject(ctx context.Context, client *ent.Client, id *int) error {
	if id == nil {
		return nil
	}
	exists, err := client.Project.Query().Where(project.IDEQ(*id), project.StatusEQ(project.StatusActive)).Exist(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return xerrors.ForbiddenError("plugin task project is unavailable")
	}
	return nil
}

func checkTaskQueueCapacity(ctx context.Context, client *ent.Client, scheduleID int) error {
	count, err := client.PluginScheduleRun.Query().Where(
		pluginschedulerun.ScheduleIDEQ(scheduleID), pluginschedulerun.StatusEQ(runStatusQueued),
	).Count(ctx)
	if err == nil && count >= maxQueuedTaskRuns {
		return errTaskQueueFull
	}
	return err
}

// ListSubmittedTaskRuns returns history within the authorized installation, user and project.
func (m *Manager) ListSubmittedTaskRuns(ctx context.Context, installationID int, key string, submitter TaskSubmitter, runID *int) ([]*ent.PluginScheduleRun, error) {
	return authz.RunAsHost(ctx, m.db, "read submitted plugin task runs", func(ctx context.Context) ([]*ent.PluginScheduleRun, error) {
		var runs []*ent.PluginScheduleRun
		err := m.runInTx(ctx, func(ctx context.Context) error {
			client := m.client(ctx)
			row, err := client.PluginSchedule.Query().Where(
				pluginschedule.InstallationIDEQ(installationID), pluginschedule.KeyEQ(key),
			).Only(ctx)
			if ent.IsNotFound(err) {
				return nil
			}
			if err != nil {
				return err
			}
			query := client.PluginScheduleRun.Query().Where(
				pluginschedulerun.ScheduleIDEQ(row.ID), pluginschedulerun.SubmitterIDEQ(submitter.UserID),
			)
			if submitter.ProjectID == nil {
				query.Where(pluginschedulerun.ProjectIDIsNil())
			} else {
				query.Where(pluginschedulerun.ProjectIDEQ(*submitter.ProjectID))
			}
			if runID != nil {
				query.Where(pluginschedulerun.IDEQ(*runID))
			}
			runs, err = query.Order(pluginschedulerun.ByID(entsql.OrderDesc())).Limit(scheduleHistory).All(ctx)
			if err != nil {
				return err
			}
			updateTaskRunStatuses(row, runs, time.Now())
			return nil
		})
		return runs, err
	})
}
