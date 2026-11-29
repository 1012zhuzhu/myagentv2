
import asyncio
from collections import deque


class ConcurrencyLimitExceeded(Exception):
    """Agent 等待队列已满，无法接收新任务。"""


class ConcurrencyWaitTimeout(Exception):
    """等待并发执行名额超时。"""


class AgentConcurrencyLimiter:

    def __init__(
        self,
        max_active: int = 2,
        max_waiting: int = 2,
        wait_timeout: float = 5.0,
    ):
        if max_active < 1:
            raise ValueError("max_active must be >= 1")

        if max_waiting < 0:
            raise ValueError("max_waiting must be >= 0")

        if wait_timeout <= 0:
            raise ValueError("wait_timeout must be > 0")

        self.max_active = max_active
        self.max_waiting = max_waiting
        self.wait_timeout = wait_timeout

        self.active_count = 0
        self._waiters = deque()

        self._condition = asyncio.Condition()

    @property
    def waiting_count(self) -> int:
        return len(self._waiters)

    async def acquire(self) -> None:
        """申请一个 Agent 执行名额。"""

        async with self._condition:
            # 有空闲名额，并且没有其他任务排队，直接进入。
            if (
                self.active_count < self.max_active
                and not self._waiters
            ):
                self.active_count += 1
                return

            # 等待队列已满，立即拒绝。
            if len(self._waiters) >= self.max_waiting:
                raise ConcurrencyLimitExceeded(
                    "agent concurrency limit reached"
                )

            # 为当前任务创建唯一标记，加入 FIFO 队列。
            ticket = object()
            self._waiters.append(ticket)

            try:
                # 只有队列头部的任务可以获得名额。
                await asyncio.wait_for(
                    self._condition.wait_for(
                        lambda: (
                            self._waiters[0] is ticket
                            and self.active_count < self.max_active
                        )
                    ),
                    timeout=self.wait_timeout,
                )

                # 获得名额，原子地从队列移除并增加活动数量。
                self._waiters.popleft()
                self.active_count += 1

                # 如果还有空闲名额，唤醒下一个等待任务。
                self._condition.notify_all()

            except asyncio.TimeoutError as exc:
                self._waiters.remove(ticket)
                self._condition.notify_all()

                raise ConcurrencyWaitTimeout(
                    "waiting for agent execution slot timed out"
                ) from exc

            except BaseException:
                # 任务取消等情况，也必须清理等待队列。
                if ticket in self._waiters:
                    self._waiters.remove(ticket)

                self._condition.notify_all()
                raise

    async def release(self) -> None:
        """释放一个 Agent 执行名额。"""

        async with self._condition:
            if self.active_count <= 0:
                raise RuntimeError(
                    "agent concurrency slot released unexpectedly"
                )

            self.active_count -= 1

            # 唤醒等待任务，由队列头部的任务优先获得名额。
            self._condition.notify_all()
