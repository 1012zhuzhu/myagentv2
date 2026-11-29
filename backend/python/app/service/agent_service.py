import logging

from app.schemas.agentconfig import (
    AgentExecuteRequest,
    AgentExecuteResponse,
)

from app.agent.runtime import AgentRuntime
from app.model.base import TokenUsage


logger = logging.getLogger(__name__)


class AgentService:
    def __init__(self, runtime: AgentRuntime):
        self.runtime = runtime

    async def execute(
        self,
        request: AgentExecuteRequest,
    ) -> AgentExecuteResponse:

        run_id = request.run_id
        node_id = request.node_id

        logger.info(
            "Agent execution started run_id=%s node_id=%s",
            run_id,
            node_id,
        )

        try:
            runtime_result = await self.runtime.execute(request)

            output = runtime_result["output"]

            token_usage = TokenUsage.model_validate(
                runtime_result.get("token_usage", {})
            )

            logger.info(
                "Agent execution succeeded "
                "run_id=%s node_id=%s total_tokens=%d",
                run_id,
                node_id,
                token_usage.total_tokens,
            )

            return AgentExecuteResponse(
                output=output,
                token_usage=token_usage,
                context_metrics=runtime_result.get("context_metrics", {}),
            )

        except Exception as exc:
            logger.error(
                "Agent execution failed "
                "run_id=%s node_id=%s error=%s",
                run_id,
                node_id,
                exc,
            )
            raise