
import pytest

from app.infrastructure.conversation_store import ConversationStore
from app.schemas.message import (
    UserMessage,
    AssistantMessage,
    ToolMessage,
)


@pytest.fixture
def conversation_store(tmp_path):
    db_path = tmp_path / "test_agent.db"

    store = ConversationStore(str(db_path))
    store.initialize()

    return store


def test_save_and_load_messages(conversation_store):
    messages = [
        UserMessage(content="我叫张三"),
        AssistantMessage(content="你好，张三！"),
    ]

    inserted = conversation_store.append_messages(
        conversation_id="conversation-1",
        run_id="run-1",
        messages=messages,
    )

    assert inserted == 2

    loaded = conversation_store.load_messages("conversation-1")

    assert len(loaded) == 2
    assert isinstance(loaded[0], UserMessage)
    assert isinstance(loaded[1], AssistantMessage)
    assert loaded[0].content == "我叫张三"
    assert loaded[1].content == "你好，张三！"


def test_conversation_isolation(conversation_store):
    conversation_store.append_messages(
        conversation_id="conversation-1",
        run_id="run-1",
        messages=[
            UserMessage(content="我叫张三"),
        ],
    )

    conversation_store.append_messages(
        conversation_id="conversation-2",
        run_id="run-2",
        messages=[
            UserMessage(content="我叫李四"),
        ],
    )

    conversation_1 = conversation_store.load_messages(
        "conversation-1"
    )

    conversation_2 = conversation_store.load_messages(
        "conversation-2"
    )

    assert len(conversation_1) == 1
    assert len(conversation_2) == 1

    assert conversation_1[0].content == "我叫张三"
    assert conversation_2[0].content == "我叫李四"


def test_messages_survive_store_recreation(tmp_path):
    db_path = tmp_path / "persistent_agent.db"

    first_store = ConversationStore(str(db_path))
    first_store.initialize()

    first_store.append_messages(
        conversation_id="conversation-1",
        run_id="run-1",
        messages=[
            UserMessage(content="我叫张三"),
            AssistantMessage(content="你好，张三！"),
        ],
    )

    # Simulate creating a new Store instance after service restart.
    second_store = ConversationStore(str(db_path))
    second_store.initialize()

    loaded = second_store.load_messages("conversation-1")

    assert len(loaded) == 2
    assert loaded[0].content == "我叫张三"
    assert loaded[1].content == "你好，张三！"


def test_duplicate_run_messages_are_ignored(conversation_store):
    messages = [
        UserMessage(content="我叫张三"),
        AssistantMessage(content="你好，张三！"),
    ]

    first_inserted = conversation_store.append_messages(
        conversation_id="conversation-1",
        run_id="run-1",
        messages=messages,
    )

    second_inserted = conversation_store.append_messages(
        conversation_id="conversation-1",
        run_id="run-1",
        messages=messages,
    )

    loaded = conversation_store.load_messages("conversation-1")

    assert first_inserted == 2
    assert second_inserted == 0
    assert len(loaded) == 2


def test_tool_messages_can_be_persisted(conversation_store):
    messages = [
        UserMessage(content="查询天气"),
        AssistantMessage(
            content=None,
            tool_calls=[
                {
                    "tool_call_id": "call-1",
                    "tool_name": "weather",
                    "args": {"city": "北京"},
                }
            ],
        ),
        ToolMessage(
            tool_call_id="call-1",
            tool_name="weather",
            content="北京晴天，25度",
            success=True,
        ),
        AssistantMessage(content="北京今天晴天，25度。"),
    ]

    inserted = conversation_store.append_messages(
        conversation_id="conversation-1",
        run_id="run-1",
        messages=messages,
    )

    loaded = conversation_store.load_messages("conversation-1")

    assert inserted == 4
    assert len(loaded) == 4

    assert isinstance(loaded[1], AssistantMessage)
    assert loaded[1].tool_calls[0].tool_name == "weather"

    assert isinstance(loaded[2], ToolMessage)
    assert loaded[2].success is True
