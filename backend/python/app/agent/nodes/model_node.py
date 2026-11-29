from app.agent.state import AgentState
from app.model.base import (
    Model,
    TextResponse,
    ToolResponse,
    TokenUsage,
)
from app.schemas.message import AssistantMessage
from app.schemas.tooldefinition import ToolDefinition


class ModelNode:
    def __init__(
        self,
        model: Model,
        tools: list[ToolDefinition],
    ):
        self.model = model
        self.tools = tools

        self.usage = TokenUsage()

    def _record_usage(self, usage: TokenUsage | None) -> None:
        self.usage.model_calls += 1

        if usage is None:
            return

        self.usage.prompt_tokens += usage.prompt_tokens
        self.usage.completion_tokens += usage.completion_tokens
        self.usage.total_tokens += usage.total_tokens

        if usage.measured_calls > 0:
            self.usage.measured_calls += usage.measured_calls
        else:
            self.usage.measured_calls += 1

    async def execute(self, state: AgentState):
        messages = state["messages"]

        response = await self.model.invoke(
            messages,
            self.tools,
        )

        self._record_usage(response.usage)

        if isinstance(response, TextResponse):
            assistant_message = AssistantMessage(
                content=response.content,
            )

        elif isinstance(response, ToolResponse):
            assistant_message = AssistantMessage(
                tool_calls=response.tool_calls,
            )

        else:
            raise TypeError(
                f"Unsupported model response: {type(response)}"
            )

        return {
            "messages": [assistant_message],
            "token_usage": self.usage.model_dump(),
        }


def create_model_node(
    model: Model,
    tools: list[ToolDefinition],
):
    node = ModelNode(model, tools)

    async def execute(state: AgentState):
        return await node.execute(state)

    return execute