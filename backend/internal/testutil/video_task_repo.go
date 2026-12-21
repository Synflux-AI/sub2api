//go:build unit

package testutil

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.VideoTaskRepository = (*MemoryVideoTaskRepository)(nil)

// MemoryVideoTaskRepository 是 VideoTaskRepository 的内存实现，语义对齐 repository/video_task_repo.go：
// (provider, task_key) 在 task_key 非空时唯一；ClaimDueTasks 只领取 creating/pending/settling 且到期的行并推后租约。
type MemoryVideoTaskRepository struct {
	mu     sync.Mutex
	nextID int64
	Tasks  map[int64]*service.VideoTask
	Now    func() time.Time
}

func NewMemoryVideoTaskRepository() *MemoryVideoTaskRepository {
	return &MemoryVideoTaskRepository{Tasks: map[int64]*service.VideoTask{}, Now: time.Now}
}

func (r *MemoryVideoTaskRepository) clone(t *service.VideoTask) *service.VideoTask {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

func (r *MemoryVideoTaskRepository) Create(_ context.Context, t *service.VideoTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t.TaskKey != "" {
		for _, e := range r.Tasks {
			if e.Provider == t.Provider && e.TaskKey == t.TaskKey {
				return errors.New("duplicate (provider, task_key)")
			}
		}
	}
	r.nextID++
	t.ID = r.nextID
	r.Tasks[t.ID] = r.clone(t)
	return nil
}

// Seed 直接写入一行（测试构造已确认的任务）。
func (r *MemoryVideoTaskRepository) Seed(t *service.VideoTask) *service.VideoTask {
	if t.CreatedAt.IsZero() {
		t.CreatedAt = r.Now()
	}
	_ = r.Create(context.Background(), t)
	return r.Get(t.ID)
}

// Get 返回一行的副本。
func (r *MemoryVideoTaskRepository) Get(id int64) *service.VideoTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clone(r.Tasks[id])
}

// All 返回所有行的副本（按 ID 升序）。
func (r *MemoryVideoTaskRepository) All() []*service.VideoTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*service.VideoTask, 0, len(r.Tasks))
	for id := int64(1); id <= r.nextID; id++ {
		if t, ok := r.Tasks[id]; ok {
			out = append(out, r.clone(t))
		}
	}
	return out
}

func (r *MemoryVideoTaskRepository) GetByProviderTaskKey(_ context.Context, provider, taskKey string) (*service.VideoTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.Tasks {
		if t.Provider == provider && t.TaskKey != "" && t.TaskKey == taskKey {
			return r.clone(t), nil
		}
	}
	return nil, nil
}

func (r *MemoryVideoTaskRepository) GetByID(_ context.Context, id int64) (*service.VideoTask, error) {
	return r.Get(id), nil
}

func (r *MemoryVideoTaskRepository) GetByLocalID(_ context.Context, localID string) (*service.VideoTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.Tasks {
		if t.LocalID == localID {
			return r.clone(t), nil
		}
	}
	return nil, nil
}

func (r *MemoryVideoTaskRepository) ClaimDueTasks(_ context.Context, limit int, lease time.Duration) ([]*service.VideoTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.Now()
	var out []*service.VideoTask
	for id := int64(1); id <= r.nextID && len(out) < limit; id++ {
		t, ok := r.Tasks[id]
		if !ok {
			continue
		}
		if t.Status != service.VideoTaskStatusCreating && t.Status != service.VideoTaskStatusPending && t.Status != service.VideoTaskStatusSettling {
			continue
		}
		if t.NextAttemptAt.After(now) {
			continue
		}
		t.NextAttemptAt = now.Add(lease)
		out = append(out, r.clone(t))
	}
	return out, nil
}

func (r *MemoryVideoTaskRepository) update(id int64, fn func(t *service.VideoTask)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.Tasks[id]
	if !ok {
		return errors.New("video task not found")
	}
	fn(t)
	return nil
}

func (r *MemoryVideoTaskRepository) UpdateAfterCreate(_ context.Context, id int64, taskKey, upstreamTaskID string, nextAttempt time.Time) error {
	r.mu.Lock()
	for _, e := range r.Tasks {
		if e.ID != id && taskKey != "" && e.TaskKey == taskKey {
			if t := r.Tasks[id]; t != nil && t.Provider == e.Provider {
				r.mu.Unlock()
				return errors.New("duplicate (provider, task_key)")
			}
		}
	}
	r.mu.Unlock()
	return r.update(id, func(t *service.VideoTask) {
		if t.TaskKey == "" {
			t.TaskKey = taskKey
		}
		t.UpstreamTaskID = upstreamTaskID
		t.Status = service.VideoTaskStatusPending
		t.NextAttemptAt = nextAttempt
	})
}

func (r *MemoryVideoTaskRepository) MarkCreatingFailed(_ context.Context, id int64, status, reason, lastError string) error {
	return r.update(id, func(t *service.VideoTask) {
		now := r.Now()
		t.Status, t.ReleaseReason, t.LastError, t.TerminalAt = status, reason, lastError, &now
	})
}

func (r *MemoryVideoTaskRepository) RecordObservation(_ context.Context, id int64, obs *service.VideoTaskObservation) error {
	return r.update(id, func(t *service.VideoTask) {
		t.Status = obs.Status
		if obs.UpstreamStatus != "" {
			t.UpstreamStatus = obs.UpstreamStatus
		}
		if len(obs.ObservedUnits) > 0 {
			t.ObservedUnits = obs.ObservedUnits
		}
		if obs.ReleaseReason != "" {
			t.ReleaseReason = obs.ReleaseReason
		}
		t.LastError = obs.LastError
		t.Attempts = obs.Attempts
		t.NextAttemptAt = obs.NextAttemptAt
		switch obs.Status {
		case "failed", "cancelled", "expired":
			now := r.Now()
			t.TerminalAt = &now
		}
	})
}

func (r *MemoryVideoTaskRepository) SaveSettledCost(_ context.Context, id int64, cost map[string]any) error {
	return r.update(id, func(t *service.VideoTask) {
		if t.SettledCost == nil {
			t.SettledCost = cost
		}
	})
}

func (r *MemoryVideoTaskRepository) MarkSettled(_ context.Context, id int64) error {
	return r.update(id, func(t *service.VideoTask) {
		now := r.Now()
		t.Status = service.VideoTaskStatusSettled
		t.SettledAt = &now
		if t.HoldState == service.VideoTaskHoldHeld {
			t.HoldState = service.VideoTaskHoldReleased
		}
	})
}

func (r *MemoryVideoTaskRepository) UpdateHoldState(_ context.Context, id int64, state string) error {
	return r.update(id, func(t *service.VideoTask) { t.HoldState = state })
}

func (r *MemoryVideoTaskRepository) Reschedule(_ context.Context, id int64, attempts int, nextAttempt time.Time, lastError string) error {
	return r.update(id, func(t *service.VideoTask) {
		t.Attempts, t.NextAttemptAt, t.LastError = attempts, nextAttempt, lastError
	})
}

func (r *MemoryVideoTaskRepository) MarkStatus(_ context.Context, id int64, status string) error {
	return r.update(id, func(t *service.VideoTask) { t.Status = status })
}

func (r *MemoryVideoTaskRepository) TouchNextAttempt(_ context.Context, id int64) error {
	return r.update(id, func(t *service.VideoTask) {
		if t.Status == service.VideoTaskStatusPending || t.Status == service.VideoTaskStatusSettling {
			if now := r.Now(); t.NextAttemptAt.After(now) {
				t.NextAttemptAt = now
			}
		}
	})
}

func (r *MemoryVideoTaskRepository) SetCreatedAccount(_ context.Context, id, accountID int64, upstreamModel string) error {
	return r.update(id, func(t *service.VideoTask) { t.AccountID, t.UpstreamModel = accountID, upstreamModel })
}

func (r *MemoryVideoTaskRepository) ListPendingHoldReleases(_ context.Context, limit int) ([]*service.VideoTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*service.VideoTask
	for id := int64(1); id <= r.nextID && len(out) < limit; id++ {
		t, ok := r.Tasks[id]
		if !ok || t.HoldState != service.VideoTaskHoldHeld {
			continue
		}
		switch t.Status {
		case "failed", "cancelled", "expired", "create_failed":
			out = append(out, r.clone(t))
		}
	}
	return out, nil
}
