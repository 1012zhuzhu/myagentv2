import logging

from app.agent.graph import AgentGraph
from app.agent.nodes.model_node import ModelNode
from app.agent.nodes.tool_node import ToolNode

from app.model.deepseek_model import DeepSeekModel
from app.model.mock_model import MockModel

from app.schemas.message import (
    SystemMessage,
    UserMessage,
    AssistantMessage,
)

from app.schemas.tooldefinition import ToolDefinition

from app.tools.setup import create_tool_system


logger = logging.getLogger(__name__)


class LangGraphRuntime:
    def __init__(self, redis_client, retriever):
        self.registry, self.runner = create_tool_system(
            redis_client=redis_client,
            retriever=retriever,
        )

        self.tools = [
            ToolDefinition(
                name=tool.name,
                description=tool.description,
                parameters=tool.parameters,
            )
            for tool in self.registry.tools.values()
        ]

        logger.info(
            "Agent runtime initialized registered_tools=%d",
            len(self.tools),
        )

    async def execute(self, request):
        run_id = request.run_id
        node_id = request.node_id

        stage = "validating_tools"

        logger.info(
            "Agent runtime execution started run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        try:
            allowed_tools = request.config.allowed_tools

            registered_tools = {
                tool.name
                for tool in self.tools
            }

            unknown_tools = set(allowed_tools) - registered_tools

            if unknown_tools:
                raise ValueError(
                    f"Unknown tools: {sorted(unknown_tools)}"
                )

            available_tools = [
                tool
                for tool in self.tools
                if tool.name in allowed_tools
            ]

            stage = "initializing_model"

            model_name = request.config.model

            if model_name == "mock":
                model = MockModel()

            elif model_name in (
                "deepseek-flash",
                "deepseek-v4-pro",
            ):
                model = DeepSeekModel(model=model_name)

            else:
                raise ValueError(
                    f"Unsupported model: {model_name}"
                )

            stage = "creating_graph"

            model_node = ModelNode(
                model=model,
                tools=available_tools,
            )

            tool_node = ToolNode(
                runner=self.runner,
                allowed_tools=allowed_tools,
            )

            graph = AgentGraph(
                model_node=model_node,
                tool_node=tool_node,
            )

            messages = [
                SystemMessage(
                    content=request.config.system_prompt,
                ),
                UserMessage(
                    content=str(request.input),
                ),
            ]

            stage = "executing_graph"

            result = await graph.invoke(messages)

            stage = "validating_result"

            messages = result["messages"]
            final_message = messages[-1]

            if not isinstance(final_message, AssistantMessage):
                raise ValueError(
                    "Agent did not return a final assistant message"
                )

            usage = model_node.usage

            logger.info(
                "Agent execution completed "
                "run_id=%s node_id=%s model=%s "
                "model_calls=%d measured_calls=%d "
                "prompt_tokens=%d completion_tokens=%d total_tokens=%d",
                run_id,
                node_id,
                model_name,
                usage.model_calls,
                usage.measured_calls,
                usage.prompt_tokens,
                usage.completion_tokens,
                usage.total_tokens,
            )

            return {
                "output": {
                    "content": final_message.content,
                    "model": model_name,
                },
                "token_usage": usage.model_dump(),
            }

        except Exception:
            logger.exception(
                "Agent runtime execution failed "
                "run_id=%s node_id=%s stage=%s",
                run_id,
                node_id,
                stage,
            )
            raise