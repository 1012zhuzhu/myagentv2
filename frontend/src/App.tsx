
import { useRef, useState } from "react"
import {
    Alert,
    Box,
    Button,
    CircularProgress,
    CssBaseline,
    Stack,
    TextField,
    ThemeProvider,
    createTheme
} from "@mui/material"

import Canvas from "./components/Canvas"
import NodeEditor from "./components/NodeEditor"
import NodePalette from "./components/NodePalette"
import { useCanvasStore } from "./store/useStore"

type WorkflowApiResponse =
    | {
        success: true
        run_id: string
        conversation_id: string
        status: string
    }
    | {
        success: false
        message: string
    }

interface TokenUsageResponse {
    model?: string
    prompt_tokens?: number
    completion_tokens?: number
    total_tokens?: number
    model_calls?: number
    measured_calls?: number
}

interface RunStatusResponse {
    success: boolean
    run_id: string
    status: string
    result?: {
        content?: string
        model?: string
    } | null
    error?: string
    message?: string
    token_usage?: TokenUsageResponse | null
}

interface CancelRunResponse {
    success: boolean
    run_id: string
    status: string
    message?: string
}

interface NodeEventData {
    node_id?: string
    payload?: {
        node_id?: string
        [key: string]: unknown
    }
}

const API_BASE_URL =
    import.meta.env.VITE_API_BASE_URL ?? "http://localhost:8080"

// 查询 Run 最终状态和执行结果
async function fetchRunResult(
    runId: string
): Promise<RunStatusResponse> {
    const response = await fetch(
        `${API_BASE_URL}/api/workflow/run/${encodeURIComponent(runId)}`
    )

    const data =
        (await response.json()) as RunStatusResponse

    if (!response.ok || !data.success) {
        throw new Error(
            data.message ?? "查询工作流状态失败"
        )
    }

    return data
}

// 解析 SSE 节点事件中的 node_id
function parseNodeEvent(
    event: MessageEvent
): NodeEventData {
    try {
        return JSON.parse(event.data) as NodeEventData
    } catch (error) {
        console.error("Failed to parse node event:", error)
        return {}
    }
}

function getNodeID(data: NodeEventData): string | undefined {
    return data.node_id ?? data.payload?.node_id
}

// SSE 监听 Workflow 事件，直到 Run 进入终态
function waitForRunResult(
    runId: string
): Promise<RunStatusResponse> {
    return new Promise((resolve, reject) => {
        const eventSource = new EventSource(
            `${API_BASE_URL}/api/workflow/run/${encodeURIComponent(runId)}/events`
        )

        let settled = false

        const timeout = window.setTimeout(() => {
            finish(
                new Error("工作流执行超时，请检查后端日志")
            )
        }, 120000)

        const cleanup = () => {
            window.clearTimeout(timeout)
            eventSource.close()
        }

        const finish = (
            error?: Error,
            result?: RunStatusResponse
        ) => {
            if (settled) return

            settled = true
            cleanup()

            if (error) {
                reject(error)
            } else if (result) {
                resolve(result)
            }
        }

        const handleTerminalEvent = async (
            eventType: string
        ) => {
            if (settled) return

            try {
                console.log(
                    "Workflow terminal event:",
                    eventType
                )

                const result = await fetchRunResult(runId)

                if (result.status === "failed") {
                    finish(
                        new Error(
                            result.error || "工作流执行失败"
                        )
                    )
                    return
                }

                if (result.status === "interrupted") {
                    finish(
                        new Error("工作流执行被中断")
                    )
                    return
                }

                if (
                    result.status === "succeeded" ||
                    result.status === "cancelled"
                ) {
                    finish(undefined, result)
                    return
                }

                console.warn(
                    "Received terminal event but Run is not terminal:",
                    result.status
                )
            } catch (error) {
                finish(
                    error instanceof Error
                        ? error
                        : new Error("获取工作流结果失败")
                )
            }
        }

        eventSource.onopen = () => {
            console.log("SSE connected:", runId)
        }

        eventSource.addEventListener(
            "run.started",
            (event) => {
                console.log(
                    "Run started:",
                    (event as MessageEvent).data
                )
            }
        )

        eventSource.addEventListener(
            "run.completed",
            () => {
                void handleTerminalEvent("run.completed")
            }
        )

        eventSource.addEventListener(
            "run.failed",
            () => {
                void handleTerminalEvent("run.failed")
            }
        )

        // 节点开始执行
        eventSource.addEventListener(
            "node.started",
            (event) => {
                const data = parseNodeEvent(
                    event as MessageEvent
                )

                const nodeId = getNodeID(data)

                if (!nodeId) {
                    console.warn(
                        "node.started event has no node_id:",
                        data
                    )
                    return
                }

                useCanvasStore
                    .getState()
                    .setNodeExecutionStatus(
                        nodeId,
                        "running"
                    )
            }
        )

        // 节点执行完成
        eventSource.addEventListener(
            "node.completed",
            (event) => {
                const data = parseNodeEvent(
                    event as MessageEvent
                )

                const nodeId = getNodeID(data)

                if (!nodeId) {
                    console.warn(
                        "node.completed event has no node_id:",
                        data
                    )
                    return
                }

                useCanvasStore
                    .getState()
                    .setNodeExecutionStatus(
                        nodeId,
                        "completed"
                    )
            }
        )

        // 节点执行失败
        eventSource.addEventListener(
            "node.failed",
            (event) => {
                const data = parseNodeEvent(
                    event as MessageEvent
                )

                const nodeId = getNodeID(data)

                if (!nodeId) {
                    console.warn(
                        "node.failed event has no node_id:",
                        data
                    )
                    return
                }

                useCanvasStore
                    .getState()
                    .setNodeExecutionStatus(
                        nodeId,
                        "failed"
                    )
            }
        )

        // 后端终态兜底通知
        eventSource.addEventListener(
            "run.status",
            () => {
                void handleTerminalEvent("run.status")
            }
        )

        eventSource.onerror = (event) => {
            // 不立即关闭连接。
            // EventSource 会自动重连，并使用 Last-Event-ID 恢复事件。
            console.warn(
                "SSE connection interrupted, waiting for automatic reconnect:",
                event
            )
        }
    })
}

function App() {
    const {
        isDarkMode,
        saveFlow,
        clearNodeExecutionStatuses
    } = useCanvasStore()

    const [workflowInput, setWorkflowInput] =
        useState("你好")

    const [conversationId, setConversationId] =
        useState(() => crypto.randomUUID())

    const [isRunning, setIsRunning] = useState(false)

    const [activeRunId, setActiveRunId] =
        useState<string | null>(null)

    const [isCancelling, setIsCancelling] =
        useState(false)

    const idempotencyKeyRef =
        useRef<string | null>(null)

    const [runMessage, setRunMessage] = useState<{
        type: "success" | "error"
        content: string
    } | null>(null)

    const [runTokenUsage, setRunTokenUsage] =
        useState<TokenUsageResponse | null>(null)

    const handleRun = async () => {
        // 清除上一次 Run 的节点高亮状态
        clearNodeExecutionStatuses()

        setIsRunning(true)
        setIsCancelling(false)
        setActiveRunId(null)
        setRunMessage(null)
        setRunTokenUsage(null)

        try {
            const savedFlow = saveFlow()

            if (!idempotencyKeyRef.current) {
                idempotencyKeyRef.current =
                    crypto.randomUUID()
            }

            const idempotencyKey =
                idempotencyKeyRef.current

            const response = await fetch(
                `${API_BASE_URL}/api/workflow/run`,
                {
                    method: "POST",
                    headers: {
                        "Content-Type": "application/json",
                        "Idempotency-Key": idempotencyKey
                    },
                    body: JSON.stringify({
                        flow: savedFlow,
                        input: workflowInput,
                        conversationId
                    })
                }
            )

            const data =
                (await response.json()) as WorkflowApiResponse

            if (!response.ok || !data.success) {
                if (
                    response.status >= 400 &&
                    response.status < 500
                ) {
                    idempotencyKeyRef.current = null
                }

                throw new Error(
                    data.success
                        ? "工作流提交失败"
                        : data.message
                )
            }

            if (!data.run_id) {
                throw new Error(
                    "Go 后端响应缺少 run_id"
                )
            }

            idempotencyKeyRef.current = null

            setActiveRunId(data.run_id)

            console.log("Workflow Submitted:", data)

            setRunMessage({
                type: "success",
                content:
                    `工作流提交成功，正在等待执行...\nRun ID: ${data.run_id}`
            })

            const result =
                await waitForRunResult(data.run_id)

            // Run 终态查询接口返回整个工作流累计的 Token 用量。
            setRunTokenUsage(result.token_usage ?? null)

            if (result.status === "cancelled") {
                setRunMessage({
                    type: "success",
                    content:
                        `工作流已取消\nRun ID: ${data.run_id}`
                })

                return
            }

            setRunMessage({
                type: "success",
                content:
                    `${result.result?.content ?? "模型没有返回文本"}\n\n模型: ${
                        result.result?.model ?? "未知"
                    }`
            })

            console.log("Workflow Result:", result)
        } catch (error) {
            const message =
                error instanceof Error
                    ? error.message
                    : "Workflow execution failed"

            setRunMessage({
                type: "error",
                content: message
            })

            console.error("Workflow Error:", error)
        } finally {
            setIsRunning(false)
            setIsCancelling(false)
            setActiveRunId(null)
        }
    }

    // 主动取消当前 Run
    const handleCancel = async () => {
        if (!activeRunId || isCancelling) {
            return
        }

        const runId = activeRunId

        setIsCancelling(true)

        setRunMessage({
            type: "success",
            content:
                `正在请求取消工作流...\nRun ID: ${runId}`
        })

        try {
            const response = await fetch(
                `${API_BASE_URL}/api/workflow/run/${encodeURIComponent(runId)}/cancel`,
                {
                    method: "POST"
                }
            )

            const data =
                (await response.json()) as CancelRunResponse

            if (!response.ok || !data.success) {
                throw new Error(
                    data.message ?? "取消工作流请求失败"
                )
            }

            console.log(
                "Workflow cancellation requested:",
                data
            )

            setRunMessage({
                type: "success",
                content:
                    `取消请求已提交，正在等待执行结束...\nRun ID: ${runId}\n当前状态: ${data.status}`
            })

            // SSE 继续监听，直到后端报告终态
        } catch (error) {
            const message =
                error instanceof Error
                    ? error.message
                    : "取消工作流失败"

            setIsCancelling(false)

            setRunMessage({
                type: "error",
                content: message
            })

            console.error(
                "Workflow Cancellation Error:",
                error
            )
        }
    }

    const handleNewConversation = () => {
        setConversationId(crypto.randomUUID())

        idempotencyKeyRef.current = null

        setRunMessage(null)
        setRunTokenUsage(null)
    }

    const theme = createTheme({
        palette: {
            mode: isDarkMode ? "dark" : "light"
        }
    })

    return (
        <ThemeProvider theme={theme}>
            <CssBaseline />

            <div
                style={{
                    display: "flex",
                    height: "100vh"
                }}
            >
                <NodePalette />

                <div
                    style={{
                        flex: 1,
                        position: "relative"
                    }}
                >
                    <Box
                        sx={{
                            position: "absolute",
                            top: 20,
                            right: 20,
                            zIndex: 10,
                            width: 340
                        }}
                    >
                        <Stack spacing={1}>
                            <TextField
                                size="small"
                                label="工作流输入"
                                value={workflowInput}
                                onChange={(event) =>
                                    setWorkflowInput(
                                        event.target.value
                                    )
                                }
                                disabled={isRunning}
                            />

                            <Button
                                variant="contained"
                                onClick={handleRun}
                                disabled={isRunning}
                                startIcon={
                                    isRunning ? (
                                        <CircularProgress
                                            size={16}
                                            color="inherit"
                                        />
                                    ) : null
                                }
                            >
                                {isRunning
                                    ? "运行中..."
                                    : "Run Workflow"}
                            </Button>

                            {isRunning && activeRunId && (
                                <Button
                                    variant="contained"
                                    color="error"
                                    onClick={handleCancel}
                                    disabled={isCancelling}
                                >
                                    {isCancelling
                                        ? "正在取消..."
                                        : "取消执行"}
                                </Button>
                            )}

                            <Button
                                variant="outlined"
                                onClick={handleNewConversation}
                                disabled={isRunning}
                            >
                                新建会话
                            </Button>

                            {runMessage && (
                                <Alert
                                    severity={runMessage.type}
                                    sx={{
                                        maxHeight: 300,
                                        overflow: "auto",
                                        whiteSpace: "pre-wrap",
                                        wordBreak: "break-word"
                                    }}
                                >
                                    {runMessage.content}
                                </Alert>
                            )}

                            {runTokenUsage && (
                                <Alert
                                    severity="info"
                                    icon={false}
                                    sx={{ alignItems: "flex-start" }}
                                >
                                    <Stack spacing={1} sx={{ width: "100%" }}>
                                        <Box sx={{ fontWeight: 700 }}>
                                            Token 消耗统计
                                        </Box>
                                        <Box
                                            sx={{
                                                display: "grid",
                                                gridTemplateColumns: "1fr 1fr",
                                                gap: 1
                                            }}
                                        >
                                            <Box>
                                                <Box sx={{ fontSize: 12, opacity: 0.7 }}>
                                                    Prompt Tokens
                                                </Box>
                                                <Box sx={{ fontWeight: 600, fontVariantNumeric: "tabular-nums" }}>
                                                    {(runTokenUsage.prompt_tokens ?? 0).toLocaleString()}
                                                </Box>
                                            </Box>
                                            <Box>
                                                <Box sx={{ fontSize: 12, opacity: 0.7 }}>
                                                    Completion Tokens
                                                </Box>
                                                <Box sx={{ fontWeight: 600, fontVariantNumeric: "tabular-nums" }}>
                                                    {(runTokenUsage.completion_tokens ?? 0).toLocaleString()}
                                                </Box>
                                            </Box>
                                            <Box>
                                                <Box sx={{ fontSize: 12, opacity: 0.7 }}>
                                                    Total Tokens
                                                </Box>
                                                <Box sx={{ fontWeight: 700, fontVariantNumeric: "tabular-nums" }}>
                                                    {(runTokenUsage.total_tokens ?? 0).toLocaleString()}
                                                </Box>
                                            </Box>
                                            <Box>
                                                <Box sx={{ fontSize: 12, opacity: 0.7 }}>
                                                    Model Calls
                                                </Box>
                                                <Box sx={{ fontWeight: 600, fontVariantNumeric: "tabular-nums" }}>
                                                    {(runTokenUsage.model_calls ?? 0).toLocaleString()}
                                                </Box>
                                            </Box>
                                        </Box>
                                        <Box sx={{ fontSize: 12, opacity: 0.75 }}>
                                            模型：{runTokenUsage.model || "未知"}
                                            {" · "}
                                            有用量记录的调用：{(runTokenUsage.measured_calls ?? 0).toLocaleString()}
                                        </Box>
                                    </Stack>
                                </Alert>
                            )}
                        </Stack>
                    </Box>

                    <Canvas />
                    <NodeEditor />
                </div>
            </div>
        </ThemeProvider>
    )
}

export default App
