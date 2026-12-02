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
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm"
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

	for want := range 4 {
		require.Equal(t, want, tracker.NextOffset(key, 4))
	}
	require.Equal(t, 0, tracker.NextOffset(key, 4), "offset wraps around the ring")

	other := ModelRotationKey{ChannelID: 8, Model: "opus"}
	require.Equal(t, 0, tracker.NextOffset(other, 4), "each channel has its own cursor")

	single := ModelRotationKey{ChannelID: 9, Model: "opus"}
	for range 3 {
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

func TestApplyModelRotationKeepsPressuredSiblingsBehindRing(t *testing.T) {
	tracker := NewModelRotationTracker()
	p := rotationTestTransformer(tracker)

	// m-b is pressured: the gate admitted this candidate in phase one on
	// m-a's state, so a fresh attempt must never start on m-b. It stays
	// behind the ring, reachable by same-channel retries.
	first := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b", "m-c")
	first.pressuredSiblings = []bool{false, true, false}
	first.modelAPIFormats = []string{"fmt-a", "fmt-b", "fmt-c"}
	first.APIFormat = "fmt-a"

	p.applyModelRotation(context.Background(), first)

	require.Equal(t, []string{"m-a", "m-c", "m-b"}, requestModelIDs(first))
	require.Equal(t, []string{"fmt-a", "fmt-c", "fmt-b"}, first.modelAPIFormats)
	require.Equal(t, "fmt-a", first.APIFormat)
	require.Equal(t, []bool{false, false, true}, first.pressuredSiblings, "pressured flags follow the models")

	second := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b", "m-c")
	second.pressuredSiblings = []bool{false, true, false}
	second.modelAPIFormats = []string{"fmt-a", "fmt-b", "fmt-c"}
	second.APIFormat = "fmt-a"

	p.applyModelRotation(context.Background(), second)

	require.Equal(t, []string{"m-c", "m-a", "m-b"}, requestModelIDs(second))
	require.Equal(t, []string{"fmt-c", "fmt-a", "fmt-b"}, second.modelAPIFormats)
	require.Equal(t, []bool{false, false, true}, second.pressuredSiblings)
}

func TestApplyModelRotationSingleEligibleSiblingLeadsWithoutConsuming(t *testing.T) {
	tracker := NewModelRotationTracker()
	p := rotationTestTransformer(tracker)

	// Only m-b may lead (m-a is pressured): it moves to the front and no
	// sequence number is consumed.
	for range 3 {
		candidate := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b")
		candidate.pressuredSiblings = []bool{true, false}

		p.applyModelRotation(context.Background(), candidate)

		require.Equal(t, []string{"m-b", "m-a"}, requestModelIDs(candidate))
	}

	// The skipped attempts consumed no sequence number, so a fully eligible
	// sibling pair still starts at the base order.
	open := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b")

	p.applyModelRotation(context.Background(), open)

	require.Equal(t, []string{"m-a", "m-b"}, requestModelIDs(open))
}

func TestApplyModelRotationAllPressuredSiblingsKeepsBaseOrder(t *testing.T) {
	tracker := NewModelRotationTracker()
	p := rotationTestTransformer(tracker)

	// The gate admits an all-pressured candidate only as a last resort, so
	// rotation keeps the base order the gate decided it on.
	for range 3 {
		candidate := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b")
		candidate.pressuredSiblings = []bool{true, true}

		p.applyModelRotation(context.Background(), candidate)

		require.Equal(t, []string{"m-a", "m-b"}, requestModelIDs(candidate))
	}

	// No sequence number was consumed either.
	open := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b")

	p.applyModelRotation(context.Background(), open)

	require.Equal(t, []string{"m-a", "m-b"}, requestModelIDs(open))
}

func TestApplyModelRotationIgnoresMisalignedPressureFlags(t *testing.T) {
	tracker := NewModelRotationTracker()
	p := rotationTestTransformer(tracker)

	// The gate re-derives the pressured flags whenever it prunes Models, so
	// a mask of the wrong length is stale data and must be ignored.
	leaders := []string{"m-a", "m-b", "m-c"}
	for _, want := range leaders {
		candidate := rotationTestCandidate(7, objects.ModelSelectionRoundRobin, "m-a", "m-b", "m-c")
		candidate.pressuredSiblings = []bool{true}

		p.applyModelRotation(context.Background(), candidate)

		require.Equal(t, want, candidate.Models[0].RequestModel)
	}
}

func TestModelRotationNeverStartsOnPressuredSibling(t *testing.T) {
	// The gate admits this candidate in phase one on m-a's open state while
	// m-b is pressured (RoutingStickyOnly). Model rotation must not hand the
	// fresh attempt to m-b: the backpressure decision was made for m-a.
	gate := NewQuotaRoutingGate(&mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
		1: {
			Status: providerquotastatus.StatusAvailable,
			Limits: []provider_quota.QuotaLimitStatus{
				{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "exhausted",
					UsageRatio:        1.0,
					Window:            "claude_gpt_5h",
					AvailabilityGroup: "antigravity_pool:claude_gpt",
				},
				{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "available",
					Window:            "pay_as_you_go",
					AvailabilityGroup: "antigravity_pool:claude_gpt",
				},
				{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.1,
					Window:            "gemini_7d",
					AvailabilityGroup: "antigravity_pool:gemini",
				},
			},
		},
	}}, biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeBackpressure})
	tracker := NewModelRotationTracker()
	p := rotationTestTransformer(tracker)

	for range 6 {
		candidate := rotationTestCandidate(1, objects.ModelSelectionRoundRobin,
			"gemini-3.8-flash", "claude-sonnet-4-6")
		candidate.modelAPIFormats = []string{"gemini/contents", "anthropic/messages"}
		candidate.APIFormat = "gemini/contents"

		preferred, _ := gate.Filter(context.Background(), []*ChannelModelsCandidate{candidate}, &llm.Request{}, 0)
		require.Len(t, preferred, 1)
		require.Equal(t, []bool{false, true}, preferred[0].pressuredSiblings, "the gate flags the pressured sibling")

		p.applyModelRotation(context.Background(), preferred[0])

		require.Equal(t, "gemini-3.8-flash", preferred[0].Models[0].RequestModel,
			"a fresh attempt must not start on the pressured sibling")
		require.Len(t, preferred[0].Models, 2, "the pressured sibling stays reachable behind the ring")
	}
}
