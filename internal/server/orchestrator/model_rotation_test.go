// 职责: 校验同渠道多模型轮询的游标取号、请求内幂等、sticky/continuation 跳过与格式表同步。
// 关联文件:
//
//	internal/server/orchestrator/model_rotation.go
//	internal/server/orchestrator/outbound.go
package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

func rotationTestCandidate(channelID int, strategy string, models ...string) *ChannelModelsCandidate {
	entries := make([]biz.ChannelModelEntry, 0, len(models))
	for _, model := range models {
		entries = append(entries, biz.ChannelModelEntry{RequestModel: model, ActualModel: model})
	}

	return &ChannelModelsCandidate{
		Channel:            &biz.Channel{Channel: &ent.Channel{ID: channelID}},
		Models:             entries,
		ModelRoutingPolicy: &ModelRoutingPolicy{ModelSelectionStrategy: strategy},
	}
}

func rotationTestTransformer(tracker *ModelRotationTracker) *PersistentOutboundTransformer {
	return &PersistentOutboundTransformer{state: &PersistenceState{
		OriginalModel: "opus",
		ModelRotation: tracker,
	}}
}

func requestModelIDs(candidate *ChannelModelsCandidate) []string {
	out := make([]string, 0, len(candidate.Models))
	for _, entry := range candidate.Models {
		out = append(out, entry.RequestModel)
	}

	return out
}

func TestModelRotationTrackerAdvancesOncePerAttempt(t *testing.T) {
	tracker := NewModelRotationTracker()
	key := ModelRotationKey{ChannelID: 7, Model: "opus"}

	for want := 0; want < 4; want++ {
		require.Equal(t, want, tracker.NextOffset(key, 4))
	}
	require.Equal(t, 0, tracker.NextOffset(key, 4), "offset wraps around the ring")

	other := ModelRotationKey{ChannelID: 8, Model: "opus"}
	require.Equal(t, 0, tracker.NextOffset(other, 4), "each channel has its own cursor")

	single := ModelRotationKey{ChannelID: 9, Model: "opus"}
	for i := 0; i < 3; i++ {
		require.Equal(t, 0, tracker.NextOffset(single, 1), "single-model candidates never rotate")
	}
	require.Equal(t, 0, tracker.NextOffset(single, 2), "single-model attempts consume no sequence number")
}

func TestApplyModelRotationDefaultKeepsCandidateUntouched(t *testing.T) {
	p := rotationTestTransformer(NewModelRotationTracker())
	candidate := rotationTestCandidate(7, objects.ModelSelectionFirst, "m-a", "m-b")
	models := candidate.Models

	p.applyModelRotation(context.Background(), candidate)

	require.False(t, candidate.rotationApplied)
	require.Equal(t, []string{"m-a", "m-b"}, requestModelIDs(candidate))
	require.Same(t, &models[0], &candidate.Models[0], "first must not replace the Models slice")
}

func TestApplyModelRotationAdvancesLeaderPerAttempt(t *testing.T) {
	p := rotationTestTransformer(NewModelRotationTracker())

	for _, want := range []string{"m-a", "m-b", "m-c", "m-a"} {
		candidate := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b", "m-c")

		p.applyModelRotation(context.Background(), candidate)

		require.Equal(t, want, candidate.Models[0].RequestModel)
		require.Len(t, candidate.Models, 3, "rotation never drops sibling models")
	}
}

func TestApplyModelRotationIsIdempotentWithinRequest(t *testing.T) {
	tracker := NewModelRotationTracker()
	tracker.NextOffset(ModelRotationKey{ChannelID: 7, Model: "opus"}, 3) // move cursor to offset 1
	p := rotationTestTransformer(tracker)
	candidate := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b", "m-c")

	p.applyModelRotation(context.Background(), candidate)
	require.Equal(t, []string{"m-b", "m-c", "m-a"}, requestModelIDs(candidate))

	// A same-channel retry re-enters TransformRequest with the same candidate.
	p.applyModelRotation(context.Background(), candidate)
	require.Equal(t, []string{"m-b", "m-c", "m-a"}, requestModelIDs(candidate), "must not rotate twice")

	next := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b", "m-c")
	p.applyModelRotation(context.Background(), next)
	require.Equal(t, []string{"m-c", "m-a", "m-b"}, requestModelIDs(next), "only one sequence number is consumed")
}

func TestApplyModelRotationSkipsStickyAndPinnedWithoutConsuming(t *testing.T) {
	tracker := NewModelRotationTracker()
	p := rotationTestTransformer(tracker)

	sticky := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b")
	sticky.TraceSticky = true
	p.applyModelRotation(context.Background(), sticky)
	require.Equal(t, []string{"m-a", "m-b"}, requestModelIDs(sticky), "sticky candidates keep the base order")

	pinned := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b")
	pinnedState := rotationTestTransformer(tracker)
	pinnedState.state.ResponsesContinuation = &responsesContinuation{pinned: true}
	pinnedState.applyModelRotation(context.Background(), pinned)
	require.Equal(t, []string{"m-a", "m-b"}, requestModelIDs(pinned), "pinned continuations keep the origin model")

	fresh := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b")
	p.applyModelRotation(context.Background(), fresh)
	require.Equal(t, []string{"m-a", "m-b"}, requestModelIDs(fresh), "skipped attempts consume no sequence number")
}

func TestApplyModelRotationKeepsFormatsAligned(t *testing.T) {
	tracker := NewModelRotationTracker()
	tracker.NextOffset(ModelRotationKey{ChannelID: 7, Model: "opus"}, 3) // offset 1 on next attempt
	p := rotationTestTransformer(tracker)
	candidate := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b", "m-c")
	candidate.APIFormat = "fmt-a"
	candidate.modelAPIFormats = []string{"fmt-a", "fmt-b", "fmt-c"}

	p.applyModelRotation(context.Background(), candidate)

	require.Equal(t, []string{"fmt-b", "fmt-c", "fmt-a"}, candidate.modelAPIFormats)
	require.Equal(t, "fmt-b", candidate.APIFormat, "candidate format follows the new leading model")
}
