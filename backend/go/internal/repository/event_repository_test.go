package repository

import (
	"database/sql"
	"encoding/json"
	"testing"

	"my-agent-v2/backend/go/internal/domain"

	_ "modernc.org/sqlite"
)

func setupEventRepository(t *testing.T) *EventRepository {
	t.Helper()

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite database: %v", err)
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	_, err = db.Exec(`
		CREATE TABLE workflow_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id TEXT NOT NULL,
			event_seq INTEGER NOT NULL,
			event_type TEXT NOT NULL,
			node_id TEXT,
			payload TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL
		)
	`)
	if err != nil {
		t.Fatalf("create workflow_events table: %v", err)
	}

	return NewEventRepository(db)
}

func insertTokenUsageEvent(
	t *testing.T,
	repo *EventRepository,
	runID string,
	eventSeq int64,
	usage domain.TokenUsage,
) {
	t.Helper()

	payload, err := json.Marshal(usage)
	if err != nil {
		t.Fatalf("marshal token usage: %v", err)
	}

	_, err = repo.db.Exec(`
		INSERT INTO workflow_events (
			run_id,
			event_seq,
			event_type,
			payload,
			created_at
		) VALUES (?, ?, ?, ?, ?)
	`,
		runID,
		eventSeq,
		"token.usage",
		string(payload),
		"2026-11-29T10:00:00Z",
	)
	if err != nil {
		t.Fatalf("insert token usage event: %v", err)
	}
}

func TestGetTokenUsage(t *testing.T) {
	repo := setupEventRepository(t)

	insertTokenUsageEvent(
		t,
		repo,
		"run-1",
		1,
		domain.TokenUsage{
			Model:            "deepseek-chat",
			PromptTokens:     100,
			CompletionTokens: 50,
			TotalTokens:      150,
			ModelCalls:       1,
			MeasuredCalls:    1,
		},
	)

	insertTokenUsageEvent(
		t,
		repo,
		"run-1",
		2,
		domain.TokenUsage{
			Model:            "deepseek-chat",
			PromptTokens:     200,
			CompletionTokens: 100,
			TotalTokens:      300,
			ModelCalls:       1,
			MeasuredCalls:    1,
		},
	)

	usage, err := repo.GetTokenUsage("run-1")
	if err != nil {
		t.Fatalf("GetTokenUsage returned error: %v", err)
	}

	if usage.Model != "deepseek-chat" {
		t.Errorf("expected model deepseek-chat, got %s", usage.Model)
	}

	if usage.PromptTokens != 300 {
		t.Errorf("expected prompt tokens 300, got %d", usage.PromptTokens)
	}

	if usage.CompletionTokens != 150 {
		t.Errorf("expected completion tokens 150, got %d", usage.CompletionTokens)
	}

	if usage.TotalTokens != 450 {
		t.Errorf("expected total tokens 450, got %d", usage.TotalTokens)
	}

	if usage.ModelCalls != 2 {
		t.Errorf("expected model calls 2, got %d", usage.ModelCalls)
	}

	if usage.MeasuredCalls != 2 {
		t.Errorf("expected measured calls 2, got %d", usage.MeasuredCalls)
	}
}

func TestGetTokenUsageMultipleModels(t *testing.T) {
	repo := setupEventRepository(t)

	insertTokenUsageEvent(
		t,
		repo,
		"run-1",
		1,
		domain.TokenUsage{
			Model:      "deepseek-chat",
			ModelCalls: 1,
		},
	)

	insertTokenUsageEvent(
		t,
		repo,
		"run-1",
		2,
		domain.TokenUsage{
			Model:      "deepseek-reasoner",
			ModelCalls: 1,
		},
	)

	usage, err := repo.GetTokenUsage("run-1")
	if err != nil {
		t.Fatalf("GetTokenUsage returned error: %v", err)
	}

	if usage.Model != "multiple" {
		t.Errorf("expected model multiple, got %s", usage.Model)
	}

	if usage.ModelCalls != 2 {
		t.Errorf("expected model calls 2, got %d", usage.ModelCalls)
	}
}

func TestGetTokenUsageOnlyReturnsSpecifiedRun(t *testing.T) {
	repo := setupEventRepository(t)

	insertTokenUsageEvent(
		t,
		repo,
		"run-1",
		1,
		domain.TokenUsage{
			Model:        "deepseek-chat",
			PromptTokens: 100,
			ModelCalls:   1,
		},
	)

	insertTokenUsageEvent(
		t,
		repo,
		"run-2",
		1,
		domain.TokenUsage{
			Model:        "deepseek-reasoner",
			PromptTokens: 900,
			ModelCalls:   1,
		},
	)

	usage, err := repo.GetTokenUsage("run-1")
	if err != nil {
		t.Fatalf("GetTokenUsage returned error: %v", err)
	}

	if usage.PromptTokens != 100 {
		t.Errorf("expected prompt tokens 100, got %d", usage.PromptTokens)
	}

	if usage.Model != "deepseek-chat" {
		t.Errorf("expected model deepseek-chat, got %s", usage.Model)
	}
}

func TestGetTokenUsageNoEvents(t *testing.T) {
	repo := setupEventRepository(t)

	usage, err := repo.GetTokenUsage("run-1")
	if err != nil {
		t.Fatalf("GetTokenUsage returned error: %v", err)
	}

	if usage != (domain.TokenUsage{}) {
		t.Errorf("expected zero token usage, got %+v", usage)
	}
}

func TestGetTokenUsageIgnoresOtherEventTypes(t *testing.T) {
	repo := setupEventRepository(t)

	_, err := repo.db.Exec(`
		INSERT INTO workflow_events (
			run_id,
			event_seq,
			event_type,
			payload,
			created_at
		) VALUES (?, ?, ?, ?, ?)
	`,
		"run-1",
		1,
		"node.completed",
		`{"prompt_tokens":999,"total_tokens":999}`,
		"2026-11-29T10:00:00Z",
	)
	if err != nil {
		t.Fatalf("insert unrelated event: %v", err)
	}

	usage, err := repo.GetTokenUsage("run-1")
	if err != nil {
		t.Fatalf("GetTokenUsage returned error: %v", err)
	}

	if usage != (domain.TokenUsage{}) {
		t.Errorf("expected zero token usage, got %+v", usage)
	}
}

func TestGetTokenUsageInvalidPayload(t *testing.T) {
	repo := setupEventRepository(t)

	_, err := repo.db.Exec(`
		INSERT INTO workflow_events (
			run_id,
			event_seq,
			event_type,
			payload,
			created_at
		) VALUES (?, ?, ?, ?, ?)
	`,
		"run-1",
		1,
		"token.usage",
		`invalid-json`,
		"2026-11-29T10:00:00Z",
	)
	if err != nil {
		t.Fatalf("insert invalid event: %v", err)
	}

	_, err = repo.GetTokenUsage("run-1")
	if err == nil {
		t.Fatal("expected error for invalid JSON payload, got nil")
	}
}