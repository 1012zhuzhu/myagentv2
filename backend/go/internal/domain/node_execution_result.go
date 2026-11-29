package domain

type NodeExecutionResult struct {
	Output     interface{}
	NextHandle string
	TokenUsage TokenUsage
}