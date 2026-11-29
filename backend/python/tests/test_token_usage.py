
import pytest

from app.agent.nodes.model_node import create_model_node
from app.model.base import TextResponse, TokenUsage


class FakeModel:
    """用于测试 Token 用量传递的模型。"""

    def __init__(self, response):
        self.response = response
        self.call_count = 0

    async def invoke(self, messages, tools):
        self.call_count += 1
        return self.response


@pytest.mark.asyncio
async def test_model_node_preserves_token_usage():
    """模型返回 usage 时，ModelNode 应保留用量信息。"""

    model = FakeModel(
        TextResponse(
            content="测试回答",
            usage=TokenUsage(
                prompt_tokens=100,
                completion_tokens=50,
                total_tokens=150,
            ),
        )
    )

    node = create_model_node(model, [])

    state = {
        "messages": [],
    }

    result = await node(state)

    assert model.call_count == 1

    assert result["messages"][0].content == "测试回答"

    assert result["token_usage"]["prompt_tokens"] == 100
    assert result["token_usage"]["completion_tokens"] == 50
    assert result["token_usage"]["total_tokens"] == 150

    assert result["token_usage"]["model_calls"] == 1
    assert result["token_usage"]["measured_calls"] == 1


@pytest.mark.asyncio
async def test_model_node_handles_missing_token_usage():
    """模型没有返回 usage 时，不能虚构已计量的 Token 数量。"""

    model = FakeModel(
        TextResponse(
            content="测试回答",
            usage=None,
        )
    )

    node = create_model_node(model, [])

    state = {
        "messages": [],
    }

    result = await node(state)

    assert model.call_count == 1

    assert result["messages"][0].content == "测试回答"

    assert result["token_usage"]["model_calls"] == 1
    assert result["token_usage"]["measured_calls"] == 0

    assert result["token_usage"]["prompt_tokens"] == 0
    assert result["token_usage"]["completion_tokens"] == 0
    assert result["token_usage"]["total_tokens"] == 0
