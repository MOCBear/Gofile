package tasks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"sync"
	"time"
)

type Status string

const (
	Queued    Status = "queued"
	Running   Status = "running"
	Succeeded Status = "succeeded"
	Failed    Status = "failed"
	Cancelled Status = "cancelled"
)

var ErrTooMany = errors.New("任务等待队列已满，请稍后重试")

type Operation func(context.Context, string) error

type Task struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Message   string    `json:"message"`
	Status    Status    `json:"status"`
	Progress  float64   `json:"progress"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	ctx       context.Context
	cancel    context.CancelFunc
	operation Operation
}

type Manager struct {
	mu          sync.RWMutex
	tasks       map[string]*Task
	queue       []*Task
	running     int
	maxRunning  int
	maxFinished int
	maxWaiting  int
}

func NewManager() *Manager { return NewManagerWithLimits(1, 64) }

func NewManagerWithLimits(maxRunning, maxFinished int) *Manager {
	if maxRunning <= 0 {
		maxRunning = 1
	}
	if maxFinished <= 0 {
		maxFinished = 64
	}
	return &Manager{tasks: make(map[string]*Task), maxRunning: maxRunning, maxFinished: maxFinished, maxWaiting: 32}
}

func newTask(kind, message string) (*Task, error) {
	idBytes := make([]byte, 12)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	return &Task{ID: hex.EncodeToString(idBytes), Kind: kind, Message: message, Status: Queued, CreatedAt: now, UpdatedAt: now, ctx: ctx, cancel: cancel}, nil
}

func (m *Manager) Enqueue(kind, message string, operation Operation) (Task, error) {
	t, err := newTask(kind, message)
	if err != nil {
		return Task{}, err
	}
	t.operation = operation
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.queue) >= m.maxWaiting {
		t.cancel()
		return Task{}, ErrTooMany
	}
	m.tasks[t.ID] = t
	m.queue = append(m.queue, t)
	m.scheduleLocked()
	return snapshot(t), nil
}

func (m *Manager) New(kind, message string) (*Task, context.Context, error) {
	t, err := newTask(kind, message)
	if err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running >= m.maxRunning {
		t.cancel()
		return nil, nil, ErrTooMany
	}
	t.Status = Running
	m.running++
	m.tasks[t.ID] = t
	return t, t.ctx, nil
}

func (m *Manager) scheduleLocked() {
	for m.running < m.maxRunning && len(m.queue) > 0 {
		t := m.queue[0]
		m.queue = m.queue[1:]
		if t.Status != Queued || t.ctx.Err() != nil {
			continue
		}
		t.Status = Running
		t.UpdatedAt = time.Now()
		m.running++
		go m.run(t)
	}
}

func (m *Manager) run(t *Task) {
	err := t.operation(t.ctx, t.ID)
	m.Finish(t.ID, err)
}

func (m *Manager) Update(id, message string, progress float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tasks[id]; ok && t.Status == Running {
		if message != "" {
			runes := []rune(message)
			if len(runes) > 512 {
				message = string(runes[:512])
			}
			t.Message = message
		}
		if progress >= 0 && progress <= 100 {
			t.Progress = progress
		}
		t.UpdatedAt = time.Now()
	}
}

func (m *Manager) Finish(id string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok || t.Status != Running {
		return
	}
	m.running--
	if t.ctx.Err() == context.Canceled {
		t.Status = Cancelled
		t.Message = "已取消"
	} else if err != nil {
		t.Status = Failed
		t.Error = err.Error()
	} else {
		t.Status = Succeeded
		t.Progress = 100
		t.Message = "已完成"
	}
	t.UpdatedAt = time.Now()
	t.cancel()
	t.ctx = nil
	t.cancel = nil
	t.operation = nil
	m.evictFinishedLocked()
	m.scheduleLocked()
}

func (m *Manager) evictFinishedLocked() {
	finished := make([]*Task, 0, len(m.tasks))
	for _, task := range m.tasks {
		if task.Status != Running && task.Status != Queued {
			finished = append(finished, task)
		}
	}
	if len(finished) <= m.maxFinished {
		return
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].UpdatedAt.Before(finished[j].UpdatedAt) })
	for _, task := range finished[:len(finished)-m.maxFinished] {
		delete(m.tasks, task.ID)
	}
}

func (m *Manager) Get(id string) (Task, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	if !ok {
		return Task{}, false
	}
	return snapshot(t), true
}

func (m *Manager) List() []Task {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, snapshot(t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (m *Manager) Cancel(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return false
	}
	if t.Status == Queued {
		t.Status = Cancelled
		t.Message = "已取消"
		t.UpdatedAt = time.Now()
		t.cancel()
		t.ctx = nil
		t.cancel = nil
		t.operation = nil
		for i, queued := range m.queue {
			if queued.ID == id {
				m.queue = append(m.queue[:i], m.queue[i+1:]...)
				break
			}
		}
		m.evictFinishedLocked()
		return true
	}
	if t.Status == Running && t.cancel != nil {
		t.cancel()
	}
	return true
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tasks {
		if (t.Status == Running || t.Status == Queued) && t.cancel != nil {
			t.cancel()
		}
	}
}

func snapshot(t *Task) Task {
	return Task{ID: t.ID, Kind: t.Kind, Message: t.Message, Status: t.Status, Progress: t.Progress, Error: t.Error, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}
}
