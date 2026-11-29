package domain

import "testing"

func TestTokenUsageAdd(t *testing.T) {
	usage := TokenUsage{
		Model:            "deepseek-chat",
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
		ModelCalls:       1,
		MeasuredCalls:    1,
	}

	usage.Add(TokenUsage{
		Model:            "deepseek-chat",
		PromptTokens:     200,
		CompletionTokens: 100,
		TotalTokens:      300,
		ModelCalls:       1,
		MeasuredCalls:    1,
	})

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

func TestTokenUsageAddDifferentModels(t *testing.T) {
	usage := TokenUsage{
		Model:      "deepseek-chat",
		ModelCalls: 1,
	}

	usage.Add(TokenUsage{
		Model:      "deepseek-reasoner",
		ModelCalls: 1,
	})

	if usage.Model != "multiple" {
		t.Errorf("expected model multiple, got %s", usage.Model)
	}
}

func TestTokenUsageAddAfterMultipleModels(t *testing.T) {
	usage := TokenUsage{
		Model: "deepseek-chat",
	}

	usage.Add(TokenUsage{
		Model: "deepseek-reasoner",
	})

	usage.Add(TokenUsage{
		Model: "deepseek-chat",
	})

	if usage.Model != "multiple" {
		t.Errorf("expected model to remain multiple, got %s", usage.Model)
	}
}

func TestTokenUsageAddEmptyModel(t *testing.T) {
	usage := TokenUsage{
		Model:        "deepseek-chat",
		PromptTokens: 100,
		ModelCalls:   1,
	}

	usage.Add(TokenUsage{
		PromptTokens: 200,
		ModelCalls:   1,
	})

	if usage.Model != "deepseek-chat" {
		t.Errorf("expected model deepseek-chat, got %s", usage.Model)
	}

	if usage.PromptTokens != 300 {
		t.Errorf("expected prompt tokens 300, got %d", usage.PromptTokens)
	}
}

func TestTokenUsageZeroValue(t *testing.T) {
	var usage TokenUsage

	if usage.Model != "" {
		t.Errorf("expected empty model, got %s", usage.Model)
	}

	if usage.PromptTokens != 0 ||
		usage.CompletionTokens != 0 ||
		usage.TotalTokens != 0 ||
		usage.ModelCalls != 0 ||
		usage.MeasuredCalls != 0 {
		t.Error("expected all token usage fields to be zero")
	}
}