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

// Task 是任务对外的只读快照结构；内部还保存 context、取消函数与待执行操作。
// 这些内部字段不会被 snapshot 复制到 API 响应中。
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

// Manager 是有界后台任务队列。
//
// 所有字段均由 mu 保护；queue 为等待中的任务（FIFO），running 为当前运行数，
// 上限分别为 maxRunning、maxWaiting（默认 32）与 maxFinished（默认 64）。
type Manager struct {
	mu          sync.RWMutex
	tasks       map[string]*Task
	queue       []*Task
	running     int
	maxRunning  int
	maxFinished int
	maxWaiting  int
}

// NewManager 使用单并发与保留 64 个终态任务的默认配置创建管理器。
func NewManager() *Manager { return NewManagerWithLimits(1, 64) }

// NewManagerWithLimits 创建自定义管理器；非正的上限回退到默认值（1 并发、64 历史）。
func NewManagerWithLimits(maxRunning, maxFinished int) *Manager {
	if maxRunning <= 0 {
		maxRunning = 1
	}
	if maxFinished <= 0 {
		maxFinished = 64
	}
	return &Manager{tasks: make(map[string]*Task), maxRunning: maxRunning, maxFinished: maxFinished, maxWaiting: 32}
}

// newTask 分配随机 ID、创建可取消 context 并初始化排队状态的任务。
// 随机数失败时返回错误，不生成可能冲突的 ID。
func newTask(kind, message string) (*Task, error) {
	idBytes := make([]byte, 12)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	return &Task{ID: hex.EncodeToString(idBytes), Kind: kind, Message: message, Status: Queued, CreatedAt: now, UpdatedAt: now, ctx: ctx, cancel: cancel}, nil
}

// Enqueue 把操作放入 FIFO 等待队列，返回任务快照。
// 等待队列达到 maxWaiting 时返回 ErrTooMany 并取消刚创建的 context；
// 入队后会立即尝试调度空闲运行槽位。任务上下文与调用方请求上下文分离，
// 因此 HTTP 请求结束后后台任务仍可继续，直到被显式取消或完成。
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

// New 创建并立即启动一个任务，不进入队列。
// 当前运行数已达 maxRunning 时返回 ErrTooMany；成功时任务直接处于 Running，
// 调用方需要在操作结束时调用 Finish。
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

// scheduleLocked 在持锁状态下把等待队列中的任务逐个放入空闲槽位。
// 已取消或状态不再是 Queued 的任务会被跳过；每个任务在独立 goroutine 中执行，
// 完成后由 run 调用 Finish 归还槽位并触发下一轮调度。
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

// run 执行任务操作并把结果交给 Finish；操作函数必须响应传入的 context 取消。
func (m *Manager) run(t *Task) {
	err := t.operation(t.ctx, t.ID)
	m.Finish(t.ID, err)
}

// Update 更新运行中任务的消息与进度。消息截断到 512 个 rune，
// 进度只接受 0–100（负数或超界值被忽略），并刷新 UpdatedAt。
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

// Finish 结束运行中的任务：Canceled context 优先判定为取消，
// 否则按 err 设置 Failed/Succeeded（成功强制进度 100）。
// 完成后清理内部 context/操作引用、淘汰超额终态任务并调度下一个等待任务。
// 对不存在或非运行态任务调用是安全的空操作。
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

// evictFinishedLocked 只保留最近的 maxFinished 个终态任务，按 UpdatedAt 淘汰最旧的。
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

// Get 返回指定任务的状态快照。
func (m *Manager) Get(id string) (Task, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	if !ok {
		return Task{}, false
	}
	return snapshot(t), true
}

// List 返回所有任务的状态快照，按创建时间从新到旧排序。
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

// Cancel 请求取消任务：排队中的任务直接变为 Cancelled 并从队列移除；
// 运行中的任务只调用其 context 取消函数，由操作函数自行退出并在 Finish 中落状态。
// 任务不存在返回 false；已完成任务调用取消无影响并返回 true。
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

// Close 取消所有排队与运行中的任务，用于服务优雅退出；
// 它不会等待任务 goroutine 结束，调用方应结合其他资源关闭顺序使用。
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
