
import { Box, Paper, Typography } from '@mui/material'
import type { FlowNode } from '../../type'
import { Handle, Position } from 'reactflow'
import { memo, useCallback } from 'react'
import { useCanvasStore } from '../../store/useStore'

interface CustomNodeProps {
    id: string
    data: FlowNode['data']
    selected?: boolean
}

function CustomNode({
    id,
    data,
    selected
}: CustomNodeProps) {
    const outputs = data.outputs ?? [
        { name: 'output', label: '输出' }
    ]

    const setEditingNodeId = useCanvasStore(
        state => state.setEditingNodeId
    )

    const executionStatus = useCanvasStore(
        state => state.nodeExecutionStatuses[id]
    )

    const getOutputLeft = (index: number) =>
        `${((index + 1) / (outputs.length + 1)) * 100}%`

    const handleDoubleClick = useCallback(() => {
        setEditingNodeId(id)
    }, [id, setEditingNodeId])

    const executionColor =
        executionStatus === 'running'
            ? '#2563eb'
            : executionStatus === 'completed'
                ? '#16a34a'
                : executionStatus === 'failed'
                    ? '#dc2626'
                    : undefined

    return (
        <Paper
            onDoubleClick={handleDoubleClick}
            sx={{
                p: 1.5,
                minWidth: 100,

                borderColor:
                    executionColor ||
                    data.color ||
                    '#ccc',

                borderWidth:
                    executionStatus
                        ? 2
                        : selected
                            ? 2
                            : 1,

                borderStyle: 'solid',
                borderRadius: 2,
                position: 'relative',

                boxShadow:
                    executionStatus === 'running'
                        ? '0 0 12px rgba(37, 99, 235, 0.35)'
                        : executionStatus === 'completed'
                            ? '0 0 8px rgba(22, 163, 74, 0.2)'
                            : executionStatus === 'failed'
                                ? '0 0 8px rgba(220, 38, 38, 0.25)'
                                : 'none',

                transition:
                    'border-color 0.2s ease, box-shadow 0.2s ease'
            }}
        >
            <Handle
                type="target"
                position={Position.Top}
                id="input"
                style={{
                    background: data.color
                }}
            />

            <Box
                sx={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: 1,
                    mb: 1
                }}
            >
                <Box
                    sx={{
                        width: 24,
                        height: 24,
                        borderRadius: '50%',
                        background: data.color,
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        color: '#fff',
                        fontSize: 12
                    }}
                >
                    {data.icon}
                </Box>

                <Typography variant="subtitle2">
                    {data.label}
                </Typography>
            </Box>

            {Object.entries(data.inputs || {}).map(
                ([key, value]) => (
                    <Typography
                        key={key}
                        variant="caption"
                        color="text.secondary"
                        sx={{
                            display: 'block'
                        }}
                    >
                        {key}: {String(value)?.slice(0, 20)}...
                    </Typography>
                )
            )}

            {outputs.length > 0 && (
                <Box
                    sx={{
                        position: 'relative',
                        height: 20,
                        mt: 1
                    }}
                >
                    {outputs.map((out, index) => (
                        <Typography
                            key={out.name}
                            variant="caption"
                            sx={{
                                position: 'absolute',
                                left: getOutputLeft(index),
                                transform: 'translateX(-50%)',
                                whiteSpace: 'nowrap'
                            }}
                        >
                            {out.label}
                        </Typography>
                    ))}
                </Box>
            )}

            {outputs.map((out, index) => (
                <Handle
                    key={index}
                    type="source"
                    position={Position.Bottom}
                    id={out.name}
                    style={{
                        background: data.color,
                        left: getOutputLeft(index)
                    }}
                />
            ))}
        </Paper>
    )
}

export const CustomNodeComponent = memo(CustomNode)
