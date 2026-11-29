package domain

type TokenUsage struct {
	Model           string `json:"model"`
	PromptTokens    int64  `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
	ModelCalls      int64  `json:"model_calls"`
	MeasuredCalls   int64  `json:"measured_calls"`
}

// Add 将一次 Agent 执行的 Token 用量累计到当前统计中。
func (u *TokenUsage) Add(other TokenUsage) {
	if other.Model != "" {
		if u.Model == "" {
			u.Model = other.Model
		} else if u.Model != other.Model && u.Model != "multiple" {
			u.Model = "multiple"
		}
	}

	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.TotalTokens += other.TotalTokens
	u.ModelCalls += other.ModelCalls
	u.MeasuredCalls += other.MeasuredCalls
}