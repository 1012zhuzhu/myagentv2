
from typing import Any

from pydantic import BaseModel, Field

from app.model.base import TokenUsage


class AgentConfig(BaseModel):
    system_prompt: str
    model: str
    allowed_tools: list[str] = Field(default_factory=list)


class AgentExecuteRequest(BaseModel):
    run_id: str
    node_id: str
    conversation_id: str
    input: Any
    config: AgentConfig


class AgentExecuteResponse(BaseModel):
    output: Any
    token_usage: TokenUsage = Field(default_factory=TokenUsage)
    context_metrics: dict[str, Any] = Field(default_factory=dict)