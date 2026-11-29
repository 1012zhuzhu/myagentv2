
package api

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"my-agent-v2/backend/go/internal/cancellation"
	"my-agent-v2/backend/go/internal/domain"
	"my-agent-v2/backend/go/internal/repository"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type RunWorkflowRequest struct {
	Flow           FrontendFlow `json:"flow"`
	Input          interface{}  `json:"input"`
	ConversationID string       `json:"conversationId"`
}

type WorkflowHandler struct {
	db            *sql.DB
	runRepo       *repository.RunRepository
	eventRepo     *repository.EventRepository
	cancelManager *cancellation.Manager
}

func NewWorkflowHandler(
	db *sql.DB,
	runRepo *repository.RunRepository,
	eventRepo *repository.EventRepository,
	cancelManager *cancellation.Manager,
) *WorkflowHandler {
	return &WorkflowHandler{
		db:            db,
		runRepo:       runRepo,
		eventRepo:     eventRepo,
		cancelManager: cancelManager,
	}
}


func (h *WorkflowHandler) GetRun(c *gin.Context) {
	runID := c.Param("run_id")

	run, err := h.runRepo.GetRunByID(runID)
	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "run not found",
		})
		return
	}

	if err != nil {
		log.Printf(
			"[run_id=%s] get run failed: %v",
			runID,
			err,
		)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	var result interface{}

	if run.Result != "" {
		if err := json.Unmarshal([]byte(run.Result), &result); err != nil {
			log.Printf(
				"[run_id=%s] parse run result failed: %v",
				runID,
				err,
			)
			c.JSON(http.StatusInternalServerError, gin.H{
				"success": false,
				"message": "failed to parse result",
			})
			return
		}
	}

	// 查询当前 Run 的 Token 用量汇总。
	var tokenUsage domain.TokenUsage

	if h.eventRepo != nil {
		tokenUsage, err = h.eventRepo.GetTokenUsage(runID)
		if err != nil {
			log.Printf(
				"[run_id=%s] get token usage failed: %v",
				runID,
				err,
			)
			c.JSON(http.StatusInternalServerError, gin.H{
				"success": false,
				"message": "failed to get token usage",
			})
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success":     true,
		"run_id":      run.RunID,
		"status":      run.Status,
		"result":      result,
		"error":       run.Error,
		"token_usage": tokenUsage,
	})
}


// CancelRun 请求取消指定 Run。
func (h *WorkflowHandler) CancelRun(c *gin.Context) {
	runID := c.Param("run_id")

	if runID == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "run_id is required",
		})
		return
	}

	// 1. 先持久化取消请求。
	// pending -> cancelled
	// running -> cancelling
	status, err := h.runRepo.RequestRunCancellation(runID)

	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "run not found",
		})
		return
	}

	if err != nil {
		log.Printf(
			"[run_id=%s] request cancellation failed: %v",
			runID,
			err,
		)

		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": "failed to request cancellation",
		})
		return
	}

	// 2. 只有 cancelling 状态才需要通知正在运行的 Consumer。
	if status == "cancelling" {
		if h.cancelManager == nil {
			// 数据库中的取消请求已经持久化。
			// Consumer 注册取消函数后的数据库复查，
			// 以及执行结束时的状态冲突处理，可以兜底完成取消。
			log.Printf(
				"[run_id=%s] WARNING: cancellation manager is nil; cancellation notification skipped",
				runID,
			)
		} else {
			notified := h.cancelManager.Cancel(runID)

			log.Printf(
				"[run_id=%s] cancellation requested manager_notified=%t",
				runID,
				notified,
			)
		}
	}

	// 3. 根据当前状态返回响应。
	// cancelling 表示取消请求已接受，但执行流程可能还没收尾。
	if status == "cancelling" {
		c.JSON(http.StatusAccepted, gin.H{
			"success": true,
			"run_id":  runID,
			"status":  status,
			"message": "cancellation requested",
		})
		return
	}

	// cancelled 或其他终态：当前请求不再需要等待取消处理。
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"run_id":  runID,
		"status":  status,
	})
}

// requestHash 计算一次逻辑请求的内容摘要。
func requestHash(req RunWorkflowRequest) (string, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// returnExistingRun 判断已有 Key 对应的请求是否一致。
func (h *WorkflowHandler) returnExistingRun(
	c *gin.Context,
	key string,
	hash string,
) bool {
	record, err := repository.GetIdempotencyRecord(h.db, key)

	if errors.Is(err, sql.ErrNoRows) {
		return false
	}

	if err != nil {
		log.Printf(
			"idempotency record lookup failed: %v",
			err,
		)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": "failed to query idempotency record",
		})
		return true
	}

	if record.RequestHash != hash {
		log.Printf(
			"[idempotency_key=%s] request hash conflict",
			key,
		)
		c.JSON(http.StatusConflict, gin.H{
			"success": false,
			"message": "idempotency key already used with a different request",
		})
		return true
	}

	run, err := h.runRepo.GetRunByID(record.RunID)
	if err != nil {
		log.Printf(
			"[run_id=%s] idempotency record exists but run lookup failed: %v",
			record.RunID,
			err,
		)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": "idempotency record exists but run lookup failed",
		})
		return true
	}

	log.Printf(
		"[run_id=%s conversation_id=%s] idempotent request reused existing run",
		run.RunID,
		run.ConversationID,
	)

	c.JSON(http.StatusAccepted, gin.H{
		"success":         true,
		"run_id":          run.RunID,
		"conversation_id": run.ConversationID,
		"status":          run.Status,
	})

	return true
}

func (h *WorkflowHandler) Run(c *gin.Context) {
	var req RunWorkflowRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		log.Printf("invalid workflow request body: %v", err)
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "invalid request body",
		})
		return
	}

	if req.ConversationID == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "conversationId is required",
		})
		return
	}

	// 1. 读取并校验 Idempotency-Key
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Idempotency-Key header is required",
		})
		return
	}

	// 2. 计算请求内容摘要
	hash, err := requestHash(req)
	if err != nil {
		log.Printf(
			"[conversation_id=%s] calculate request hash failed: %v",
			req.ConversationID,
			err,
		)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": "failed to calculate request hash",
		})
		return
	}

	// 3. 先检查 Key 是否已经使用
	if h.returnExistingRun(c, key, hash) {
		return
	}

	// 4. 转换工作流
	domainFlow, err := toDomainWorkflow(req.Flow)
	if err != nil {
		log.Printf(
			"[conversation_id=%s] convert workflow failed: %v",
			req.ConversationID,
			err,
		)
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	runID := uuid.NewString()
	now := time.Now().UTC()

	run := domain.Run{
		RunID:          runID,
		ConversationID: req.ConversationID,
		WorkflowID:     domainFlow.ID,
		Status:         "pending",
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	payload := domain.WorkflowRunPayload{
		RunID:          runID,
		ConversationID: req.ConversationID,
		Workflow:       domainFlow,
		Input:          req.Input,
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		log.Printf(
			"[run_id=%s] serialize workflow payload failed: %v",
			runID,
			err,
		)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": "failed to serialize workflow payload",
		})
		return
	}

	outbox := domain.Outbox{
		EventID:   uuid.NewString(),
		RunID:     runID,
		EventType: "workflow.run",
		Payload:   string(payloadBytes),
		Status:    "pending",
		CreatedAt: now,
	}

	idempotency := repository.IdempotencyRecord{
		Key:         key,
		RequestHash: hash,
		RunID:       runID,
		CreatedAt:   now,
	}

	// 5. 在同一个事务中创建 Run、Outbox、幂等记录
	err = repository.CreateRunWithOutbox(
		h.db,
		run,
		outbox,
		idempotency,
	)

	if err != nil {
		log.Printf(
			"[run_id=%s conversation_id=%s] create run transaction failed: %v",
			runID,
			req.ConversationID,
			err,
		)

		if h.returnExistingRun(c, key, hash) {
			return
		}

		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	// 6. 首次创建成功
	log.Printf(
		"[run_id=%s conversation_id=%s] workflow run created status=pending",
		runID,
		req.ConversationID,
	)

	c.JSON(http.StatusAccepted, gin.H{
		"success":         true,
		"run_id":          runID,
		"conversation_id": req.ConversationID,
		"status":          "pending",
	})
}

// buildSSEEventData 构造 SSE 事件数据。
//
// Run 级事件继续发送原始 Payload。
// 节点级事件额外携带 node_id，供前端定位对应节点。
func buildSSEEventData(
	event domain.WorkflowEvent,
) ([]byte, error) {
	if event.NodeID == "" {
		return []byte(event.Payload), nil
	}

	if !json.Valid([]byte(event.Payload)) {
		return nil, fmt.Errorf(
			"invalid event payload: run_id=%s event_seq=%d",
			event.RunID,
			event.EventSeq,
		)
	}

	data := struct {
		NodeID  string          `json:"node_id"`
		Payload json.RawMessage `json:"payload"`
	}{
		NodeID:  event.NodeID,
		Payload: json.RawMessage(event.Payload),
	}

	return json.Marshal(data)
}

func (h *WorkflowHandler) StreamRunEvents(c *gin.Context) {
	runID := c.Param("run_id")

	if runID == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "run_id is required",
		})
		return
	}

	if h.eventRepo == nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": "event repository is unavailable",
		})
		return
	}

	// 1. 先检查 Run 是否存在。
	run, err := h.runRepo.GetRunByID(runID)

	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "run not found",
		})
		return
	}

	if err != nil {
		log.Printf(
			"[run_id=%s] query run before SSE failed: %v",
			runID,
			err,
		)

		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": "failed to query run",
		})
		return
	}

	// 2. 读取断线重连游标。
	lastEventID := c.GetHeader("Last-Event-ID")

	var lastSeq int64

	if lastEventID != "" {
		lastSeq, err = strconv.ParseInt(lastEventID, 10, 64)

		if err != nil || lastSeq < 0 {
			c.JSON(http.StatusBadRequest, gin.H{
				"success": false,
				"message": "invalid Last-Event-ID",
			})
			return
		}
	}

	// 3. 设置 SSE 响应头。
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	c.Status(http.StatusOK)
	c.Writer.Flush()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-c.Request.Context().Done():
			// 客户端断开连接，只结束事件推送。
			// 不取消正在执行的 Workflow。
			log.Printf(
				"[run_id=%s] SSE client disconnected last_event_id=%d",
				runID,
				lastSeq,
			)
			return

		case <-heartbeat.C:
			// SSE 注释帧，保持连接。
			if _, err := c.Writer.WriteString(": ping\n\n"); err != nil {
				return
			}

			c.Writer.Flush()

		case <-ticker.C:
			// 4. 从 SQLite 获取尚未发送的事件。
			events, err := h.eventRepo.ListEvents(
				runID,
				lastSeq,
				100,
			)

			if err != nil {
				log.Printf(
					"[run_id=%s] list workflow events failed: %v",
					runID,
					err,
				)
				return
			}

			// 5. 按 event_seq 顺序推送事件。
			for _, event := range events {
				eventData, err := buildSSEEventData(event)
				if err != nil {
					log.Printf(
						"[run_id=%s] build SSE event data failed: %v",
						runID,
						err,
					)
					return
				}

				if _, err := fmt.Fprintf(
					c.Writer,
					"id: %d\nevent: %s\ndata: %s\n\n",
					event.EventSeq,
					event.EventType,
					eventData,
				); err != nil {
					return
				}

				c.Writer.Flush()

				// 只有写入成功后才推进游标。
				lastSeq = event.EventSeq
			}

			// 当前批次还有事件，下一轮继续读取。
			if len(events) == 100 {
				continue
			}

			// 6. 检查 Run 是否已经进入终态。
			run, err = h.runRepo.GetRunByID(runID)

			if err != nil {
				log.Printf(
					"[run_id=%s] query run during SSE failed: %v",
					runID,
					err,
				)
				return
			}

			switch run.Status {
			case "succeeded", "failed", "cancelled", "interrupted":
				// 终态意味着不会再有新的 Workflow 节点事件。
				// 如果事件表中没有对应的终态事件，
				// 则通过当前 Run 状态通知客户端，避免连接一直等待。
				if len(events) == 0 {
					payload, _ := json.Marshal(gin.H{
						"status":   run.Status,
						"result":   run.Result,
						"error":    run.Error,
						"fallback": true,
					})

					_, _ = fmt.Fprintf(
						c.Writer,
						"event: run.status\ndata: %s\n\n",
						payload,
					)

					c.Writer.Flush()
					return
				}
			}
		}
	}
}
