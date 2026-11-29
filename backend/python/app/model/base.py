from typing import Literal, Union, Protocol

from pydantic import BaseModel, ConfigDict

from app.schemas.message import Message, ToolCall
from app.schemas.tooldefinition import ToolDefinition


class TokenUsage(BaseModel):
    prompt_tokens: int = 0
    completion_tokens: int = 0
    total_tokens: int = 0

    # 实际发起的模型调用次数
    model_calls: int = 0

    # 成功取得 usage 的调用次数
    measured_calls: int = 0


class TextResponse(BaseModel):
    type: Literal["text"] = "text"
    content: str
    usage: TokenUsage | None = None


class ToolResponse(BaseModel):
    type: Literal["tool_calls"] = "tool_calls"
    tool_calls: list[ToolCall]
    usage: TokenUsage | None = None


ModelResponse = Union[TextResponse, ToolResponse]


class Model(Protocol):
    async def invoke(
        self,
        messages: list[Message],
        tools: list[ToolDefinition],
    ) -> ModelResponse:
        ...