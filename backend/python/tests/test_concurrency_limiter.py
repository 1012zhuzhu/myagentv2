
import asyncio

import pytest

from app.infrastructure.concurrency_limiter import (
    AgentConcurrencyLimiter,
    ConcurrencyLimitExceeded,
    ConcurrencyWaitTimeout,
)


async def wait_for_waiting(limiter, expected):
    for _ in range(100):
        if limiter.waiting_count == expected:
            return
        await asyncio.sleep(0)

    raise AssertionError(
        f"waiting_count did not reach {expected}"
    )


@pytest.mark.asyncio
async def test_max_active_limit():
    limiter = AgentConcurrencyLimiter(
        max_active=2,
        max_waiting=2,
    )

    await limiter.acquire()
    await limiter.acquire()

    assert limiter.active_count == 2

    third = asyncio.create_task(limiter.acquire())
    await wait_for_waiting(limiter, 1)

    assert limiter.active_count == 2

    await limiter.release()
    await third

    assert limiter.active_count == 2
    assert limiter.waiting_count == 0

    await limiter.release()
    await limiter.release()

    assert limiter.active_count == 0


@pytest.mark.asyncio
async def test_cancelled_waiter_is_removed_and_fifo_continues():
    limiter = AgentConcurrencyLimiter(
        max_active=1,
        max_waiting=2,
    )

    # A 占用唯一执行名额。
    await limiter.acquire()

    # B 先排队，C 后排队。
    task_b = asyncio.create_task(limiter.acquire())
    await wait_for_waiting(limiter, 1)

    task_c = asyncio.create_task(limiter.acquire())
    await wait_for_waiting(limiter, 2)

    # 取消队头 B。
    task_b.cancel()

    with pytest.raises(asyncio.CancelledError):
        await task_b

    assert limiter.waiting_count == 1

    # A 释放后，C 应该获得名额。
    await limiter.release()
    await task_c

    assert limiter.active_count == 1
    assert limiter.waiting_count == 0

    await limiter.release()


@pytest.mark.asyncio
async def test_waiting_queue_full():
    limiter = AgentConcurrencyLimiter(
        max_active=1,
        max_waiting=1,
    )

    await limiter.acquire()

    waiting_task = asyncio.create_task(limiter.acquire())
    await wait_for_waiting(limiter, 1)

    with pytest.raises(ConcurrencyLimitExceeded):
        await limiter.acquire()

    waiting_task.cancel()

    with pytest.raises(asyncio.CancelledError):
        await waiting_task

    await limiter.release()

    assert limiter.active_count == 0
    assert limiter.waiting_count == 0


@pytest.mark.asyncio
async def test_waiting_timeout_removes_ticket():
    limiter = AgentConcurrencyLimiter(
        max_active=1,
        max_waiting=1,
        wait_timeout=0.05,
    )

    await limiter.acquire()

    with pytest.raises(ConcurrencyWaitTimeout):
        await limiter.acquire()

    assert limiter.waiting_count == 0
    assert limiter.active_count == 1

    await limiter.release()


@pytest.mark.asyncio
async def test_release_without_acquire_raises():
    limiter = AgentConcurrencyLimiter()

    with pytest.raises(RuntimeError):
        await limiter.release()
