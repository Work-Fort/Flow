// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// workerSlots is how an instance shares the VM slots with other instances.
type workerSlots struct {
	// Priority orders the queue before item priority; higher goes first.
	Priority int `json:"slot_priority,omitempty"`
	// Share is how many workers the instance may run while a worker of another
	// instance could use the slot. 0 means no limit.
	Share int `json:"slot_share,omitempty"`
}

// CheckInstanceWorkerSlots refuses a runtime config whose slot_priority or
// slot_share is not an integer, or whose slot_share is negative.
func (s *Service) CheckInstanceWorkerSlots(configs []domain.IntegrationConfig) error {
	for _, ic := range configs {
		if !strings.EqualFold(ic.AdapterType, RuntimeAdapterType) || len(ic.Config) == 0 {
			continue
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(ic.Config, &raw) != nil {
			continue
		}
		var share int
		for key, v := range map[string]*int{"slot_priority": new(int), "slot_share": &share} {
			if val, ok := raw[key]; ok && json.Unmarshal(val, v) != nil {
				return fmt.Errorf("%w: runtime config: %s must be an integer", domain.ErrValidation, key)
			}
		}
		if share < 0 {
			return fmt.Errorf("%w: runtime config: slot_share must be at least 0", domain.ErrValidation)
		}
	}
	return nil
}

// spawnQueueView is the queue in start order, with the slot settings of the
// instances in it.
type spawnQueueView struct {
	queue []*domain.QueuedSpawn
	slots map[string]workerSlots // by instance ID
	used  map[string]int         // slots in use, filled by usedSlots
	nodes map[string][]string    // candidate nodes by instance ID
	// wakes are the agents that go before every start, for display.
	wakes []string
}

// orderedSpawnQueue returns the queue in start order: the highest instance
// slot_priority first, then critical and high priority items, then oldest first.
func (s *Service) orderedSpawnQueue(ctx context.Context) (*spawnQueueView, error) {
	queue, err := s.store.ListQueuedSpawns(ctx)
	if err != nil {
		return nil, err
	}
	v := &spawnQueueView{queue: queue, slots: map[string]workerSlots{}, used: map[string]int{}, nodes: map[string][]string{}}
	rank := make(map[string]int, len(queue))
	for _, q := range queue {
		rank[q.WorkItemID] = priorityRank("")
		if item, err := s.store.GetWorkItem(ctx, q.WorkItemID); err == nil {
			rank[q.WorkItemID] = priorityRank(item.Priority)
		}
		if _, ok := v.slots[q.InstanceID]; ok {
			continue
		}
		inst, err := s.store.GetInstance(ctx, q.InstanceID)
		if err != nil {
			log.Warn("worker slot settings not read", "instance", q.InstanceID, "err", err)
		}
		cfg, _ := runtimeConfig(inst)
		v.slots[q.InstanceID] = cfg.workerSlots
		v.nodes[q.InstanceID] = s.candidateNodes(cfg.NodeURL, cfg.NodeURLs)
	}
	for _, q := range queue {
		// Its instance may have got other nodes since it was queued.
		nodes := v.nodes[q.InstanceID]
		if len(nodes) > 0 && !q.KeepWorkspace && slices.ContainsFunc(q.Nodes, func(n string) bool { return !slices.Contains(nodes, n) }) {
			q.Nodes = slices.Clone(nodes)
		}
	}
	slices.SortStableFunc(queue, func(a, b *domain.QueuedSpawn) int {
		return cmp.Or(
			cmp.Compare(v.slots[b.InstanceID].Priority, v.slots[a.InstanceID].Priority),
			cmp.Compare(rank[a.WorkItemID], rank[b.WorkItemID]))
	})
	return v, nil
}

// otherNodes returns the nodes that q could start on besides q.Nodes, the ones it
// waits for. They were down when it was tried, lack its drives, or are new.
func (v *spawnQueueView) otherNodes(q *domain.QueuedSpawn) []string {
	if q.KeepWorkspace {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(v.nodes[q.InstanceID]), func(n string) bool { return slices.Contains(q.Nodes, n) })
}

// usedSlots returns how many workers of an instance run, by Flow's own records.
func (s *Service) usedSlots(ctx context.Context, v *spawnQueueView, instanceID string) (int, error) {
	if n, ok := v.used[instanceID]; ok {
		return n, nil
	}
	hist, err := s.workerHistories(ctx, instanceID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, h := range hist {
		if h.up {
			n++
		}
	}
	v.used[instanceID] = n
	return n, nil
}

// atSlotShare reports whether an instance uses its whole slot_share, so that
// starts of other instances go before its own.
func (s *Service) atSlotShare(ctx context.Context, v *spawnQueueView, instanceID string) bool {
	share := v.slots[instanceID].Share
	if share <= 0 {
		return false
	}
	used, err := s.usedSlots(ctx, v, instanceID)
	if err != nil {
		// It still gets the slots nobody else can use.
		log.Warn("worker slots in use not counted; other teams go first", "instance", instanceID, "err", err)
		return true
	}
	return used >= share
}

// queueViewForInfo returns the queue for display, or nil if it cannot be read.
func (s *Service) queueViewForInfo(ctx context.Context) *spawnQueueView {
	v, err := s.orderedSpawnQueue(ctx)
	if err != nil {
		log.Warn("list queued worker starts", "err", err)
		return nil
	}
	if len(v.queue) > 0 {
		v.wakes = s.waitingAgents(ctx)
	}
	return v
}

// describeQueuePlace sets info's place among the starts that wait for a slot,
// and why it waits. Starts that wait for something else have no place.
func (s *Service) describeQueuePlace(ctx context.Context, v *spawnQueueView, itemID string, info *WorkerQueueInfo) {
	if v == nil {
		return
	}
	var waiting []*domain.QueuedSpawn
	for _, q := range v.queue {
		if q.WaitingFor == domain.SpawnWaitSlot {
			waiting = append(waiting, q)
		}
	}
	i := slices.IndexFunc(waiting, func(q *domain.QueuedSpawn) bool { return q.WorkItemID == itemID })
	if i < 0 {
		return
	}
	q := waiting[i]
	slots := v.slots[q.InstanceID]
	info.Position, info.Waiting, info.SlotPriority, info.SlotShare = i+1, len(waiting), slots.Priority, slots.Share

	if len(v.wakes) > 0 {
		info.Reason = "waiting for agent wake of " + strings.Join(v.wakes, ", ")
		return
	}
	if s.atSlotShare(ctx, v, q.InstanceID) && slices.ContainsFunc(waiting, func(o *domain.QueuedSpawn) bool {
		return o.InstanceID != q.InstanceID && sharesNode(o, q) && !s.atSlotShare(ctx, v, o.InstanceID)
	}) {
		if used, err := s.usedSlots(ctx, v, q.InstanceID); err == nil {
			info.Reason = fmt.Sprintf("team is using its %d of %d shared slots", used, slots.Share)
			if used > slots.Share {
				info.Reason = fmt.Sprintf("team is using %d slots, more than its share of %d", used, slots.Share)
			}
			return
		}
	}
	info.Reason = "next in line for a free slot"
	if i > 0 {
		higher := 0
		for _, o := range waiting[:i] {
			if v.slots[o.InstanceID].Priority > slots.Priority {
				higher++
			}
		}
		info.Reason = fmt.Sprintf("%d ahead in the queue", i)
		if higher > 0 {
			info.Reason += fmt.Sprintf(", %d from teams with a higher slot priority", higher)
		}
	}
}

// sharesNode reports whether two starts may wait for the same node.
func sharesNode(a, b *domain.QueuedSpawn) bool {
	return len(a.Nodes) == 0 || len(b.Nodes) == 0 ||
		slices.ContainsFunc(a.Nodes, func(n string) bool { return slices.Contains(b.Nodes, n) })
}
