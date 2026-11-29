import sys
from pathlib import Path

PROJECT_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(PROJECT_ROOT))
from app.infrastructure.conversation_store import ConversationStore
from app.schemas.message import UserMessage, AssistantMessage


EXPERIMENT_ID = "long-context-ab-100-20261129"
DB_PATH = Path("data/agent.db")

CONVERSATION_A = f"{EXPERIMENT_ID}-A"
CONVERSATION_B = f"{EXPERIMENT_ID}-B"

# 每个主题对应 5 个不同讨论角度，共 20 × 5 = 100 轮。
topics = [
    ("整体架构", "Go 负责 HTTP、工作流调度、节点输入输出和运行状态；Python 负责 LangGraph Agent、工具执行和 RAG。"),
    ("Go 服务", "Go 后端使用 Gin，服务端口 8080，负责接收前端工作流请求。"),
    ("Python 服务", "Python 后端使用 FastAPI，Agent 执行接口为 POST /internal/v1/agent/execute。"),
    ("消息队列", "Go 通过 RabbitMQ workflow.exchange 和 workflow.run 路由执行异步工作流。"),
    ("Outbox", "Outbox 保证待发布任务先持久化，再由发布循环投递 RabbitMQ，并使用 Publisher Confirm。"),
    ("运行状态", "SQLite 是 Run 状态的事实来源，Redis 只承担缓存和限流优化。"),
    ("幂等", "Idempotency-Key 相同且请求哈希相同，返回已有 Run；相同 Key 但请求哈希不同，返回 409。"),
    ("限流", "Redis Token Bucket 限流参数为 RPS 10、Burst 20，并有本地 fallback。"),
    ("模型", "Agent 使用 DeepSeek deepseek-flash，模型调用通过 DeepSeekModel 封装。"),
    ("工具", "当前工具包括 calculator、weather 和 knowledge_search，ToolNode max_concurrency 为 2。"),
    ("工具缓存", "工具缓存使用 Redis 和本地 LRU/TTL，支持容量限制和 Redis 故障恢复。"),
    ("RAG", "知识库向量存储使用 LanceDB，表名 knowledge_vectors。"),
    ("Embedding", "Embedding 模型为 sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2。"),
    ("文档切分", "RAG chunk_size 为 80，overlap 为 20，检索 top_k 为 5。"),
    ("上下文", "ConversationStore 按 conversation_id 读取历史消息，ContextBuilder 默认保留最近 4 轮。"),
    ("摘要", "summary 策略将早期历史压缩为摘要 SystemMessage，并保留最近 4 轮原始消息。"),
    ("会话隔离", "conversation_id 用于隔离不同会话的历史消息和摘要。"),
    ("链路日志", "前端、Go 和 Python 通过 run_id、node_id 关联一次工作流执行。"),
    ("异常处理", "Python Agent 执行阶段记录错误 stage，并区分模型认证失败、模型服务错误和超时。"),
    ("持久化", "conversation_messages 保存消息 JSON；conversation_summaries 保存最新摘要、覆盖游标和累计摘要 Token。"),
]

angles = [
    "设计目标和职责边界",
    "实现方式和关键数据结构",
    "异常场景与失败处理",
    "测试方法与验证证据",
    "技术取舍和后续改进边界",
]

store = ConversationStore(str(DB_PATH))
store.initialize()

all_messages = []

for index in range(100):
    topic, facts = topics[index % len(topics)]
    angle = angles[index // len(topics)]

    user_content = (
        f"这是第 {index + 1} 轮项目复盘。"
        f"本轮主题是：{topic}。"
        f"请从「{angle}」角度分析。"
        f"已确认的项目事实：{facts}"
        "请区分已经实现的事实和未来可选改进，不要虚构完成状态。"
    )

    assistant_content = (
        f"第 {index + 1} 轮复盘记录：主题={topic}；"
        f"讨论角度={angle}。"
        f"本轮采用的项目事实：{facts}"
        "结论应以当前实现为准，不能把计划中的功能描述成已经上线。"
    )

    all_messages.extend([
        UserMessage(content=user_content),
        AssistantMessage(content=assistant_content),
    ])

# A、B 两组分别写入相同的 100 轮消息。
for conversation_id, suffix in [
    (CONVERSATION_A, "A"),
    (CONVERSATION_B, "B"),
]:
    for turn in range(100):
        inserted = store.append_messages(
            conversation_id=conversation_id,
            run_id=f"{EXPERIMENT_ID}-seed-{suffix}-{turn + 1:03d}",
            messages=all_messages[turn * 2:turn * 2 + 2],
        )

        if inserted != 2:
            raise RuntimeError(
                f"{suffix} 第 {turn + 1} 轮写入异常：inserted={inserted}"
            )

# 从数据库重新读取，验证真实持久化结果。
history_a = store.load_messages(CONVERSATION_A)
history_b = store.load_messages(CONVERSATION_B)

assert len(history_a) == 200, len(history_a)
assert len(history_b) == 200, len(history_b)

serialized_a = [m.model_dump(mode="json") for m in history_a]
serialized_b = [m.model_dump(mode="json") for m in history_b]

assert serialized_a == serialized_b
assert serialized_a == [
    m.model_dump(mode="json") for m in all_messages
]

print("========== 100-TURN SEED CHECK ==========")
print("Experiment:", EXPERIMENT_ID)
print("Database:", DB_PATH.resolve())
print("A conversation:", CONVERSATION_A)
print("B conversation:", CONVERSATION_B)
print("A messages:", len(history_a))
print("B messages:", len(history_b))
print("A/B identical:", serialized_a == serialized_b)
print("User messages:", sum(isinstance(m, UserMessage) for m in history_a))
print("Assistant messages:", sum(isinstance(m, AssistantMessage) for m in history_a))
print("First user message:", history_a[0].content[:100])
print("Last assistant message:", history_a[-1].content[:100])
print("RESULT: PASS")

