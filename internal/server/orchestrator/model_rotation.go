// 职责: 同渠道多模型轮询的游标与兄弟模型重排;每次实际发起的上游尝试前进一格。
// 关联文件:
//
//	internal/server/orchestrator/outbound.go
//	internal/server/orchestrator/candidates.go
//	internal/server/orchestrator/candidates_quota.go
//	internal/server/orchestrator/state.go
//	internal/server/orchestrator/orchestrator.go
//
// 注意事项:
//
//	游标只在"实际开始一次上游尝试"时前进,而不是候选入选时前进,否则被间歇
//	选中的渠道会因步进与环长成倍数关系而恒用同一模型。
//	轮询的环只由"可以领头发起一次新尝试"的兄弟模型组成。配额闸门按基础序的
//	第一个模型决定候选进哪个阶段,轮询若让受压(RoutingStickyOnly)的兄弟领头的
//	话,就绕过了背压。受压兄弟排在环后,仍可被同渠道重试走到。
//	candidate.Models 是每请求新建的切片,但同一请求内的 sticky 克隆共享它,
//	因此重排一律换新切片,绝不原地重排。
package orchestrator

import (
	"sync/atomic"

	"github.com/looplj/axonhub/internal/pkg/xmap"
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

// splitRing splits the sibling indexes into the rotation ring (the siblings
// allowed to start a fresh attempt) and the followers (the pressured siblings
// that must stay behind it). Both keep their original order. pressured is nil
// or has siblingCount elements.
func splitRing(siblingCount int, pressured []bool) (ring, followers []int) {
	for i := range siblingCount {
		if len(pressured) > 0 && pressured[i] {
			followers = append(followers, i)
		} else {
			ring = append(ring, i)
		}
	}

	return ring, followers
}

// rotateRing returns the ring rotated to start at offset, followed by the
// followers in their original order. offset is a position in the ring.
func rotateRing(ring, followers []int, offset int) []int {
	order := make([]int, 0, len(ring)+len(followers))
	order = append(order, ring[offset:]...)
	order = append(order, ring[:offset]...)

	return append(order, followers...)
}

// reorderModels permutes the sibling models into the given index order. The
// per-model slices aligned with Models (API formats, pressured flags) follow
// the same permutation. Models is always rebound to a new slice because a
// sticky clone can share its backing array.
func (c *ChannelModelsCandidate) reorderModels(order []int) {
	c.Models = reorder(c.Models, order)
	if len(c.modelAPIFormats) == len(order) {
		c.modelAPIFormats = reorder(c.modelAPIFormats, order)
		c.APIFormat = c.modelAPIFormats[0]
	}
	if len(c.pressuredSiblings) == len(order) {
		c.pressuredSiblings = reorder(c.pressuredSiblings, order)
	}
}

func reorder[T any](items []T, order []int) []T {
	reordered := make([]T, 0, len(order))
	for _, index := range order {
		reordered = append(reordered, items[index])
	}

	return reordered
}
