// 职责: 同渠道多模型轮询的游标与切片轮转;每次实际发起的上游尝试前进一格。
// 关联文件:
//
//	internal/server/orchestrator/outbound.go
//	internal/server/orchestrator/candidates.go
//	internal/server/orchestrator/state.go
//	internal/server/orchestrator/orchestrator.go
//
// 注意事项:
//
//	游标只在"实际开始一次上游尝试"时前进,而不是候选入选时前进,否则被间歇
//	选中的渠道会因步进与环长成倍数关系而恒用同一模型。
//	candidate.Models 是每请求新建的切片,但同一请求内的 sticky 克隆共享它,
//	因此轮转一律换新切片,绝不原地重排。
package orchestrator

import (
	"sync/atomic"

	"github.com/looplj/axonhub/internal/pkg/xmap"
	"github.com/looplj/axonhub/internal/server/biz"
)

// ModelRotationKey identifies one rotation cursor. Priority is part of the
// key because aggregateChannelModelCandidates keys candidates by
// (channelID, priority): one catalog model can reach the same channel through
// two associations at different priorities, producing two candidates whose
// sibling lists must rotate independently. The request model keeps cursors of
// different catalog models that share a channel independent.
type ModelRotationKey struct {
	ChannelID int
	Priority  int
	Model     string
}

// ModelRotationTracker holds one process-wide cursor per key. It mirrors
// ChannelRequestTracker: shared instance owned by the orchestrator, injected
// through PersistenceState, no eviction (the key space is bounded by channels
// times catalog models), reset on process restart.
type ModelRotationTracker struct {
	counters *xmap.Map[ModelRotationKey, *atomic.Uint64]
}

func NewModelRotationTracker() *ModelRotationTracker {
	return &ModelRotationTracker{counters: xmap.New[ModelRotationKey, *atomic.Uint64]()}
}

// NextOffset returns the ring offset for the next attempt over n sibling
// models. n <= 1 returns 0 without consuming a sequence number. Concurrent
// callers get distinct sequence numbers, so offsets advance exactly once per
// attempt regardless of channel selection frequency.
func (t *ModelRotationTracker) NextOffset(key ModelRotationKey, n int) int {
	if t == nil || n <= 1 {
		return 0
	}

	counter, _ := t.counters.LoadOrStore(key, new(atomic.Uint64))
	seq := counter.Add(1) - 1

	return int(seq % uint64(n)) //nolint:gosec // G115 - seq % uint64(n) is below n, so it always fits in int.
}

// rotateModels returns models reordered to start at offset. It always
// allocates a new slice; the input (possibly shared with a sticky clone in
// the same request) is never mutated.
func rotateModels(models []biz.ChannelModelEntry, offset int) []biz.ChannelModelEntry {
	rotated := make([]biz.ChannelModelEntry, 0, len(models))
	rotated = append(rotated, models[offset:]...)
	rotated = append(rotated, models[:offset]...)

	return rotated
}
