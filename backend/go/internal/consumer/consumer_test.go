package consumer

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// TestWorkerPoolConcurrencyLimit 验证：
// 1. 固定启动两个 Worker。
// 2. 同时执行的任务最多为两个。
// 3. 多余任务进入本地等待队列。
func TestWorkerPoolConcurrencyLimit(t *testing.T) {
	if workerCount != 2 {
		t.Fatalf("expected workerCount=2, got %d", workerCount)
	}

	if queueCapacity != 2 {
		t.Fatalf("expected queueCapacity=2, got %d", queueCapacity)
	}

	if prefetchCount != 4 {
		t.Fatalf("expected prefetchCount=4, got %d", prefetchCount)
	}

	c := &Consumer{
		activeCancels: make(map[int]context.CancelFunc),
		stopRequested: make(chan struct{}),
	}

	jobs := make(chan amqp.Delivery, queueCapacity)
	workerErr := make(chan error, 1)

	var current atomic.Int32
	var maxConcurrent atomic.Int32
	var completed atomic.Int32

	release := make(chan struct{})
	started := make(chan struct{}, 4)

	handler := func(
		ctx context.Context,
		delivery amqp.Delivery,
	) error {
		now := current.Add(1)

		for {
			old := maxConcurrent.Load()
			if now <= old {
				break
			}
			if maxConcurrent.CompareAndSwap(old, now) {
				break
			}
		}

		started <- struct{}{}

		select {
		case <-release:
		case <-ctx.Done():
			current.Add(-1)
			return ctx.Err()
		}

		current.Add(-1)
		completed.Add(1)
		return nil
	}

	var wg sync.WaitGroup

	for id := 0; id < workerCount; id++ {
		wg.Add(1)

		go func(workerID int) {
			defer wg.Done()
			c.workerWithHandler(
				workerID,
				jobs,
				workerErr,
				handler,
			)
		}(id)
	}

	// 投递四条任务：两条执行，两条等待。
	for i := 0; i < workerCount+queueCapacity; i++ {
		jobs <- amqp.Delivery{}
	}

	// 等待两个 Worker 都开始执行。
	for i := 0; i < workerCount; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("workers did not start in time")
		}
	}

	if got := current.Load(); got != workerCount {
		t.Fatalf(
			"expected %d active workflows, got %d",
			workerCount,
			got,
		)
	}

	if got := len(jobs); got != queueCapacity {
		t.Fatalf(
			"expected waiting queue capacity usage %d, got %d",
			queueCapacity,
			got,
		)
	}

	if got := maxConcurrent.Load(); got > int32(workerCount) {
		t.Fatalf(
			"concurrency limit exceeded: max=%d",
			got,
		)
	}

	// 释放正在执行的任务。
	close(release)
	close(jobs)

	done := make(chan struct{})

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("workers did not finish in time")
	}

	if got := completed.Load(); got != workerCount+queueCapacity {
		t.Fatalf(
			"expected %d completed tasks, got %d",
			workerCount+queueCapacity,
			got,
		)
	}

	if got := maxConcurrent.Load(); got != int32(workerCount) {
		t.Fatalf(
			"expected maximum concurrency %d, got %d",
			workerCount,
			got,
		)
	}
}

// TestBoundedQueueBackpressure 验证：
// Worker 全部忙碌且等待队列已满时，
// Dispatcher 无法继续向本地队列投递任务。
func TestBoundedQueueBackpressure(t *testing.T) {
	jobs := make(chan amqp.Delivery, queueCapacity)

	// 填满本地等待队列。
	for i := 0; i < queueCapacity; i++ {
		jobs <- amqp.Delivery{}
	}

	if got := len(jobs); got != queueCapacity {
		t.Fatalf(
			"expected queue length %d, got %d",
			queueCapacity,
			got,
		)
	}

	// 模拟 Dispatcher 尝试继续投递。
	select {
	case jobs <- amqp.Delivery{}:
		t.Fatal("expected queue to apply backpressure, but send succeeded")
	default:
		// 队列已满，Dispatcher 无法继续投递。
	}

	if got := len(jobs); got != queueCapacity {
		t.Fatalf(
			"queue length should remain %d, got %d",
			queueCapacity,
			got,
		)
	}
}

// TestWorkerSkipsQueuedJobsAfterForceStop 验证：
// 强制停止后，Worker 不再启动等待队列中的任务。
func TestWorkerSkipsQueuedJobsAfterForceStop(t *testing.T) {
	c := &Consumer{
		activeCancels: make(map[int]context.CancelFunc),
		stopRequested: make(chan struct{}),
	}

	c.forced.Store(true)

	jobs := make(chan amqp.Delivery, queueCapacity)
	workerErr := make(chan error, 1)

	for i := 0; i < queueCapacity; i++ {
		jobs <- amqp.Delivery{}
	}
	close(jobs)

	var executed atomic.Int32

	handler := func(
		ctx context.Context,
		delivery amqp.Delivery,
	) error {
		executed.Add(1)
		return nil
	}

	c.workerWithHandler(0, jobs, workerErr, handler)

	if got := executed.Load(); got != 0 {
		t.Fatalf(
			"expected no queued jobs to execute after force stop, got %d",
			got,
		)
	}
}
