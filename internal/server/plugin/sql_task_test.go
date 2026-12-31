// 职责: 验证动态 SQL 的完整授权、主库撤权和插件定时任务的数据库领取。
// 关联文件:
//
//	internal/server/plugin/hostapi_sql.go
//	internal/server/plugin/tasks.go
//	internal/server/plugin/manager_test.go

package plugin

import (
	"context"
	"strconv"
	"testing"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/migrate"
	"github.com/looplj/axonhub/internal/ent/pluginschedule"
	"github.com/looplj/axonhub/internal/objects"
)

func TestPluginDynamicSQLFullGrant(t *testing.T) {
	testPluginDynamicSQLFullGrant(t, newPluginDB(t))
}

func testPluginDynamicSQLFullGrant(t *testing.T, client *ent.Client) {
	t.Helper()
	manager := newTestManager(t, client)
	ctx := pluginCtx()
	source := `
export function test(ctx) {
  try {
    const bind = ctx.sql.dialect === "postgres" ? "$1" : "?";
    ctx.sql.exec("CREATE TABLE IF NOT EXISTS plugin_sql_test (test_value TEXT NOT NULL)");
    ctx.sql.exec("INSERT INTO plugin_sql_test (test_value) VALUES (" + bind + ")", ["hello 'SQL'"]);
    const column = "test_value";
    return ctx.sql.query("SELECT " + column + " FROM plugin_sql_test WHERE test_value = " + bind, ["hello 'SQL'"]);
  } catch (error) {
    return {code: error.code};
  }
}
`
	installed := installUI(t, manager, uiZip(t, func(_ *testing.T, manifest map[string]any) {
		manifest["id"] = "acme.sql-test"
		manifest["permissions"] = []string{"sql"}
	}, map[string]string{"plugin.js": source, "ui/page.html": "<html></html>"}))
	invoke := func() string {
		res, err := manager.Invoke(context.Background(), InvokeRequest{InstallationID: installed.ID, Export: "test"})
		require.NoError(t, err)
		return string(res.Value)
	}
	require.NoError(t, manager.Enable(ctx, installed.ID, nil, nil))
	require.JSONEq(t, `{"code":"PERMISSION_DENIED"}`, invoke())

	require.NoError(t, manager.Enable(ctx, installed.ID, []string{"sql"}, nil))
	require.JSONEq(t, `{"columns":["test_value"],"rows":[["hello 'SQL'"]]}`, invoke())

	// A different server can revoke the grant before this runtime refreshes.
	require.NoError(t, client.Plugin.UpdateOneID(installed.ID).SetGrantedPermissions([]string{}).Exec(ctx))
	require.Contains(t, manager.Current().ByID(installed.ID).GrantedPermissions, "sql")
	require.JSONEq(t, `{"code":"PERMISSION_DENIED"}`, invoke())
}

func TestPluginTasksClaimAndExecute(t *testing.T) {
	testPluginTasksClaimAndExecute(t, newPluginDB(t))
}

func testPluginTasksClaimAndExecute(t *testing.T, client *ent.Client) {
	t.Helper()
	manager := newTestManager(t, client)
	peer := newTestManager(t, client)
	ctx := pluginCtx()
	source := `
export function onTask(ctx, run) {
  if (!["manual", "scheduled"].includes(run.trigger) || (run.trigger === "manual") !== (run.scheduledAt === null)) {
    throw new Error("unexpected task trigger");
  }
  const bind = ctx.sql.dialect === "postgres" ? "$1" : "?";
  ctx.sql.exec("CREATE TABLE IF NOT EXISTS plugin_scheduled_test (test_key TEXT)");
  ctx.sql.exec("INSERT INTO plugin_scheduled_test (test_key) VALUES (" + bind + ")", [run.key]);
  ctx.kv.set("result", String(ctx.sql.query("SELECT COUNT(*) FROM plugin_scheduled_test").rows[0][0]));
}
`
	installed := installUI(t, manager, uiZip(t, func(_ *testing.T, manifest map[string]any) {
		manifest["id"] = "acme.schedule-test"
		manifest["permissions"] = []string{"sql"}
		manifest["tasks"] = map[string]objects.PluginTaskSpec{
			"report": {Schedule: objects.PluginScheduleSpec{Cron: "* * * * *"}},
		}
	}, map[string]string{"plugin.js": source, "ui/page.html": "<html></html>"}))
	require.NoError(t, manager.Enable(ctx, installed.ID, []string{"sql"}, nil))
	require.NoError(t, peer.ForceRefresh(ctx))

	// Another instance can update the stored package before these runtimes refresh.
	cachedSHA := manager.Current().ByID(installed.ID).PackageSHA256
	nextSHA := sha256Hex([]byte("another plugin package"))
	require.NotEqual(t, cachedSHA, nextSHA)
	require.NoError(t, client.Plugin.UpdateOneID(installed.ID).SetPackageSha256(nextSHA).Exec(ctx))
	require.Equal(t, cachedSHA, manager.Current().ByID(installed.ID).PackageSHA256)

	slot := time.Now().UTC().Add(-time.Hour).Truncate(time.Minute)
	run, err := manager.claimTask(ctx, installed.ID, "report", taskTrigger{slot: &slot}, slot.Add(time.Second))
	require.NoError(t, err)
	require.NotNil(t, run)

	duplicate, err := peer.claimTask(ctx, installed.ID, "report", taskTrigger{slot: &slot}, slot.Add(time.Second))
	require.NoError(t, err)
	require.Nil(t, duplicate)

	next := slot.Add(time.Minute)
	duplicate, err = peer.claimTask(ctx, installed.ID, "report", taskTrigger{slot: &next}, next)
	require.NoError(t, err)
	require.Nil(t, duplicate)
	require.NoError(t, manager.finishTask(ctx, installed.ID, run, "succeeded", slot.Add(30*time.Second)))

	// Another tick in the skipped minute cannot reclaim that slot.
	duplicate, err = peer.claimTask(ctx, installed.ID, "report", taskTrigger{slot: &next}, next)
	require.NoError(t, err)
	require.Nil(t, duplicate)

	manual, err := manager.RunTask(ctx, installed.ID, "report")
	require.NoError(t, err)
	require.Equal(t, "succeeded", manual.Status)
	require.Nil(t, manual.ScheduledAt)
	require.NoError(t, client.Plugin.UpdateOneID(installed.ID).SetPackageSha256(cachedSHA).Exec(ctx))

	state, err := peer.ListTasks(ctx, installed.ID)
	require.NoError(t, err)
	require.Len(t, state, 1)
	require.Len(t, state[0].Runs, 2)
	require.Equal(t, manual.ID, state[0].Runs[0].ID)
	require.NotNil(t, state[0].NextRunAt)
	entry, err := manager.KVGet(ctx, installed.PluginID, installed.ID, "default", "result")
	require.NoError(t, err)
	require.NotNil(t, entry)
	require.Equal(t, "1", entry.Value)

	minute := time.Now().Truncate(time.Minute)
	manager.scanTasks(ctx)
	require.Eventually(t, func() bool {
		return !manager.scanningTasks.Load() && len(manager.taskSlots) == 0
	}, time.Second, 10*time.Millisecond)
	// A tick can cross the minute boundary before its worker picks up the task.
	if !time.Now().Truncate(time.Minute).Equal(minute) {
		manager.scanTasks(ctx)
		require.Eventually(t, func() bool {
			return !manager.scanningTasks.Load() && len(manager.taskSlots) == 0
		}, time.Second, 10*time.Millisecond)
	}
	state, err = peer.ListTasks(ctx, installed.ID)
	require.NoError(t, err)
	require.Greater(t, state[0].Runs[0].ID, manual.ID)
	require.NotNil(t, state[0].Runs[0].ScheduledAt)
	require.Equal(t, "succeeded", state[0].Runs[0].Status)

	override := "0 2 * * *"
	updated, err := peer.UpdateTask(ctx, installed.ID, "report", true, &override, nil, nil)
	require.NoError(t, err)
	require.True(t, updated.Paused)
	require.True(t, updated.Overridden)
	require.Equal(t, override, updated.Cron)
	require.Nil(t, updated.NextRunAt)

	require.NoError(t, manager.Disable(ctx, installed.ID))
	_, err = manager.RunTask(ctx, installed.ID, "report")
	require.ErrorContains(t, err, "not active")
	require.NoError(t, manager.Delete(ctx, installed.ID))
	count, err := client.PluginSchedule.Query().Where(pluginschedule.InstallationIDEQ(installed.ID)).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestPluginTaskDispatchResumesWhenWorkerFreesSlot(t *testing.T) {
	client := newPluginDB(t)
	manager := newTestManager(t, client)
	ctx := pluginCtx()
	installed := installUI(t, manager, uiZip(t, func(_ *testing.T, manifest map[string]any) {
		manifest["id"] = "acme.task-dispatch"
		manifest["tasks"] = map[string]objects.PluginTaskSpec{
			"first":  {Schedule: objects.PluginScheduleSpec{Cron: "* * * * *"}},
			"second": {Schedule: objects.PluginScheduleSpec{Cron: "* * * * *"}},
		}
	}, map[string]string{
		"plugin.js":    "export function onTask() {}",
		"ui/page.html": "<html></html>",
	}))
	require.NoError(t, manager.Enable(ctx, installed.ID, nil, nil))

	// Keep both due tasks waiting for capacity, then let a single slot drain the batch.
	for range scheduleWorkers {
		manager.taskSlots <- struct{}{}
	}
	manager.scanTasks(ctx)
	require.True(t, manager.scanningTasks.Load())
	<-manager.taskSlots
	require.Eventually(t, func() bool {
		return !manager.scanningTasks.Load() && len(manager.taskSlots) == scheduleWorkers-1
	}, 2*time.Second, 10*time.Millisecond)
	for range scheduleWorkers - 1 {
		<-manager.taskSlots
	}
	states, err := manager.ListTasks(ctx, installed.ID)
	require.NoError(t, err)
	require.Len(t, states, 2)
	for _, state := range states {
		require.Len(t, state.Runs, 1)
		require.Equal(t, "succeeded", state.Runs[0].Status)
	}
	require.Equal(t, states[0].Runs[0].ScheduledAt, states[1].Runs[0].ScheduledAt)
}

func TestPluginTaskPlansShareConcurrencyWithManualRuns(t *testing.T) {
	client := newPluginDB(t)
	manager := newTestManager(t, client)
	peer := newTestManager(t, client)
	ctx := pluginCtx()
	installed := installUI(t, manager, uiZip(t, func(_ *testing.T, manifest map[string]any) {
		manifest["id"] = "acme.task-plans"
		manifest["tasks"] = map[string]objects.PluginTaskSpec{"report": {AllowPageSubmit: true}}
	}, map[string]string{
		"plugin.js":    "export function onTask() {}",
		"ui/page.html": "<html></html>",
	}))
	require.NoError(t, manager.Enable(ctx, installed.ID, nil, nil))
	const key = "report"
	state, err := manager.UpdateTask(ctx, installed.ID, key, false, nil, nil, new(2))
	require.NoError(t, err)
	require.Nil(t, state.NextRunAt)
	require.Equal(t, 2, state.MaxConcurrency)
	submitter := TaskSubmitter{UserID: 42}
	first, err := manager.SaveTaskPlan(ctx, installed.ID, key, submitter, objects.PluginTaskPlan{
		Name: "First", Cron: "* * * * *", Input: objects.JSONRawMessage(`{"label":"first"}`),
	})
	require.NoError(t, err)
	second, err := manager.SaveTaskPlan(ctx, installed.ID, key, submitter, objects.PluginTaskPlan{Name: "Second", Cron: "* * * * *"})
	require.NoError(t, err)
	row := client.PluginSchedule.Query().Where(pluginschedule.InstallationIDEQ(installed.ID)).OnlyX(ctx)
	// Simulate the first due minute after creation without waiting for a real minute boundary.
	for i := range row.Plans {
		row.Plans[i].LastSlot = 0
	}
	require.NoError(t, client.PluginSchedule.UpdateOneID(row.ID).SetPlans(row.Plans).Exec(ctx))
	now := time.Now().UTC()
	minute := now.Truncate(time.Minute)
	require.NoError(t, manager.enqueueDueTaskPlans(ctx, installed.ID, row.ID, minute))
	require.NoError(t, peer.enqueueDueTaskPlans(ctx, installed.ID, row.ID, minute))
	runs, err := peer.ListSubmittedTaskRuns(ctx, installed.ID, key, submitter, nil)
	require.NoError(t, err)
	require.Len(t, runs, 2)
	require.Equal(t, first.ID, runs[1].PlanID)
	require.JSONEq(t, `{"label":"first"}`, string(runs[1].Input))
	require.Equal(t, second.ID, runs[0].PlanID)

	active, err := manager.claimTask(ctx, installed.ID, key, taskTrigger{queuedRunID: runs[1].ID}, now)
	require.NoError(t, err)
	require.Equal(t, runStatusRunning, active.Status)
	parallel, err := peer.claimTask(ctx, installed.ID, key, taskTrigger{queuedRunID: runs[0].ID}, now)
	require.NoError(t, err)
	require.Equal(t, runStatusRunning, parallel.Status)
	manual, err := manager.EnqueueTask(ctx, installed.ID, key, TaskSubmission{Submitter: submitter})
	require.NoError(t, err)
	_, err = peer.claimTask(ctx, installed.ID, key, taskTrigger{queuedRunID: manual.ID}, now)
	require.ErrorIs(t, err, errTaskBusy)
	require.NoError(t, manager.finishTask(ctx, installed.ID, active, "succeeded", now))
	claimed, err := peer.claimTask(ctx, installed.ID, key, taskTrigger{queuedRunID: manual.ID}, now)
	require.NoError(t, err)
	require.Equal(t, manual.ID, claimed.ID)
	require.Nil(t, claimed.ScheduledAt)
	require.NoError(t, manager.DeleteTaskPlan(ctx, installed.ID, key, first.ID, submitter))
}

func TestPluginTaskPlanMigrationPreservesLegacyRuns(t *testing.T) {
	client := newPluginDB(t)
	ctx := pluginCtx()
	db := client.Driver().(*entsql.Driver).DB()
	for _, statement := range []string{
		"DROP INDEX plugin_schedule_runs_by_schedule_plan_slot",
		"ALTER TABLE plugin_schedule_runs DROP COLUMN plan_id",
		"ALTER TABLE plugin_schedule_runs DROP COLUMN lease_until",
		"CREATE UNIQUE INDEX plugin_schedule_runs_by_schedule_slot ON plugin_schedule_runs (schedule_id, scheduled_at)",
	} {
		_, err := db.ExecContext(ctx, statement)
		require.NoError(t, err)
	}
	slot := time.Now().UTC().Truncate(time.Minute)
	_, err := db.ExecContext(ctx, "INSERT INTO plugin_schedule_runs (schedule_id, scheduled_at, started_at, status) VALUES (?, ?, ?, ?)",
		1, slot, slot, "succeeded")
	require.NoError(t, err)

	require.NoError(t, client.Schema.Create(ctx, migrate.WithDropIndex(true), migrate.WithDropColumn(true)))
	legacy := client.PluginScheduleRun.Query().OnlyX(ctx)
	require.Empty(t, legacy.PlanID)
	require.Zero(t, legacy.LeaseUntil)
	require.True(t, legacy.ScheduledAt.Equal(slot))
	require.NoError(t, client.PluginScheduleRun.Create().SetScheduleID(legacy.ScheduleID).SetPlanID("new-plan").
		SetScheduledAt(slot).SetStartedAt(slot).SetStatus(runStatusQueued).Exec(ctx))
}

func TestPluginTaskRunSurvivesUpgrade(t *testing.T) {
	client := newPluginDB(t)
	manager := newTestManager(t, client)
	ctx := pluginCtx()
	versionPackage := func(version string) []byte {
		t.Helper()
		return uiZip(t, func(_ *testing.T, manifest map[string]any) {
			manifest["id"] = "acme.task-upgrade"
			manifest["version"] = version
			manifest["tasks"] = map[string]objects.PluginTaskSpec{
				"report": {Schedule: objects.PluginScheduleSpec{Cron: "* * * * *"}},
			}
		}, map[string]string{
			"plugin.js":    `export function onTask(ctx) { ctx.kv.set("version", "` + version + `"); }`,
			"ui/page.html": "<html></html>",
		})
	}
	installed := installUI(t, manager, versionPackage("1.0.0"))
	require.NoError(t, manager.Enable(ctx, installed.ID, nil, nil))
	run, err := manager.claimTask(ctx, installed.ID, "report", taskTrigger{}, time.Now().UTC())
	require.NoError(t, err)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	require.True(t, manager.trackTask(run.ID, pluginTaskRun{key: "report", installation: installed.ID, cancel: cancel}))
	defer func() {
		manager.taskMu.Lock()
		delete(manager.taskRuns, run.ID)
		manager.taskMu.Unlock()
	}()

	upgrade, err := manager.Install(ctx, versionPackage("1.1.0"), nil, nil)
	require.NoError(t, err)
	require.Nil(t, upgrade.Preview)
	require.Equal(t, installed.ID, upgrade.Plugin.ID)
	require.NotEqual(t, installed.PackageSha256, upgrade.Plugin.PackageSha256)
	require.NoError(t, runCtx.Err())

	require.NoError(t, manager.finishTask(ctx, installed.ID, run, "succeeded", time.Now().UTC()))
	next, err := manager.RunTask(ctx, installed.ID, "report")
	require.NoError(t, err)
	require.Equal(t, "succeeded", next.Status)
	entry, err := manager.KVGet(ctx, installed.PluginID, installed.ID, "default", "version")
	require.NoError(t, err)
	require.NotNil(t, entry)
	require.Equal(t, "1.1.0", entry.Value)

	require.NoError(t, manager.Disable(ctx, installed.ID))
	require.ErrorIs(t, runCtx.Err(), context.Canceled)
}

func TestQueuedPluginTaskOutlivesSubmitter(t *testing.T) {
	client := newPluginDB(t)
	manager := newTestManager(t, client)
	ctx := pluginCtx()
	installed := installUI(t, manager, uiZip(t, func(_ *testing.T, manifest map[string]any) {
		manifest["id"] = "acme.task-queue"
		manifest["network"] = []string{fetchExact}
		manifest["tasks"] = map[string]objects.PluginTaskSpec{
			"report":    {Schedule: objects.PluginScheduleSpec{Cron: "* * * * *"}, AllowPageSubmit: true},
			"scheduled": {Schedule: objects.PluginScheduleSpec{Cron: "* * * * *"}},
		}
	}, map[string]string{
		"plugin.js": `export async function onTask(ctx, run) {
  if (run.key === "scheduled") {
    if (run.trigger !== "scheduled") throw new Error("unexpected trigger");
    return;
  }
  if (run.trigger !== "manual" || run.scheduledAt !== null) throw new Error("unexpected trigger");
  if (run.input?.targetId !== "sample") throw new Error("unexpected input");
  await ctx.fetch("` + fetchExact + `");
  ctx.kv.set("run-id", String(run.runId));
}`,
		"ui/page.html": "<html></html>",
	}))
	require.NoError(t, manager.Enable(ctx, installed.ID, nil, []string{fetchExact}))
	_, err := manager.UpdateTask(ctx, installed.ID, "report", true, nil, nil, nil)
	require.NoError(t, err)
	_, err = manager.UpdateTask(ctx, installed.ID, "scheduled", true, nil, nil, nil)
	require.NoError(t, err)

	active, err := manager.claimTask(ctx, installed.ID, "report", taskTrigger{}, time.Now())
	require.NoError(t, err)
	submission := TaskSubmission{
		Submitter: TaskSubmitter{UserID: 42},
		Input:     objects.JSONRawMessage(`{"targetId":"sample"}`),
		FromPage:  true,
	}
	submitCtx, disconnect := context.WithCancel(ctx)
	queued, err := manager.EnqueueTask(submitCtx, installed.ID, "report", submission)
	disconnect()
	require.NoError(t, err)
	require.Equal(t, runStatusQueued, queued.Status)
	require.NotNil(t, queued.QueuedAt)

	peer := newTestManager(t, client)
	entered, release := make(chan struct{}), make(chan struct{})
	peer.SetOutboundTransport(&gateTripper{
		entered: map[string]chan struct{}{"/v1/check": entered},
		hold:    map[string]chan struct{}{"/v1/check": release},
	})
	_, err = peer.claimTask(ctx, installed.ID, "report", taskTrigger{queuedRunID: queued.ID}, time.Now())
	require.ErrorIs(t, err, errTaskBusy)
	require.NoError(t, manager.finishTask(ctx, installed.ID, active, "succeeded", time.Now()))
	require.NoError(t, manager.Stop(ctx))

	tickCtx, endTick := context.WithTimeout(context.Background(), time.Second)
	peer.scanTasks(tickCtx)
	endTick()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("queued run did not start")
	}
	_, err = peer.UpdateTask(ctx, installed.ID, "scheduled", false, nil, nil, nil)
	require.NoError(t, err)
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		peer.scanTasks(ctx)
		require.False(collect, peer.scanningTasks.Load())
		require.Equal(collect, 1, len(peer.taskSlots))
		states, err := peer.ListTasks(ctx, installed.ID)
		require.NoError(collect, err)
		require.Equal(collect, runStatusRunning, states[0].Runs[0].Status)
		require.NotEmpty(collect, states[1].Runs)
		require.Equal(collect, "succeeded", states[1].Runs[0].Status)
	}, 2*time.Second, 10*time.Millisecond)
	close(release)
	require.Eventually(t, func() bool { return len(peer.taskSlots) == 0 }, time.Second, 10*time.Millisecond)
	states, err := peer.ListTasks(ctx, installed.ID)
	require.NoError(t, err)
	require.Len(t, states[0].Runs, 2)
	got := states[0].Runs[0]
	require.Equal(t, queued.ID, got.ID)
	require.Equal(t, "succeeded", got.Status)
	ownRuns, err := peer.ListSubmittedTaskRuns(ctx, installed.ID, "report", submission.Submitter, &queued.ID)
	require.NoError(t, err)
	require.Len(t, ownRuns, 1)
	require.Equal(t, "succeeded", ownRuns[0].Status)
	otherRuns, err := peer.ListSubmittedTaskRuns(ctx, installed.ID, "report", TaskSubmitter{UserID: 43}, &queued.ID)
	require.NoError(t, err)
	require.Empty(t, otherRuns)
	entry, err := peer.KVGet(ctx, installed.PluginID, installed.ID, "", "run-id")
	require.NoError(t, err)
	require.NotNil(t, entry)
	require.Equal(t, strconv.Itoa(queued.ID), entry.Value)

	next, err := peer.EnqueueTask(ctx, installed.ID, "report", submission)
	require.NoError(t, err)
	require.NoError(t, peer.Disable(ctx, installed.ID))
	states, err = peer.ListTasks(ctx, installed.ID)
	require.NoError(t, err)
	require.Equal(t, next.ID, states[0].Runs[0].ID)
	require.Equal(t, "canceled", states[0].Runs[0].Status)
	require.NoError(t, peer.Enable(ctx, installed.ID, nil, []string{fetchExact}))
	_, err = peer.EnqueueTask(ctx, installed.ID, "report", submission)
	require.NoError(t, err)
}
