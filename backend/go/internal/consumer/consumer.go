package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"

	"my-agent-v2/backend/go/internal/cancellation"
	"my-agent-v2/backend/go/internal/domain"
	"my-agent-v2/backend/go/internal/repository"
	"my-agent-v2/backend/go/internal/workflow"

	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	consumerTag = "workflow-consumer"

	// 固定 Worker 数量。
	workerCount = 2

	// 本地等待队列容量。
	queueCapacity = 2

	// 最多允许 Worker 执行数 + 本地等待数条未确认消息。
	prefetchCount = workerCount + queueCapacity
)

var ErrDeliverySettlement = errors.New(
	"rabbitmq delivery settlement failed",
)

// EventWriter 定义 Consumer 所需的事件写入能力。
type EventWriter interface {
	AppendEvent(event *domain.WorkflowEvent) error
}

type Consumer struct {
	channel   *amqp.Channel
	engine    *workflow.Engine
	runRepo   *repository.RunRepository
	eventRepo EventWriter

	started chan struct{}
	done    chan struct{}

	// stopping：停止 Dispatcher 接收新消息。
	// forced：强制停止，不再启动本地队列中的任务。
	stopping atomic.Bool
	forced   atomic.Bool

	mu sync.Mutex

	// 每个 Worker 同一时刻最多执行一个 Workflow。
	// 用 Worker ID 管理其当前 Workflow 的父 Context。
	activeCancels map[int]context.CancelFunc

	runErr error

	acceptMu      sync.Mutex
	acceptStopped bool

	stopRequested  chan struct{}
	stopSignalOnce sync.Once

	cancelManager *cancellation.Manager
}

func NewConsumer(
	channel *amqp.Channel,
	engine *workflow.Engine,
	runRepo *repository.RunRepository,
	eventRepo EventWriter,
	cancelManager *cancellation.Manager,
) *Consumer {
	return &Consumer{
		channel:       channel,
		engine:        engine,
		runRepo:       runRepo,
		eventRepo:     eventRepo,
		cancelManager: cancelManager,
		started:       make(chan struct{}),
		done:          make(chan struct{}),
		stopRequested: make(chan struct{}),
		activeCancels: make(map[int]context.CancelFunc),
	}
}

// logWithRunID 统一 Consumer 日志格式。
func logWithRunID(runID string, format string, args ...interface{}) {
	log.Printf(
		"[run_id=%s] %s",
		runID,
		fmt.Sprintf(format, args...),
	)
}

// appendRunEvent 写入 Run 生命周期事件。
// 事件写入失败只记录日志，不影响 Run 的执行结果。
func (c *Consumer) appendRunEvent(
	runID string,
	eventType string,
	payload interface{},
) {
	if c.eventRepo == nil {
		logWithRunID(runID, "WARNING: event repository is nil")
		return
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		logWithRunID(
			runID,
			"WARNING: marshal event payload failed: %v",
			err,
		)
		return
	}

	event := &domain.WorkflowEvent{
		RunID:     runID,
		EventType: eventType,
		Payload:   string(payloadBytes),
	}

	if err := c.eventRepo.AppendEvent(event); err != nil {
		logWithRunID(
			runID,
			"WARNING: append event %s failed: %v",
			eventType,
			err,
		)
	}
}

// ack 确认 RabbitMQ 消息。
func (c *Consumer) ack(delivery amqp.Delivery) error {
	if err := delivery.Ack(false); err != nil {
		return fmt.Errorf(
			"%w: ack message: %v",
			ErrDeliverySettlement,
			err,
		)
	}

	return nil
}

// nack 拒绝 RabbitMQ 消息，可以选择是否重新入队。
func (c *Consumer) nack(
	delivery amqp.Delivery,
	requeue bool,
) error {
	if err := delivery.Nack(false, requeue); err != nil {
		return fmt.Errorf(
			"%w: nack message: %v",
			ErrDeliverySettlement,
			err,
		)
	}

	return nil
}

// reject 拒绝无效消息，可以选择是否重新入队。
func (c *Consumer) reject(
	delivery amqp.Delivery,
	requeue bool,
) error {
	if err := delivery.Reject(requeue); err != nil {
		return fmt.Errorf(
			"%w: reject message: %v",
			ErrDeliverySettlement,
			err,
		)
	}

	return nil
}

// Run 启动 Consumer Dispatcher 和固定数量的 Worker。
func (c *Consumer) Run(ctx context.Context) (runErr error) {
	var workerWG sync.WaitGroup

	// 无论正常退出还是异常退出，都必须等待 Worker 收尾。
	defer func() {
		workerWG.Wait()

		c.mu.Lock()
		c.runErr = runErr
		c.mu.Unlock()

		close(c.done)
	}()

	// RabbitMQ 最多向当前 Consumer 推送 4 条未确认消息：
	// 2 条正在执行，最多 2 条等待执行。
	if err := c.channel.Qos(
		prefetchCount,
		0,
		false,
	); err != nil {
		return fmt.Errorf("configure consumer qos: %w", err)
	}

	deliveries, err := c.channel.Consume(
		"workflow.run",
		consumerTag,
		false, // autoAck
		false, // exclusive
		false, // noLocal
		false, // noWait
		nil,
	)
	if err != nil {
		return fmt.Errorf("start consuming message: %w", err)
	}

	// 本地有界等待队列。
	jobs := make(chan amqp.Delivery, queueCapacity)

	// Worker 执行过程中如果发生 ACK/NACK 等结算错误，
	// 通知 Dispatcher 停止接收任务。
	workerErr := make(chan error, 1)

	// 启动固定数量的 Worker。
	for workerID := 0; workerID < workerCount; workerID++ {
		workerWG.Add(1)

		go func(id int) {
			defer workerWG.Done()

			c.worker(id, jobs, workerErr)
		}(workerID)
	}

	close(c.started)

	// 监听 Consumer 生命周期 Context。
	// Context 取消时，停止接收新消息，但不主动取消正在执行的 Workflow。
	go func() {
		select {
		case <-ctx.Done():
			if err := c.StopAccepting(context.Background()); err != nil {
				log.Printf(
					"stop accepting after context cancellation failed: %v",
					err,
				)

				c.ForceStop()
			}

		case <-c.done:
			return
		}
	}()

	log.Printf(
		"consumer started, workers=%d queue_capacity=%d prefetch=%d",
		workerCount,
		queueCapacity,
		prefetchCount,
	)

	var dispatchErr error

dispatchLoop:
	for {
		select {
		case <-c.stopRequested:
			log.Println("consumer dispatcher received stop request")
			break dispatchLoop

		case err := <-workerErr:
			dispatchErr = err
			log.Printf("worker reported fatal error: %v", err)

			c.ForceStop()
			break dispatchLoop

		case delivery, ok := <-deliveries:
			if !ok {
				c.acceptMu.Lock()
				stopped := c.acceptStopped
				c.acceptMu.Unlock()

				if stopped || c.stopping.Load() {
					log.Println("rabbitmq consumer stopped")
					break dispatchLoop
				}

				dispatchErr = errors.New(
					"rabbitmq deliveries channel closed unexpectedly",
				)

				break dispatchLoop
			}

			// 如果已经停止接收，则不再把新消息交给 Worker。
			if c.stopping.Load() {
				log.Println(
					"consumer stopping, leaving delivery unacknowledged",
				)
				break dispatchLoop
			}

			// 把消息放入有界队列。
			// 队列满时 Dispatcher 会阻塞，不会继续无限接收消息。
			select {
			case jobs <- delivery:
				log.Printf(
					"delivery dispatched, waiting_queue=%d",
					len(jobs),
				)

			case <-c.stopRequested:
				log.Println(
					"consumer stopping before delivery dispatch, leaving message unacknowledged",
				)
				break dispatchLoop
			}
		}
	}

	// 关闭任务队列：
	// 正常停止时，Worker 会继续处理已经进入队列的任务。
	// 强制停止时，Worker 会跳过尚未开始的任务。
	close(jobs)

	// 等待所有 Worker 退出。
	// 确保所有 Worker 都已经完成错误上报。
	workerWG.Wait()

	// 防止 Dispatcher 先选中 stopRequested，
	// 导致 Worker 已经上报的结算错误没有被记录。
	if dispatchErr == nil {
		select {
		case err := <-workerErr:
			dispatchErr = err

			log.Printf(
				"worker reported fatal error during shutdown: %v",
				err,
			)

		default:
		}
	}

	if dispatchErr != nil {
		return dispatchErr
	}

	return nil
}

// worker 是固定数量的任务执行单元。
// 每个 Worker 同一时刻只执行一个 Workflow。
func (c *Consumer) worker(
	workerID int,
	jobs <-chan amqp.Delivery,
	workerErr chan<- error,
) {
	c.workerWithHandler(workerID, jobs, workerErr, c.handleDelivery)
}

// workerWithHandler 允许测试注入任务处理函数。
// 生产环境仍然使用 c.handleDelivery。
func (c *Consumer) workerWithHandler(
	workerID int,
	jobs <-chan amqp.Delivery,
	workerErr chan<- error,
	handler func(context.Context, amqp.Delivery) error,
) {
	for delivery := range jobs {
		c.mu.Lock()

		// 强制停止后，不再启动队列中尚未执行的任务。
		if c.forced.Load() {
			c.mu.Unlock()

			log.Printf(
				"worker=%d skipping queued delivery because consumer is forced to stop",
				workerID,
			)

			continue
		}

		workflowCtx, cancel := context.WithCancel(
			context.Background(),
		)

		c.activeCancels[workerID] = cancel

		c.mu.Unlock()

		log.Printf("worker=%d started workflow", workerID)

		err := handler(workflowCtx, delivery)

		c.mu.Lock()
		delete(c.activeCancels, workerID)
		c.mu.Unlock()

		cancel()

		log.Printf("worker=%d finished workflow", workerID)

		if err != nil {
			log.Printf(
				"worker=%d handle delivery failed: %v",
				workerID,
				err,
			)
		}

		if errors.Is(err, ErrDeliverySettlement) {
			select {
			case workerErr <- err:
			default:
			}

			c.ForceStop()
			return
		}
	}
}

func (c *Consumer) StopAccepting(ctx context.Context) error {
	select {
	case <-c.started:

	case <-c.done:
		c.mu.Lock()
		err := c.runErr
		c.mu.Unlock()
		return err

	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case <-c.done:
		c.mu.Lock()
		err := c.runErr
		c.mu.Unlock()
		return err

	default:
	}

	c.acceptMu.Lock()
	defer c.acceptMu.Unlock()

	if c.acceptStopped {
		return nil
	}

	select {
	case <-c.done:
		c.mu.Lock()
		err := c.runErr
		c.mu.Unlock()
		return err

	default:
	}

	// 与 ForceStop 及 Dispatcher 的停止状态协调。
	c.mu.Lock()

	if err := c.channel.Cancel(consumerTag, false); err != nil {
		c.mu.Unlock()

		return fmt.Errorf(
			"cancel rabbitmq consumer: %w",
			err,
		)
	}

	c.stopping.Store(true)

	c.stopSignalOnce.Do(func() {
		close(c.stopRequested)
	})

	c.mu.Unlock()

	c.acceptStopped = true

	log.Println("consumer stopped accepting new messages")

	return nil
}

// ForceStop 强制停止 Consumer。
// 取消所有正在执行的 Workflow，但不强制杀死 goroutine。
func (c *Consumer) ForceStop() {
	c.mu.Lock()

	c.stopping.Store(true)
	c.forced.Store(true)

	c.stopSignalOnce.Do(func() {
		close(c.stopRequested)
	})

	// 收集所有活动 Worker 的取消函数。
	cancels := make([]context.CancelFunc, 0, len(c.activeCancels))

	for _, cancel := range c.activeCancels {
		cancels = append(cancels, cancel)
	}

	c.mu.Unlock()

	if len(cancels) == 0 {
		log.Println("force stop: no active workflow")
		return
	}

	// 锁外发送取消信号。
	for _, cancel := range cancels {
		cancel()
	}

	log.Printf(
		"force stop: cancellation signals sent to %d active workflows",
		len(cancels),
	)
}

func (c *Consumer) Wait(ctx context.Context) error {
	select {
	case <-c.done:
		c.mu.Lock()
		err := c.runErr
		c.mu.Unlock()

		return err

	case <-ctx.Done():
		return ctx.Err()
	}
}

// finishCancellation 负责完成用户主动取消的收尾。
// 只有数据库状态为 cancelling 时，才执行 cancelling -> cancelled。
// 状态持久化成功后才 ACK RabbitMQ 消息。
//
// handled=true 表示这条消息已经按取消流程处理。
func (c *Consumer) finishCancellation(
	delivery amqp.Delivery,
	runID string,
) (bool, error) {
	run, err := c.runRepo.GetRunByID(runID)
	if err != nil {
		if nackErr := c.nack(delivery, true); nackErr != nil {
			return false, fmt.Errorf(
				"query run during cancellation failed: %v; %w",
				err,
				nackErr,
			)
		}

		return false, fmt.Errorf(
			"query run during cancellation failed: %w",
			err,
		)
	}

	switch run.Status {
	case "cancelling":
		if err := c.runRepo.MarkRunCancelled(runID); err != nil {
			if nackErr := c.nack(delivery, true); nackErr != nil {
				return false, fmt.Errorf(
					"mark run cancelled failed: %v; %w",
					err,
					nackErr,
				)
			}

			return false, fmt.Errorf(
				"mark run cancelled failed: %w",
				err,
			)
		}

		logWithRunID(
			runID,
			"run status updated from cancelling to cancelled",
		)

		if err := c.ack(delivery); err != nil {
			return false, err
		}

		logWithRunID(
			runID,
			"cancelled workflow message acknowledged",
		)

		return true, nil

	case "cancelled":
		// 可能是之前已经完成状态更新，但 ACK 前发生异常。
		// 再次投递时直接 ACK 即可。
		logWithRunID(
			runID,
			"run already cancelled, acknowledging message",
		)

		if err := c.ack(delivery); err != nil {
			return false, err
		}

		return true, nil

	default:
		return false, nil
	}
}

func (c *Consumer) handleDelivery(
	ctx context.Context,
	delivery amqp.Delivery,
) error {
	// 1. 解析 Outbox
	var outbox domain.Outbox

	if err := json.Unmarshal(delivery.Body, &outbox); err != nil {
		if rejectErr := c.reject(delivery, false); rejectErr != nil {
			return fmt.Errorf(
				"unmarshal outbox failed: %v; %w",
				err,
				rejectErr,
			)
		}

		return fmt.Errorf("unmarshal outbox failed: %w", err)
	}

	runID := outbox.RunID

	logWithRunID(
		runID,
		"received workflow message event_id=%s event_type=%s",
		outbox.EventID,
		outbox.EventType,
	)

	// 2. 校验事件类型
	if outbox.EventType != "workflow.run" {
		if rejectErr := c.reject(delivery, false); rejectErr != nil {
			return fmt.Errorf(
				"unsupported event type: %s; %w",
				outbox.EventType,
				rejectErr,
			)
		}

		return fmt.Errorf("unsupported event type: %s", outbox.EventType)
	}

	// 3. 解析 WorkflowRunPayload
	var payload domain.WorkflowRunPayload

	if err := json.Unmarshal([]byte(outbox.Payload), &payload); err != nil {
		if rejectErr := c.reject(delivery, false); rejectErr != nil {
			return fmt.Errorf(
				"unmarshal workflow payload failed: %v; %w",
				err,
				rejectErr,
			)
		}

		return fmt.Errorf("unmarshal workflow payload failed: %w", err)
	}

	// 4. 校验两层 RunID
	if outbox.RunID == "" || payload.RunID == "" {
		if rejectErr := c.reject(delivery, false); rejectErr != nil {
			return fmt.Errorf(
				"run_id cannot be empty; %w",
				rejectErr,
			)
		}

		return fmt.Errorf("run_id cannot be empty")
	}

	if outbox.RunID != payload.RunID {
		if rejectErr := c.reject(delivery, false); rejectErr != nil {
			return fmt.Errorf(
				"run_id mismatch; %w",
				rejectErr,
			)
		}

		return fmt.Errorf(
			"run_id mismatch: outbox=%s, payload=%s",
			outbox.RunID,
			payload.RunID,
		)
	}

	// 5. 原子领取 Run
	logWithRunID(runID, "attempting to claim run")

	claimed, err := c.runRepo.ClaimPendingRun(runID)
	if err != nil {
		if nackErr := c.nack(delivery, true); nackErr != nil {
			return fmt.Errorf(
				"claim run failed: %v; %w",
				err,
				nackErr,
			)
		}

		return fmt.Errorf("claim run failed: %w", err)
	}

	// 6. 未领取成功：查询 Run 当前状态
	if !claimed {
		run, err := c.runRepo.GetRunByID(runID)
		if err != nil {
			if nackErr := c.nack(delivery, true); nackErr != nil {
				return fmt.Errorf(
					"query run after claim failed: %v; %w",
					err,
					nackErr,
				)
			}

			return fmt.Errorf("query run after claim failed: %w", err)
		}

		switch run.Status {
		case "running", "succeeded", "failed", "cancelled",
			"cancelling", "interrupted":

			logWithRunID(
				runID,
				"claim skipped, current status=%s",
				run.Status,
			)

			return c.ack(delivery)

		case "pending":
			if err := c.nack(delivery, true); err != nil {
				return err
			}

			return fmt.Errorf(
				"run is still pending but claim failed: run_id=%s",
				runID,
			)

		default:
			if err := c.reject(delivery, false); err != nil {
				return err
			}

			return fmt.Errorf(
				"unknown run status: run_id=%s status=%s",
				runID,
				run.Status,
			)
		}
	}

	logWithRunID(runID, "run claimed successfully")

	// 领取成功后记录 Run 开始事件。
	c.appendRunEvent(
		runID,
		"run.started",
		map[string]interface{}{},
	)

	// 7. 创建当前 Run 的子 Context。
	// 父 Context 被 E08 取消时，子 Context 也会被取消。
	// 用户主动取消时，只取消当前 Run 的子 Context。
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	// 注册当前 Run 的取消函数。
	if err := c.cancelManager.Register(runID, runCancel); err != nil {
		logWithRunID(
			runID,
			"register cancellation failed: %v",
			err,
		)

		if nackErr := c.nack(delivery, true); nackErr != nil {
			return fmt.Errorf(
				"register cancellation failed: %v; %w",
				err,
				nackErr,
			)
		}

		return fmt.Errorf("register cancellation failed: %w", err)
	}

	defer c.cancelManager.Unregister(runID)

	// 注册之后重新检查数据库状态，解决取消请求与注册之间的竞态。
	run, err := c.runRepo.GetRunByID(runID)
	if err != nil {
		if nackErr := c.nack(delivery, true); nackErr != nil {
			return fmt.Errorf(
				"query run after cancellation registration failed: %v; %w",
				err,
				nackErr,
			)
		}

		return fmt.Errorf(
			"query run after cancellation registration failed: %w",
			err,
		)
	}

	if run.Status == "cancelling" {
		logWithRunID(
			runID,
			"run was already cancelling after registration, cancelling execution context",
		)
		runCancel()
	}

	// 8. 调用 Workflow Engine
	logWithRunID(runID, "workflow execution started")

	result, executeErr := c.engine.Execute(
		runCtx,
		payload.Workflow,
		payload.RunID,
		payload.ConversationID,
		payload.Input,
	)

	// 9. 检查当前 Run 是否被取消。
	// 注意：这里检查子 Context，而不是只检查父 Context。
	if runCtx.Err() != nil {
		handled, err := c.finishCancellation(delivery, runID)
		if err != nil {
			return err
		}

		if handled {
			return nil
		}

		// 数据库没有 cancelling 状态，但父 Context 已取消，
		// 说明这是 E08 服务关闭，保留原来的不 ACK 行为。
		if ctx.Err() != nil {
			logWithRunID(
				runID,
				"workflow interrupted by shutdown, leaving message unacknowledged",
			)

			return fmt.Errorf(
				"workflow interrupted by shutdown: %w",
				ctx.Err(),
			)
		}

		// 子 Context 被取消，但数据库没有对应的取消请求。
		// 不擅自修改 Run 状态，重新入队以便后续检查。
		if err := c.nack(delivery, true); err != nil {
			return err
		}

		return fmt.Errorf(
			"workflow context cancelled unexpectedly: run_id=%s",
			runID,
		)
	}

	// 10. 工作流执行失败
	if executeErr != nil {
		logWithRunID(
			runID,
			"workflow execution failed: %v",
			executeErr,
		)

		// 10.1 持久化失败状态和错误信息
		if err := c.runRepo.MarkRunFailed(
			runID,
			executeErr.Error(),
		); err != nil {
			if errors.Is(err, repository.ErrRunStateConflict) {
				// 取消请求可能先于失败状态更新成功。
				handled, cancelErr := c.finishCancellation(
					delivery,
					runID,
				)
				if cancelErr != nil {
					return cancelErr
				}
				if handled {
					return nil
				}

				run, queryErr := c.runRepo.GetRunByID(runID)
				if queryErr != nil {
					if nackErr := c.nack(delivery, true); nackErr != nil {
						return fmt.Errorf(
							"state conflict: %v; query run failed: %v; %w",
							err,
							queryErr,
							nackErr,
						)
					}

					return fmt.Errorf(
						"state conflict: %v; query run failed: %w",
						err,
						queryErr,
					)
				}

				switch run.Status {
				case "succeeded", "failed", "cancelled":
					logWithRunID(
						runID,
						"run is already in terminal state %s, acknowledging message",
						run.Status,
					)

					return c.ack(delivery)
				}
			}

			if nackErr := c.nack(delivery, true); nackErr != nil {
				return fmt.Errorf(
					"workflow execution failed: %v; save failure info failed: %v; %w",
					executeErr,
					err,
					nackErr,
				)
			}

			return fmt.Errorf(
				"workflow execution failed: %v; save failure info failed: %w",
				executeErr,
				err,
			)
		}

		logWithRunID(runID, "failure status and error saved to database")

		// 失败状态已经持久化，记录失败事件。
		c.appendRunEvent(
			runID,
			"run.failed",
			map[string]interface{}{
				"error": executeErr.Error(),
			},
		)

		if err := c.ack(delivery); err != nil {
			return err
		}

		logWithRunID(
			runID,
			"failed workflow message acknowledged",
		)

		return nil
	}

	// 11. 工作流执行成功
	logWithRunID(runID, "workflow execution produced a result")

	// 11.1 序列化执行结果
	resultBytes, err := json.Marshal(result)
	if err != nil {
		logWithRunID(
			runID,
			"marshal workflow result failed: %v",
			err,
		)

		saveErr := c.runRepo.MarkRunFailed(
			runID,
			fmt.Sprintf("marshal workflow result failed: %v", err),
		)

		if saveErr != nil {
			if errors.Is(saveErr, repository.ErrRunStateConflict) {
				handled, cancelErr := c.finishCancellation(
					delivery,
					runID,
				)
				if cancelErr != nil {
					return cancelErr
				}
				if handled {
					return nil
				}

				run, queryErr := c.runRepo.GetRunByID(runID)
				if queryErr == nil {
					switch run.Status {
					case "succeeded", "failed", "cancelled":
						return c.ack(delivery)
					}
				}
			}

			if nackErr := c.nack(delivery, true); nackErr != nil {
				return fmt.Errorf(
					"marshal result failed: %v; save failure status failed: %v; %w",
					err,
					saveErr,
					nackErr,
				)
			}

			return fmt.Errorf(
				"marshal result failed: %v; save failure status failed: %w",
				err,
				saveErr,
			)
		}

		logWithRunID(
			runID,
			"marshal failure saved, run status updated to failed",
		)

		// 序列化失败也属于 Run 执行失败。
		c.appendRunEvent(
			runID,
			"run.failed",
			map[string]interface{}{
				"error": fmt.Sprintf(
					"marshal workflow result failed: %v",
					err,
				),
			},
		)

		return c.ack(delivery)
	}

	// 11.2 原子保存执行结果并更新 Run 状态
	if err := c.runRepo.CompleteRun(runID, string(resultBytes)); err != nil {
		if errors.Is(err, repository.ErrRunStateConflict) {
			// 如果取消请求先将状态更新为 cancelling，
			// 则取消流程优先完成。
			handled, cancelErr := c.finishCancellation(
				delivery,
				runID,
			)
			if cancelErr != nil {
				return cancelErr
			}
			if handled {
				return nil
			}

			run, queryErr := c.runRepo.GetRunByID(runID)
			if queryErr != nil {
				if nackErr := c.nack(delivery, true); nackErr != nil {
					return fmt.Errorf(
						"query run after completion conflict failed: %v; %w",
						queryErr,
						nackErr,
					)
				}

				return fmt.Errorf(
					"query run after completion conflict failed: %w",
					queryErr,
				)
			}

			switch run.Status {
			case "succeeded", "failed", "cancelled":
				logWithRunID(
					runID,
					"run already reached terminal state, acknowledging message",
				)

				return c.ack(delivery)
			}
		}

		if nackErr := c.nack(delivery, true); nackErr != nil {
			return fmt.Errorf(
				"complete run failed: %v; %w",
				err,
				nackErr,
			)
		}

		return fmt.Errorf("complete run failed: %w", err)
	}

	logWithRunID(
		runID,
		"workflow result saved and run status updated to succeeded",
	)

	// 成功状态和结果已经持久化，记录完成事件。
	c.appendRunEvent(
		runID,
		"run.completed",
		map[string]interface{}{},
	)

	// 12. 持久化成功后，确认消息
	if err := c.ack(delivery); err != nil {
		return err
	}

	logWithRunID(
		runID,
		"workflow completed successfully and message acknowledged",
	)

	return nil
}
