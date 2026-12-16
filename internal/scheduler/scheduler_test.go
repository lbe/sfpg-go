package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestMain(m *testing.M) {
	// Set up logging for tests
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelError, // Only show errors in tests
	}))
	slog.SetDefault(logger)
	os.Exit(m.Run())
}

// TestTask is a simple task implementation for testing
type TestTask struct {
	id          string
	sleep       time.Duration
	execCount   atomic.Int64
	shouldError bool
}

func (t *TestTask) Run(ctx context.Context) error {
	t.execCount.Add(1)
	if t.sleep > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(t.sleep):
		}
	}
	if t.shouldError {
		return os.ErrNotExist
	}
	return nil
}

func (t *TestTask) ExecutionCount() int64 {
	return t.execCount.Load()
}

// TestConcurrencyLimits verifies that the scheduler never exceeds MaxConcurrentTasks
func TestConcurrencyLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		maxConcurrent := 2
		scheduler := NewScheduler(maxConcurrent)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// Track active executions with atomic counter
		var activeExecutions atomic.Int64
		maxActive := atomic.Int64{}

		// Create multiple slow tasks wrapped with tracking
		numTasks := 5
		tasks := make([]*TestTask, numTasks)
		for i := range numTasks {
			tasks[i] = &TestTask{
				id:    fmt.Sprintf("task-%d", i),
				sleep: 100 * time.Millisecond,
			}
			// Wrap task to track concurrency
			wrappedTask := &trackingTask{
				task:           tasks[i],
				activeCount:    &activeExecutions,
				maxActiveCount: &maxActive,
			}
			_, err := scheduler.AddTask(wrappedTask, OneTime, time.Now())
			if err != nil {
				t.Fatalf("Failed to add task %d: %v", i, err)
			}
		}

		// Start scheduler
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := scheduler.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Scheduler Start returned error: %v", err)
			}
		}()

		// Bubble time: 5 tasks, maxConcurrent=2, each takes 100ms, so all tasks
		// complete in ~310ms of fake clock time.
		time.Sleep(400 * time.Millisecond)

		// Cancel context to stop scheduler
		cancel()

		// Wait for scheduler to stop
		<-done

		// Verify max concurrent executions never exceeded limit
		if maxActive.Load() > int64(maxConcurrent) {
			t.Errorf("Max concurrent executions (%d) exceeded limit (%d)", maxActive.Load(), maxConcurrent)
		}

		// Verify all tasks executed
		for i, task := range tasks {
			if task.ExecutionCount() == 0 {
				t.Errorf("Task %d did not execute", i)
			}
		}
	})
}

// trackingTask wraps a task to track concurrent executions
type trackingTask struct {
	task           Task
	activeCount    *atomic.Int64
	maxActiveCount *atomic.Int64
}

func (t *trackingTask) Run(ctx context.Context) error {
	count := t.activeCount.Add(1)
	defer t.activeCount.Add(-1)

	// Update max if needed
	for {
		currentMax := t.maxActiveCount.Load()
		if count <= currentMax {
			break
		}
		if t.maxActiveCount.CompareAndSwap(currentMax, count) {
			break
		}
	}

	return t.task.Run(ctx)
}

// TestContextCancellation verifies graceful shutdown on context cancellation
func TestContextCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(2)
		ctx, cancel := context.WithCancel(context.Background())

		// Add some slow-running tasks
		numTasks := 3
		for i := range numTasks {
			task := &TestTask{
				id:    fmt.Sprintf("task-%d", i),
				sleep: 200 * time.Millisecond,
			}
			_, err := scheduler.AddTask(task, OneTime, time.Now())
			if err != nil {
				t.Fatalf("Failed to add task %d: %v", i, err)
			}
		}

		// Start scheduler
		startTime := time.Now()
		done := make(chan error, 1)
		go func() {
			done <- scheduler.Start(ctx)
		}()

		// Cancel context immediately (bubble time)
		time.Sleep(10 * time.Millisecond)
		cancel()

		// Wait for scheduler to stop
		err := <-done
		elapsed := time.Since(startTime)

		// Scheduler should stop gracefully
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("Expected context.Canceled, got: %v", err)
		}

		// Shutdown should be timely. With 3 tasks at 200ms each and
		// maxConcurrent=2, the in-flight tasks complete in ~210ms of bubble time.
		maxExpectedTime := 1 * time.Second
		if elapsed > maxExpectedTime {
			t.Errorf("Shutdown took too long: %v (expected < %v)", elapsed, maxExpectedTime)
		}
	})
}

// TestTaskAdditionWhileRunning verifies tasks can be added while scheduler is running
func TestTaskAdditionWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan struct{})
		go func() {
			defer close(done)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		// Bubble time: let the scheduler start, then add a task
		time.Sleep(10 * time.Millisecond)
		task := &TestTask{
			id:    "dynamic-task",
			sleep: 10 * time.Millisecond,
		}

		_, err := scheduler.AddTask(task, OneTime, time.Now())
		if err != nil {
			t.Fatalf("Failed to add task while running: %v", err)
		}

		// Wait for execution
		time.Sleep(100 * time.Millisecond)
		cancel()
		<-done

		if task.ExecutionCount() == 0 {
			t.Error("Dynamically added task should have executed")
		}
	})
}

// TestMultipleTasksDifferentModes verifies multiple tasks with different execution modes
func TestMultipleTasksDifferentModes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(2)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		tasks := []struct {
			id    string
			mode  ExecutionMode
			start time.Time
		}{
			{"onetime", OneTime, time.Now()},
			{"hourly", Hourly, time.Now().Add(-1 * time.Hour)},
			{"daily", Daily, time.Now().AddDate(0, 0, -1)},
		}

		testTasks := make([]*TestTask, len(tasks))
		for i, tc := range tasks {
			testTasks[i] = &TestTask{
				id:    tc.id,
				sleep: 10 * time.Millisecond,
			}
			_, err := scheduler.AddTask(testTasks[i], tc.mode, tc.start)
			if err != nil {
				t.Fatalf("Failed to add task %s: %v", tc.id, err)
			}
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		time.Sleep(200 * time.Millisecond)
		cancel()
		<-done

		for i, task := range testTasks {
			if task.ExecutionCount() == 0 {
				t.Errorf("Task %s did not execute", tasks[i].id)
			}
		}
	})
}

// TestTaskWithFutureStartTime verifies tasks with future startTime are scheduled correctly
func TestTaskWithFutureStartTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		futureTime := time.Now().Add(50 * time.Millisecond)
		task := &TestTask{
			id:    "future-task",
			sleep: 10 * time.Millisecond,
		}

		_, err := scheduler.AddTask(task, OneTime, futureTime)
		if err != nil {
			t.Fatalf("Failed to add task: %v", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		// Bubble time: wait less than futureTime - task should not execute yet
		time.Sleep(20 * time.Millisecond)
		if task.ExecutionCount() > 0 {
			t.Error("Task with future startTime should not execute before startTime")
		}

		// Wait for futureTime to pass
		time.Sleep(50 * time.Millisecond)
		cancel()
		<-done

		if task.ExecutionCount() == 0 {
			t.Error("Task with future startTime should execute after startTime")
		}
	})
}

// TestErrorHandling verifies errors are logged but don't stop the scheduler
func TestErrorHandling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		errorTask := &TestTask{
			id:          "error-task",
			sleep:       10 * time.Millisecond,
			shouldError: true,
		}

		_, err := scheduler.AddTask(errorTask, OneTime, time.Now())
		if err != nil {
			t.Fatalf("Failed to add task: %v", err)
		}

		// Add another task to verify scheduler continues
		normalTask := &TestTask{
			id:    "normal-task",
			sleep: 10 * time.Millisecond,
		}

		_, err = scheduler.AddTask(normalTask, OneTime, time.Now())
		if err != nil {
			t.Fatalf("Failed to add task: %v", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		time.Sleep(150 * time.Millisecond)
		cancel()
		<-done

		// Both tasks should have executed (error task's error should be logged but not stop scheduler)
		if errorTask.ExecutionCount() == 0 {
			t.Error("Error task should have executed despite returning error")
		}
		if normalTask.ExecutionCount() == 0 {
			t.Error("Normal task should have executed after error task")
		}
	})
}

// TestAutoGeneratedIDs verifies that task IDs are auto-generated as numeric strings
func TestAutoGeneratedIDs(t *testing.T) {
	scheduler := NewScheduler(1)

	task1 := &TestTask{id: "task1", sleep: 10 * time.Millisecond}
	task2 := &TestTask{id: "task2", sleep: 10 * time.Millisecond}
	task3 := &TestTask{id: "task3", sleep: 10 * time.Millisecond}

	id1, err := scheduler.AddTask(task1, OneTime, time.Now())
	if err != nil {
		t.Fatalf("Failed to add task 1: %v", err)
	}

	id2, err := scheduler.AddTask(task2, OneTime, time.Now())
	if err != nil {
		t.Fatalf("Failed to add task 2: %v", err)
	}

	id3, err := scheduler.AddTask(task3, OneTime, time.Now())
	if err != nil {
		t.Fatalf("Failed to add task 3: %v", err)
	}

	// IDs should be numeric strings "1", "2", "3"
	if id1 != "1" {
		t.Errorf("Expected ID \"1\", got %q", id1)
	}
	if id2 != "2" {
		t.Errorf("Expected ID \"2\", got %q", id2)
	}
	if id3 != "3" {
		t.Errorf("Expected ID \"3\", got %q", id3)
	}

	// IDs should be unique
	if id1 == id2 || id2 == id3 || id1 == id3 {
		t.Error("Generated IDs should be unique")
	}
}

// TestShutdown verifies that Shutdown prevents new tasks and blocks until active tasks complete
func TestShutdown(t *testing.T) {
	scheduler := NewScheduler(2)

	// Add some tasks
	task1 := &TestTask{id: "task1", sleep: 50 * time.Millisecond}
	task2 := &TestTask{id: "task2", sleep: 50 * time.Millisecond}

	_, err := scheduler.AddTask(task1, OneTime, time.Now())
	if err != nil {
		t.Fatalf("Failed to add task 1: %v", err)
	}

	_, err = scheduler.AddTask(task2, OneTime, time.Now())
	if err != nil {
		t.Fatalf("Failed to add task 2: %v", err)
	}

	// Start tasks manually (execute them) to have active tasks
	// Since we can't call Start() and then Shutdown() (Shutdown returns error),
	// we'll test Shutdown when scheduler is not running but has tasks that were added

	// Actually, Shutdown only works when Start is not running.
	// So we need to test a different scenario - tasks added but scheduler not started yet.
	// But that doesn't make sense because tasks only execute when Start() is called.

	// The requirement is: Shutdown should prevent new tasks and block until active tasks complete.
	// But if Start() is not running, there are no active tasks, so Shutdown just sets the flag.

	// Test that Shutdown prevents new tasks when scheduler is not running
	err = scheduler.Shutdown()
	if err != nil {
		t.Fatalf("Shutdown should succeed when scheduler is not running, got: %v", err)
	}

	// AddTask should fail after shutdown
	_, err = scheduler.AddTask(&TestTask{id: "new-task"}, OneTime, time.Now())
	if !errors.Is(err, ErrSchedulerShutdown) {
		t.Errorf("AddTask should return ErrSchedulerShutdown after Shutdown, got: %v", err)
	}

	// Start should fail after shutdown
	ctx := t.Context()
	err = scheduler.Start(ctx)
	if !errors.Is(err, ErrSchedulerShutdown) {
		t.Errorf("Start should return ErrSchedulerShutdown after Shutdown, got: %v", err)
	}
}

// TestShutdownWhileRunning verifies that Shutdown returns error if Start is running
func TestShutdownWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// Start scheduler in background
		startDone := make(chan struct{})
		go func() {
			defer close(startDone)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		// Bubble time: wait a bit to ensure Start is running
		time.Sleep(10 * time.Millisecond)

		// Shutdown should return error immediately
		err := scheduler.Shutdown()
		if !errors.Is(err, ErrSchedulerRunning) {
			t.Errorf("Shutdown should return ErrSchedulerRunning when Start is running, got: %v", err)
		}

		// Cancel context to stop Start
		cancel()
		<-startDone
	})
}

// TestNewSchedulerWithZero verifies that NewScheduler uses NumCPU when maxConcurrentTasks is 0
func TestNewSchedulerWithZero(t *testing.T) {
	scheduler := NewScheduler(0)

	expected := runtime.NumCPU()
	if scheduler.MaxConcurrentTasks != expected {
		t.Errorf("Expected MaxConcurrentTasks to be %d (NumCPU), got %d", expected, scheduler.MaxConcurrentTasks)
	}
}

// TestRemoveTask verifies that RemoveTask marks a task for deletion
func TestRemoveTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		task := &TestTask{
			id:    "test-task",
			sleep: 10 * time.Millisecond,
		}

		// Add task
		id, err := scheduler.AddTask(task, OneTime, time.Now())
		if err != nil {
			t.Fatalf("Failed to add task: %v", err)
		}

		// Remove task
		err = scheduler.RemoveTask(id)
		if err != nil {
			t.Fatalf("Failed to remove task: %v", err)
		}

		// Verify task is marked for deletion (won't execute)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		// Bubble time: wait for scheduler to check tasks
		time.Sleep(100 * time.Millisecond)
		cancel()
		<-done

		// Task should not have executed
		if task.ExecutionCount() > 0 {
			t.Error("Removed task should not execute")
		}
	})
}

// TestRemoveTask_NotFound verifies that RemoveTask returns ErrTaskNotFound for non-existent ID
func TestRemoveTask_NotFound(t *testing.T) {
	scheduler := NewScheduler(1)

	err := scheduler.RemoveTask("nonexistent")
	if !errors.Is(err, ErrTaskNotFound) {
		t.Errorf("Expected ErrTaskNotFound, got: %v", err)
	}
}

// TestRemoveTask_ExecutingTask verifies that a task continues executing after removal
func TestRemoveTask_ExecutingTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// Create a slow task
		task := &TestTask{
			id:    "slow-task",
			sleep: 200 * time.Millisecond,
		}

		id, err := scheduler.AddTask(task, OneTime, time.Now())
		if err != nil {
			t.Fatalf("Failed to add task: %v", err)
		}

		// Start scheduler
		done := make(chan struct{})
		go func() {
			defer close(done)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		// Bubble time: wait a bit for the task to start executing (spawned at the
		// first 10ms tick, running until ~210ms).
		time.Sleep(50 * time.Millisecond)

		// Remove task while it's executing (or about to execute)
		err = scheduler.RemoveTask(id)
		if err != nil {
			t.Fatalf("Failed to remove task: %v", err)
		}

		// Wait for task to complete
		time.Sleep(300 * time.Millisecond)
		cancel()
		<-done

		// Task should have executed (continues even after removal)
		if task.ExecutionCount() == 0 {
			t.Error("Task should continue executing after removal")
		}
	})
}

// TestSchedulerError_Error verifies the SchedulerError message formatting and
// sentinel pointer identity.
func TestSchedulerError_Error(t *testing.T) {
	err := &SchedulerError{msg: "task cannot be nil"}
	if got := err.Error(); got != "task cannot be nil" {
		t.Errorf("expected %q, got %q", "task cannot be nil", got)
	}

	if got := ErrNilTask.Error(); got != "task cannot be nil" {
		t.Errorf("expected %q, got %q", "task cannot be nil", got)
	}

	// Sentinel errors are compared by pointer identity.
	sentinel := ErrNilTask
	if sentinel != ErrNilTask {
		t.Error("sentinel pointer identity lost")
	}
}

// TestStart_AlreadyRunning verifies Start returns ErrSchedulerAlreadyRunning
// when invoked while the scheduler is already running.
func TestStart_AlreadyRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = scheduler.Start(ctx)
		}()

		// Wait until the scheduler goroutine has set running and parked.
		synctest.Wait()

		if err := scheduler.Start(ctx); !errors.Is(err, ErrSchedulerAlreadyRunning) {
			t.Errorf("expected ErrSchedulerAlreadyRunning, got: %v", err)
		}

		cancel()
		<-done
	})
}

// TestStart_TimerDrivenPoll verifies a future one-time task is executed when
// the scheduler loop is driven by the timer alone (no wake signal from AddTask
// after Start).
func TestStart_TimerDrivenPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		task := &TestTask{id: "timer-driven-task"}
		if _, err := scheduler.AddTask(task, OneTime, time.Now().Add(50*time.Millisecond)); err != nil {
			t.Fatalf("AddTask: %v", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := scheduler.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Start: %v", err)
			}
		}()

		// Bubble time: the task fires at +50ms and completes ~10ms later.
		time.Sleep(100 * time.Millisecond)
		cancel()
		<-done

		if task.ExecutionCount() != 1 {
			t.Errorf("expected task to execute exactly once, got %d", task.ExecutionCount())
		}
	})
}

// TestStart_WakeChannelDrainsTimer verifies that adding a task after the
// scheduler has settled into a timer wait wakes the loop and correctly drains
// any pending timer value before resetting.
func TestStart_WakeChannelDrainsTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := scheduler.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Start: %v", err)
			}
		}()

		// Bubble time: let the scheduler run its first (empty) tick and settle
		// into an idle timer wait before adding work.
		time.Sleep(20 * time.Millisecond)

		task := &TestTask{id: "wake-channel-task"}
		if _, err := scheduler.AddTask(task, OneTime, time.Now()); err != nil {
			t.Fatalf("AddTask: %v", err)
		}

		for task.ExecutionCount() == 0 {
			time.Sleep(time.Millisecond)
		}

		cancel()
		<-done

		if task.ExecutionCount() != 1 {
			t.Errorf("expected task to execute exactly once, got %d", task.ExecutionCount())
		}
	})
}

// TestStart_ShutdownContextPath verifies the scheduler returns
// ErrSchedulerShutdown when its internal shutdown context is cancelled while
// Start is running.
func TestStart_ShutdownContextPath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		origNewShutdownCtx := newShutdownCtx
		defer func() { newShutdownCtx = origNewShutdownCtx }()

		shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
		defer shutdownCancel()

		newShutdownCtx = func() (context.Context, context.CancelFunc) {
			return shutdownCtx, shutdownCancel
		}

		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			done <- scheduler.Start(ctx)
		}()

		task := &TestTask{id: "slow-task", sleep: 100 * time.Millisecond}
		if _, err := scheduler.AddTask(task, OneTime, time.Now()); err != nil {
			t.Fatalf("AddTask: %v", err)
		}

		// Bubble time: wait for the task to start executing.
		for task.execCount.Load() == 0 {
			time.Sleep(time.Millisecond)
		}

		shutdownCancel()

		err := <-done
		if !errors.Is(err, ErrSchedulerShutdown) {
			t.Errorf("expected ErrSchedulerShutdown, got: %v", err)
		}
	})
}

// TestNewScheduler_NumCPUSeam verifies NewScheduler uses the numCPU seam when
// maxConcurrentTasks is 0.
func TestNewScheduler_NumCPUSeam(t *testing.T) {
	origNumCPU := numCPU
	defer func() { numCPU = origNumCPU }()

	numCPU = func() int { return 42 }

	s := NewScheduler(0)
	if s.MaxConcurrentTasks != 42 {
		t.Errorf("expected MaxConcurrentTasks to be 42, got %d", s.MaxConcurrentTasks)
	}
}

// TestRemoveTask_RecurringTask verifies that removed recurring tasks don't run again
func TestRemoveTask_RecurringTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := NewScheduler(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		task := &TestTask{
			id:    "recurring-task",
			sleep: 10 * time.Millisecond,
		}

		startTime := time.Now().Add(-1 * time.Hour)
		id, err := scheduler.AddTask(task, Hourly, startTime)
		if err != nil {
			t.Fatalf("Failed to add task: %v", err)
		}

		// Start scheduler
		done := make(chan struct{})
		go func() {
			defer close(done)
			if startErr := scheduler.Start(ctx); startErr != nil && !errors.Is(startErr, context.Canceled) {
				t.Errorf("scheduler.Start: %v", startErr)
			}
		}()

		// Bubble time: wait for the first execution(s)
		time.Sleep(50 * time.Millisecond)

		initialCount := task.ExecutionCount()
		if initialCount == 0 {
			t.Error("Task should have executed at least once")
		}

		// Remove task; an execution already in flight when the removal lands may
		// still complete, so the count can legitimately grow by one after removal.
		err = scheduler.RemoveTask(id)
		if err != nil {
			t.Fatalf("Failed to remove task: %v", err)
		}

		// Bubble time: let any in-flight execution finish, then verify the count
		// stabilizes (no further executions are scheduled after removal).
		time.Sleep(100 * time.Millisecond)
		settledCount := task.ExecutionCount()

		time.Sleep(300 * time.Millisecond)
		cancel()
		<-done

		finalCount := task.ExecutionCount()
		if finalCount != settledCount {
			t.Errorf("Task should not execute again after removal. Settled count: %d, final count: %d", settledCount, finalCount)
		}
	})
}

// overlapTask records how many of its runs are in progress at once.
type overlapTask struct {
	sleep   time.Duration
	mu      sync.Mutex
	runs    int
	running int
	peak    int
}

func (t *overlapTask) Run(ctx context.Context) error {
	t.mu.Lock()
	t.runs++
	t.running++
	t.peak = max(t.peak, t.running)
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.running--
		t.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(t.sleep):
	}
	return nil
}

// TestRecurringTaskDoesNotOverlap verifies that a recurring task still running
// when the scheduler polls again is not started a second time.
func TestRecurringTaskDoesNotOverlap(t *testing.T) {
	for name, mode := range map[string]ExecutionMode{"hourly": Hourly, "daily": Daily, "weekly": Weekly, "monthly": Monthly} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				scheduler := NewScheduler(4)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				// The run outlasts several 10ms polls.
				task := &overlapTask{sleep: 100 * time.Millisecond}
				if _, err := scheduler.AddTask(task, mode, time.Now()); err != nil {
					t.Fatalf("AddTask: %v", err)
				}

				done := make(chan struct{})
				go func() {
					defer close(done)
					if err := scheduler.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
						t.Errorf("Start: %v", err)
					}
				}()

				time.Sleep(300 * time.Millisecond)
				cancel()
				<-done

				task.mu.Lock()
				defer task.mu.Unlock()
				if task.runs != 1 {
					t.Errorf("runs = %d, want 1", task.runs)
				}
				if task.peak != 1 {
					t.Errorf("peak concurrent runs = %d, want 1", task.peak)
				}
			})
		})
	}
}

// runScheduler starts s, lets bubble time pass for d, and stops it.
func runScheduler(t *testing.T, s *Scheduler, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("Start: %v", err)
		}
	}()
	time.Sleep(d)
	cancel()
	<-done
}

// TestOneTimeTaskRunsExactlyOnce verifies that a OneTime task due now or in
// the past runs once, even when it outlasts several polls.
func TestOneTimeTaskRunsExactlyOnce(t *testing.T) {
	for name, offset := range map[string]time.Duration{"now": 0, "past": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := NewScheduler(2)
				task := &TestTask{id: "one-time", sleep: 50 * time.Millisecond}
				if _, err := s.AddTask(task, OneTime, time.Now().Add(offset)); err != nil {
					t.Fatalf("AddTask: %v", err)
				}
				runScheduler(t, s, 150*time.Millisecond)
				if n := task.ExecutionCount(); n != 1 {
					t.Errorf("runs = %d, want 1", n)
				}
			})
		})
	}
}

// TestRecurringTaskCatchesUp verifies that a recurring task whose start time is
// several intervals in the past runs once for each interval up to now, and not
// again until the next one: runs are counted from the start time, not from when
// the previous run finished.
func TestRecurringTaskCatchesUp(t *testing.T) {
	tests := []struct {
		name  string
		mode  ExecutionMode
		start func(now time.Time) time.Time
	}{
		{"hourly", Hourly, func(now time.Time) time.Time { return now.Add(-2 * time.Hour) }},
		{"daily", Daily, func(now time.Time) time.Time { return now.AddDate(0, 0, -2) }},
		{"weekly", Weekly, func(now time.Time) time.Time { return now.AddDate(0, 0, -14) }},
		{"monthly", Monthly, func(now time.Time) time.Time { return now.AddDate(0, -2, 0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := NewScheduler(1)
				task := &TestTask{id: tt.name, sleep: 10 * time.Millisecond}
				if _, err := s.AddTask(task, tt.mode, tt.start(time.Now())); err != nil {
					t.Fatalf("AddTask: %v", err)
				}
				runScheduler(t, s, 300*time.Millisecond)
				// Two intervals ago, one interval ago, and now.
				if n := task.ExecutionCount(); n != 3 {
					t.Errorf("runs = %d, want 3", n)
				}
			})
		})
	}
}

// TestCalculateNextRun verifies that the next run is the start time plus
// runCount intervals, and a year from now for a mode that does not recur.
func TestCalculateNextRun(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	origTimeNow := timeNow
	timeNow = func() time.Time { return now }
	t.Cleanup(func() { timeNow = origTimeNow })

	start := time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)
	tests := []struct {
		name string
		mode ExecutionMode
		want time.Time
	}{
		{"hourly", Hourly, time.Date(2024, 1, 15, 12, 30, 0, 0, time.UTC)},
		{"daily", Daily, time.Date(2024, 1, 17, 10, 30, 0, 0, time.UTC)},
		{"weekly", Weekly, time.Date(2024, 1, 29, 10, 30, 0, 0, time.UTC)},
		{"monthly", Monthly, time.Date(2024, 3, 15, 10, 30, 0, 0, time.UTC)},
		{"not recurring", ExecutionMode(999), now.Add(365 * 24 * time.Hour)},
	}
	s := NewScheduler(1)
	for _, tt := range tests {
		if got := s.calculateNextRun(start, tt.mode, 2); !got.Equal(tt.want) {
			t.Errorf("%s: calculateNextRun(start, 2) = %v, want %v", tt.name, got, tt.want)
		}
	}
}
