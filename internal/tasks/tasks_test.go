package tasks

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTaskLifecycle(t *testing.T) {
	manager := NewManager()
	task, _, err := manager.New("copy", "working")
	if err != nil {
		t.Fatal(err)
	}
	manager.Update(task.ID, "half", 50)
	snapshot, ok := manager.Get(task.ID)
	if !ok || snapshot.Progress != 50 || snapshot.Message != "half" {
		t.Fatalf("unexpected snapshot %#v", snapshot)
	}
	manager.Finish(task.ID, errors.New("failed"))
	snapshot, _ = manager.Get(task.ID)
	if snapshot.Status != Failed || snapshot.Error != "failed" {
		t.Fatalf("unexpected failed task %#v", snapshot)
	}
}

func TestTaskCancellation(t *testing.T) {
	manager := NewManager()
	task, ctx, err := manager.New("extract", "working")
	if err != nil {
		t.Fatal(err)
	}
	if !manager.Cancel(task.ID) {
		t.Fatal("task not found")
	}
	<-ctx.Done()
	manager.Finish(task.ID, context.Canceled)
	snapshot, _ := manager.Get(task.ID)
	if snapshot.Status != Cancelled {
		t.Fatalf("status=%s", snapshot.Status)
	}
}

func TestTaskLimitsAndFinishedEviction(t *testing.T) {
	manager := NewManagerWithLimits(1, 2)
	first, _, err := manager.New("copy", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.New("copy", "blocked"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("expected running limit, got %v", err)
	}
	manager.Finish(first.ID, nil)
	if _, ok := manager.Get(first.ID); !ok {
		t.Fatal("finished task was evicted too early")
	}
	for i := 0; i < 2; i++ {
		task, _, err := manager.New("copy", "working")
		if err != nil {
			t.Fatal(err)
		}
		manager.Finish(task.ID, nil)
	}
	items := manager.List()
	if len(items) != 2 {
		t.Fatalf("finished history length=%d", len(items))
	}
	for _, item := range items {
		if item.Status == Running {
			t.Fatalf("running task was evicted: %#v", item)
		}
	}
}

func TestQueuedTasksRunFIFO(t *testing.T) {
	manager := NewManagerWithLimits(1, 8)
	started := make(chan string, 2)
	release := make(chan struct{})
	operation := func(_ context.Context, id string) error {
		started <- id
		<-release
		return nil
	}
	first, err := manager.Enqueue("copy", "first", operation)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Enqueue("copy", "second", operation)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-started:
		if id != first.ID {
			t.Fatalf("first started task=%s", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first task did not start")
	}
	if snapshot, _ := manager.Get(second.ID); snapshot.Status != Queued {
		t.Fatalf("second task status=%s", snapshot.Status)
	}
	close(release)
	for _, expected := range []string{first.ID, second.ID} {
		deadline := time.Now().Add(2 * time.Second)
		for {
			snapshot, _ := manager.Get(expected)
			if snapshot.Status == Succeeded {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("task %s did not finish: %#v", expected, snapshot)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestTaskSnapshotsDoNotExposeContext(t *testing.T) {
	manager := NewManager()
	task, _, err := manager.New("copy", "working")
	if err != nil {
		t.Fatal(err)
	}
	items := manager.List()
	if len(items) != 1 || items[0].ID != task.ID || items[0].ctx != nil {
		t.Fatalf("unexpected items %#v", items)
	}
}
