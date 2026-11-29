
import logging
import os

from app.agent.context_builder import ContextBuilder
from app.agent.context_compressor import ContextCompressor
from app.agent.graph import AgentGraph
from app.agent.nodes.model_node import ModelNode
from app.agent.nodes.tool_node import ToolNode

from app.infrastructure.conversation_store import ConversationStore
from app.infrastructure.conversation_summary_store import (
    ConversationSummaryStore,
)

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
    def __init__(self, redis_client, retriever, db_path: str):
        self.registry, self.runner = create_tool_system(
            redis_client=redis_client,
            retriever=retriever,
        )

        # 原始对话消息存储
        self.conversation_store = ConversationStore(db_path)
        self.conversation_store.initialize()

        # 对话摘要存储
        self.summary_store = ConversationSummaryStore(db_path)
        self.summary_store.initialize()

        # 上下文构建器：默认保留最近 4 轮完整对话
        self.context_builder = ContextBuilder(
            recent_turns=4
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
            # 1. 加载当前会话的完整历史
            history = self.conversation_store.load_messages(
                conversation_id
            )

            # 2. 选择上下文策略
            context_strategy = os.getenv(
                "AGENT_CONTEXT_STRATEGY",
                "full",
            ).lower()

            if context_strategy not in ("full", "summary"):
                raise ValueError(
                    f"Unsupported context strategy: {context_strategy}"
                )

            # 默认使用完整历史，保证 A 组行为不变
            history_for_model = history

            context_metrics = {
                "strategy": context_strategy,
                "history_message_count": len(history),
                "context_message_count": len(history),
                "recent_turns": self.context_builder.recent_turns,
                "summary_prompt_tokens": 0,
                "summary_completion_tokens": 0,
                "summary_duration_ms": 0,
                "summary_updated": False,
            }

            # 3. B 组：滚动摘要 + 最近 N 轮完整消息
            if context_strategy == "summary":
                stage = "building_context"

                window = self.context_builder.split(history)

                # 加载当前会话已有摘要
                summary_record = self.summary_store.get_summary(
                    conversation_id
                )

                previous_summary = (
                    summary_record["summary"]
                    if summary_record
                    else None
                )

                covered_count = (
                    summary_record["covered_message_count"]
                    if summary_record
                    else 0
                )

                # 检查是否有尚未纳入摘要的新历史
                if window.covered_message_count > covered_count:
                    new_summary_messages = (
                        window.summary_messages[covered_count:]
                    )

                    stage = "compressing_context"

                    compressor = ContextCompressor(
                        model_name=request.config.model
                    )

                    compression_result = await compressor.compress(
                        previous_summary=previous_summary,
                        new_messages=new_summary_messages,
                    )

                    # 持久化新摘要
                    self.summary_store.save_summary(
                        conversation_id=conversation_id,
                        summary=compression_result.summary,
                        covered_message_count=(
                            window.covered_message_count
                        ),
                        model=request.config.model,
                        prompt_tokens=(
                            compression_result.prompt_tokens
                        ),
                        completion_tokens=(
                            compression_result.completion_tokens
                        ),
                    )

                    previous_summary = compression_result.summary

                    context_metrics.update({
                        "summary_prompt_tokens": (
                            compression_result.prompt_tokens
                        ),
                        "summary_completion_tokens": (
                            compression_result.completion_tokens
                        ),
                        "summary_duration_ms": (
                            compression_result.duration_ms
                        ),
                        "summary_updated": True,
                    })

                # 无论本轮是否生成新摘要，都必须构建压缩上下文
                history_for_model = (
                    self.context_builder.build_messages(
                        summary=previous_summary,
                        recent_messages=window.recent_messages,
                    )
                )

                context_metrics["context_message_count"] = len(
                    history_for_model
                )

            # 4. 校验工具权限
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

            # 5. 初始化模型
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

            # 6. 创建 Agent Graph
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

            # 7. 拼接系统提示词、历史上下文和本轮用户输入
            user_message = UserMessage(
                content=str(request.input)
            )

            input_messages = [
                SystemMessage(
                    content=request.config.system_prompt
                ),
                *history_for_model,
                user_message,
            ]

            # 8. 执行 Agent
            stage = "executing_graph"

            result = await graph.invoke(input_messages)

            # 9. 校验最终回答
            stage = "validating_result"

            result_messages = result["messages"]

            if not result_messages:
                raise ValueError(
                    "Agent returned no messages"
                )

            final_message = result_messages[-1]

            if not isinstance(final_message, AssistantMessage):
                raise ValueError(
                    "Agent did not return a final assistant message"
                )

            # 10. 保存本轮对话
            # 不保存 SystemMessage 和此前已经保存的历史消息
            stage = "persisting_conversation"

            generated_messages = result_messages[
                len(input_messages):
            ]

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

            # 11. 记录 Token 使用量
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

            # 12. 记录上下文压缩指标
            logger.info(
                "Context metrics "
                "run_id=%s conversation_id=%s "
                "strategy=%s history_messages=%d "
                "context_messages=%d summary_updated=%s "
                "summary_prompt_tokens=%d "
                "summary_completion_tokens=%d "
                "summary_duration_ms=%.2f",
                run_id,
                conversation_id,
                context_metrics["strategy"],
                context_metrics["history_message_count"],
                context_metrics["context_message_count"],
                context_metrics["summary_updated"],
                context_metrics["summary_prompt_tokens"],
                context_metrics["summary_completion_tokens"],
                context_metrics["summary_duration_ms"],
            )

            return {
                "output": {
                    "content": final_message.content,
                    "model": model_name,
                },
                "token_usage": usage.model_dump(),
                "context_metrics": context_metrics,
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
