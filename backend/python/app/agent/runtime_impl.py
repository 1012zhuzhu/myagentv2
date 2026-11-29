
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
from app.infrastructure.conversation_store import ConversationStore


logger = logging.getLogger(__name__)


class LangGraphRuntime:
    def __init__(self, redis_client, retriever, db_path: str):
        self.registry, self.runner = create_tool_system(
            redis_client=redis_client,
            retriever=retriever,
        )

        self.conversation_store = ConversationStore(db_path)
        self.conversation_store.initialize()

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
        conversation_id = request.conversation_id

        stage = "loading_conversation"

        logger.info(
            "Agent runtime execution started "
            "run_id=%s node_id=%s conversation_id=%s",
            run_id,
            node_id,
            conversation_id,
        )

        try:
            # 1. 加载当前会话的历史消息
            history = self.conversation_store.load_messages(
                conversation_id
            )

            # 2. 校验工具权限
            stage = "validating_tools"

            allowed_tools = request.config.allowed_tools

            registered_tools = {
                tool.name for tool in self.tools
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

            # 3. 初始化模型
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

            # 4. 创建 Agent Graph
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

            # 5. 拼接系统提示词、历史消息和本轮用户输入
            user_message = UserMessage(
                content=str(request.input)
            )

            input_messages = [
                SystemMessage(
                    content=request.config.system_prompt
                ),
                *history,
                user_message,
            ]

            # 6. 执行 Agent
            stage = "executing_graph"

            result = await graph.invoke(input_messages)

            # 7. 校验最终回答
            stage = "validating_result"

            result_messages = result["messages"]

            if not result_messages:
                raise ValueError("Agent returned no messages")

            final_message = result_messages[-1]

            if not isinstance(final_message, AssistantMessage):
                raise ValueError(
                    "Agent did not return a final assistant message"
                )

            # 8. 保存本轮对话
            # 不保存 SystemMessage 和此前已经保存的历史消息
            stage = "persisting_conversation"

            generated_messages = result_messages[len(input_messages):]

            messages_to_save = [
                user_message,
                *generated_messages,
            ]

            inserted = self.conversation_store.append_messages(
                conversation_id=conversation_id,
                run_id=run_id,
                messages=messages_to_save,
            )

            logger.info(
                "Conversation persisted "
                "run_id=%s conversation_id=%s "
                "history_count=%d inserted_count=%d",
                run_id,
                conversation_id,
                len(history),
                inserted,
            )

            # 9. 记录 Token 使用量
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
                "run_id=%s node_id=%s conversation_id=%s stage=%s",
                run_id,
                node_id,
                conversation_id,
                stage,
            )
            raise
