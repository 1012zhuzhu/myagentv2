
from types import SimpleNamespace

import pytest

from app.agent.context_builder import ContextBuilder
from app.agent.runtime_impl import LangGraphRuntime
from app.infrastructure.conversation_store import ConversationStore
from app.infrastructure.conversation_summary_store import ConversationSummaryStore
from app.model.base import TextResponse, ToolResponse
from app.schemas.message import AssistantMessage, ToolCall, ToolMessage, UserMessage
from app.schemas.tooldefinition import ToolDefinition


class RecordingModel:
    """可控模型：记录每次收到的消息，模拟跨轮记忆。"""

    def __init__(self):
        self.calls = []

    async def invoke(self, messages, tools):
        self.calls.append(list(messages))

        user_messages = [
            message.content
            for message in messages
            if isinstance(message, UserMessage)
        ]

        if "我叫张三" in user_messages and user_messages[-1] == "我叫什么":
            return TextResponse(content="你叫张三")

        if user_messages[-1] == "我叫什么":
            return TextResponse(content="我还不知道你的名字")

        return TextResponse(content="好的，我记住了")


def create_runtime(db_path, monkeypatch, model):
    """跳过 Redis/RAG 初始化，但初始化 Runtime 执行所需的本地依赖。"""

    import app.agent.runtime_impl as runtime_module

    monkeypatch.setattr(
        runtime_module,
        "MockModel",
        lambda: model,
    )

    # 测试固定使用 full 策略，避免依赖外部环境变量
    monkeypatch.setenv("AGENT_CONTEXT_STRATEGY", "full")

    runtime = LangGraphRuntime.__new__(LangGraphRuntime)

    # 原始对话存储
    runtime.conversation_store = ConversationStore(str(db_path))
    runtime.conversation_store.initialize()

    # 上下文构建器
    runtime.context_builder = ContextBuilder(recent_turns=4)

    # 摘要存储
    runtime.summary_store = ConversationSummaryStore(str(db_path))
    runtime.summary_store.initialize()

    # 工具执行依赖
    runtime.tools = []
    runtime.runner = None

    return runtime

def make_request(conversation_id, run_id, user_input):
    return SimpleNamespace(
        run_id=run_id,
        node_id="llm-1",
        conversation_id=conversation_id,
        input=user_input,
        config=SimpleNamespace(
            system_prompt="你是一个记住对话历史的助手",
            model="mock",
            allowed_tools=[],
        ),
    )


@pytest.mark.asyncio
async def test_runtime_remembers_across_runs_and_isolates_conversations(
    tmp_path,
    monkeypatch,
):
    db_path = tmp_path / "agent.db"
    model = RecordingModel()

    # 第一轮：用户告诉 Agent 自己叫张三
    runtime1 = create_runtime(db_path, monkeypatch, model)

    result1 = await runtime1.execute(
        make_request("conversation-A", "run-001", "我叫张三")
    )

    assert result1["output"]["content"] == "好的，我记住了"

    # 第二轮：创建新的 Runtime 实例，模拟服务重启
    runtime2 = create_runtime(db_path, monkeypatch, model)

    result2 = await runtime2.execute(
        make_request("conversation-A", "run-002", "我叫什么")
    )

    assert result2["output"]["content"] == "你叫张三"

    second_call_messages = model.calls[1]

    assert any(
        isinstance(message, UserMessage)
        and message.content == "我叫张三"
        for message in second_call_messages
    )

    # 新会话不能读取 conversation-A 的历史
    runtime3 = create_runtime(db_path, monkeypatch, model)

    result3 = await runtime3.execute(
        make_request("conversation-B", "run-003", "我叫什么")
    )

    assert result3["output"]["content"] == "我还不知道你的名字"

    third_call_messages = model.calls[2]

    assert not any(
        isinstance(message, UserMessage)
        and message.content == "我叫张三"
        for message in third_call_messages
    )

class ToolCallingModel:
    def __init__(self):
        self.call_count = 0

    async def invoke(self, messages, tools):
        self.call_count += 1

        if self.call_count == 1:
            return ToolResponse(
                tool_calls=[
                    ToolCall(
                        tool_call_id="call-001",
                        tool_name="calculator",
                        args={"expression": "1+1"},
                    )
                ]
            )

        return TextResponse(content="计算结果是 2")


class FakeToolRunner:
    async def execute(self, tool_call, allowed_tools):
        return {
            "success": True,
            "result": 2,
        }


@pytest.mark.asyncio
async def test_runtime_persists_tool_call_history(
    tmp_path,
    monkeypatch,
):
    db_path = tmp_path / "agent.db"
    model = ToolCallingModel()

    runtime = create_runtime(db_path, monkeypatch, model)

    runtime.tools = [
        ToolDefinition(
            name="calculator",
            description="计算器",
            parameters={"type": "object"},
        )
    ]
    runtime.runner = FakeToolRunner()

    result = await runtime.execute(
        make_request("conversation-A", "run-tool-001", "帮我计算 1+1")
    )

    assert result["output"]["content"] == "计算结果是 2"

    history = runtime.conversation_store.load_messages("conversation-A")

    assert len(history) == 4
    assert isinstance(history[0], UserMessage)
    assert isinstance(history[1], AssistantMessage)
    assert history[1].tool_calls is not None
    assert isinstance(history[2], ToolMessage)
    assert history[2].content == "2"
    assert isinstance(history[3], AssistantMessage)
    assert history[3].content == "计算结果是 2"
