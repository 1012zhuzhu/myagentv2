import asyncio
import logging

from fastapi import APIRouter, HTTPException, Request
from openai import (
    AuthenticationError,
    APIError,
    APITimeoutError,
)

from app.schemas.agentconfig import (
    AgentExecuteRequest,
    AgentExecuteResponse,
)
from app.infrastructure.concurrency_limiter import (
    ConcurrencyLimitExceeded,
    ConcurrencyWaitTimeout,
)

router = APIRouter()
logger = logging.getLogger(__name__)


async def wait_for_disconnect(http_request: Request) -> None:
    """持续监听客户端是否断开连接。"""
    while True:
        if await http_request.is_disconnected():
            return

        await asyncio.sleep(0.1)


@router.post("/internal/v1/agent/execute")
async def execute(
    request: AgentExecuteRequest,
    http_request: Request,
) -> AgentExecuteResponse:

    agent_service = http_request.app.state.agent_service
    concurrency_limiter = (
        http_request.app.state.agent_concurrency_limiter
    )

    run_id = request.run_id
    node_id = request.node_id

    def error_detail(code: str, message: str):
        return {
            "code": code,
            "message": message,
            "run_id": run_id,
            "node_id": node_id,
        }

    # 任务引用先初始化为空，方便 finally 统一清理。
    acquire_task = None
    execution_task = None

    # 只有成功获得名额，才允许释放。
    slot_acquired = False

    disconnect_task = asyncio.create_task(
        wait_for_disconnect(http_request),
        name=f"disconnect-watcher-{run_id}-{node_id}",
    )

    try:
        # 1. 申请 Agent 并发名额。
        acquire_task = asyncio.create_task(
            concurrency_limiter.acquire(),
            name=f"agent-acquire-{run_id}-{node_id}",
        )

        # 等待获得名额，或者等待客户端断开。
        done, _ = await asyncio.wait(
            {acquire_task, disconnect_task},
            return_when=asyncio.FIRST_COMPLETED,
        )

        # 客户端在等待名额期间断开。
        if disconnect_task in done:
            await disconnect_task

            logger.info(
                "Client disconnected while waiting for slot "
                "run_id=%s node_id=%s",
                run_id,
                node_id,
            )

            raise asyncio.CancelledError(
                f"Client disconnected while waiting: "
                f"run_id={run_id}, node_id={node_id}"
            )

        # acquire 成功返回，代表已经占用一个执行名额。
        await acquire_task
        slot_acquired = True

        logger.info(
            "Agent execution started run_id=%s node_id=%s "
            "active_count=%s waiting_count=%s",
            run_id,
            node_id,
            concurrency_limiter.active_count,
            concurrency_limiter.waiting_count,
        )

        # 2. 获得名额后，才真正创建 Agent 执行任务。
        execution_task = asyncio.create_task(
            agent_service.execute(request),
            name=f"agent-execution-{run_id}-{node_id}",
        )

        # 3. 等待 Agent 执行完成，或者客户端断开。
        done, _ = await asyncio.wait(
            {execution_task, disconnect_task},
            return_when=asyncio.FIRST_COMPLETED,
        )

        # Agent 执行先完成，正常返回结果。
        # 如果两个任务同时完成，优先处理 Agent 执行结果。
        if execution_task in done:
            result = await execution_task

            logger.info(
                "Agent execution succeeded run_id=%s node_id=%s",
                run_id,
                node_id,
            )

            return result

        # 客户端断开，取消 Agent 执行。
        await disconnect_task

        logger.info(
            "Client disconnected, cancelling agent execution "
            "run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        execution_task.cancel()

        # 等待 Agent 真正响应取消并退出。
        await asyncio.gather(
            execution_task,
            return_exceptions=True,
        )

        raise asyncio.CancelledError(
            f"Client disconnected: run_id={run_id}, node_id={node_id}"
        )

    except ConcurrencyLimitExceeded:
        logger.warning(
            "Agent waiting queue is full run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        raise HTTPException(
            status_code=503,
            detail=error_detail(
                "AGENT_CAPACITY_EXCEEDED",
                "Agent 执行队列已满，请稍后重试。",
            ),
        )

    except ConcurrencyWaitTimeout:
        logger.warning(
            "Agent waiting slot timed out run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        raise HTTPException(
            status_code=503,
            detail=error_detail(
                "AGENT_QUEUE_TIMEOUT",
                "等待 Agent 执行名额超时，请稍后重试。",
            ),
        )

    except asyncio.CancelledError:
        logger.info(
            "Agent execution cancelled run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        raise

    except AuthenticationError:
        logger.exception(
            "Model authentication failed run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        raise HTTPException(
            status_code=502,
            detail=error_detail(
                "MODEL_AUTH_FAILED",
                "DeepSeek API Key 无效，请检查配置。",
            ),
        )

    except APITimeoutError:
        logger.exception(
            "Model request timed out run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        raise HTTPException(
            status_code=504,
            detail=error_detail(
                "MODEL_TIMEOUT",
                "模型请求超时，请稍后重试。",
            ),
        )

    except APIError:
        logger.exception(
            "Model provider API error run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        raise HTTPException(
            status_code=502,
            detail=error_detail(
                "MODEL_PROVIDER_ERROR",
                "模型服务调用失败，请检查模型服务配置或稍后重试。",
            ),
        )

    except Exception:
        logger.exception(
            "Agent execution failed run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        raise HTTPException(
            status_code=500,
            detail=error_detail(
                "AGENT_EXECUTION_FAILED",
                "Agent 执行过程中发生内部错误。",
            ),
        )

    finally:
        # 4. 清理并发名额申请任务。
        #
        # 特别处理一种竞态：
        # 路由被取消时，acquire 可能恰好已经成功。
        # 因此不能只 cancel，还要检查它最终是否成功获得名额。
        if acquire_task is not None:
            if not acquire_task.done():
                acquire_task.cancel()

            acquire_result = await asyncio.gather(
                acquire_task,
                return_exceptions=True,
            )

            if acquire_result[0] is None:
                slot_acquired = True

        # 5. Agent 必须先真正结束，才能释放执行名额。
        if execution_task is not None:
            if not execution_task.done():
                execution_task.cancel()

            await asyncio.gather(
                execution_task,
                return_exceptions=True,
            )

        # 6. 清理客户端断开监听任务。
        if not disconnect_task.done():
            disconnect_task.cancel()

        await asyncio.gather(
            disconnect_task,
            return_exceptions=True,
        )

        # 7. 最后释放名额，避免 Agent 尚未退出就减少 active_count。
        if slot_acquired:
            await concurrency_limiter.release()

            logger.info(
                "Agent execution slot released "
                "run_id=%s node_id=%s active_count=%s "
                "waiting_count=%s",
                run_id,
                node_id,
                concurrency_limiter.active_count,
                concurrency_limiter.waiting_count,
            )