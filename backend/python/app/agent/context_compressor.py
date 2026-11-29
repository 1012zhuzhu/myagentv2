
import json
import time
from dataclasses import dataclass

from app.model.deepseek_model import DeepSeekModel
from app.model.base import TextResponse
from app.schemas.message import (
    SystemMessage,
    UserMessage,
    Message,
)


@dataclass
class CompressionResult:
    summary: str
    prompt_tokens: int
    completion_tokens: int
    duration_ms: float


class ContextCompressor:
    def __init__(self, model_name: str):
        self.model_name = model_name
        self.model = DeepSeekModel(model=model_name)

    @staticmethod
    def _serialize_messages(messages: list[Message]) -> str:
        return "\n".join(
            json.dumps(
                message.model_dump(mode="json"),
                ensure_ascii=False,
            )
            for message in messages
        )

    async def compress(
        self,
        previous_summary: str | None,
        new_messages: list[Message],
    ) -> CompressionResult:
        if not new_messages:
            return CompressionResult(
                summary=previous_summary or "",
                prompt_tokens=0,
                completion_tokens=0,
                duration_ms=0,
            )

        previous = previous_summary or "暂无历史摘要"

        content = self._serialize_messages(new_messages)

        messages = [
            SystemMessage(
                content=(
                    "你是一个对话历史压缩器。"
                    "你的任务是生成准确、精简、可供后续 Agent 使用的历史摘要。\n"
                    "要求：\n"
                    "1. 保留用户明确提供的身份、事实和偏好。\n"
                    "2. 保留任务进度、已完成事项和未解决问题。\n"
                    "3. 保留重要技术决策、约束和参数。\n"
                    "4. 不得编造原对话中不存在的信息。\n"
                    "5. 区分用户事实与模型推测。\n"
                    "6. 删除重复、无意义的寒暄。\n"
                    "7. 输出完整更新后的摘要，不要输出解释。"
                )
            ),
            UserMessage(
                content=(
                    f"已有摘要：\n{previous}\n\n"
                    f"需要合并的新历史消息：\n{content}\n\n"
                    "请生成更新后的完整摘要。"
                )
            ),
        ]

        start = time.perf_counter()

        response = await self.model.invoke(
            messages=messages,
            tools=[],
        )

        duration_ms = (time.perf_counter() - start) * 1000

        if not isinstance(response, TextResponse):
            raise TypeError("Summary model must return TextResponse")

        usage = response.usage

        return CompressionResult(
            summary=response.content,
            prompt_tokens=usage.prompt_tokens if usage else 0,
            completion_tokens=usage.completion_tokens if usage else 0,
            duration_ms=duration_ms,
        )
