import { z } from 'zod'
import { ApiError, apiRequest, type RequestOptions } from '../../lib/api/client'
import { toQueryString } from '../../lib/api/query-string'

export const MCP_CLIENTS = '/api/v1/mcp/clients'
export const MCP_AUDIT = '/api/v1/mcp/audit'
export const MCP_PAGE_LIMIT = 20

export const MCP_PERMISSIONS = {
  synthetic_evaluate: ['合成意图判断', '判断调用方提供的合成消息。'],
  regression: ['批量意图回归', '须同时开启合成意图判断。'],
  generate_reply: ['生成回复', '合成回复预览须同时开启合成意图判断。'],
  message_search: ['聊天消息检索', '将授权发言人的消息摘录返回给外部客户端。需添加真实会话范围并允许读取历史，独立于生成、记忆和评估权限。'],
  real_inbound: ['真实入站消息', '在下方精确授权范围内查看和评估入站消息。'],
  real_history: ['真实会话历史', '允许使用同一授权范围内发言人本人的历史和机器人回执。'],
  real_memory: ['真实会话记忆', '允许使用同一授权范围的记忆，仍需满足现有的主体、会话和模型外发授权。'],
  real_context_reply: ['真实上下文完整回复', '须同时开启真实入站消息和生成回复。'],
} as const

const permissionSchema = z.enum(Object.keys(MCP_PERMISSIONS) as [keyof typeof MCP_PERMISSIONS])
const scopeSchema = z.object({
  bot_id: z.string(),
  kind: z.enum(['group', 'private']),
  target_id: z.string(),
  sender_id: z.string(),
})
const clientSettingsSchema = z.object({
  record_content: z.boolean().default(false),
  name: z.string(),
  permissions: z.array(permissionSchema),
  scopes: z.array(scopeSchema),
})
const clientSchema = clientSettingsSchema.extend({
  id: z.string().regex(/^[1-9]\d*$/),
  version: z.number().int().positive(),
  status: z.enum(['active', 'disabled', 'revoked']),
  token_prefix: z.string(),
  updated_at: z.string(),
})
const issuedSchema = z.object({ client: clientSchema, token: z.string().min(1) })
const conversationSchema = z.object({
  id: z.string(), name: z.string(), client_id: z.string(), client_version: z.number(),
  turns: z.number(), issues: z.number(), requests: z.number(), last_at: z.string(), scope: scopeSchema.optional(),
})
export type McpConversation = z.infer<typeof conversationSchema>

const auditSchema = z.object({
  dialogue: z.object({
    question: z.string(), answer: z.string(), input: z.string().optional(), output: z.string().optional(),
  }).optional(),
  id: z.string(),
  client_id: z.string(),
  client_version: z.number(),
  tool: z.string(),
  scope: scopeSchema.optional(),
  outcome: z.string(),
  started_at: z.string(),
  duration_ms: z.number(),
  usage: z.object({
    requests: z.number(),
    input_tokens: z.number().optional(),
    output_tokens: z.number().optional(),
  }),
})

export type McpScope = z.infer<typeof scopeSchema>
export type ClientSettings = z.infer<typeof clientSettingsSchema>
export type McpClient = z.infer<typeof clientSchema>
export type IssuedClient = z.infer<typeof issuedSchema>

async function request<T>(schema: z.ZodType<T>, path: string, options?: RequestOptions): Promise<T> {
  const value = await apiRequest(path, { ...options, sensitiveResponse: true })
  const result = schema.safeParse(value)
  if (!result.success) {
    throw new ApiError({ kind: 'contract', endpoint: path, message: 'MCP 管理接口返回了无效数据' })
  }
  return result.data
}

export function listMcpClients(afterID: string | undefined, signal: AbortSignal) {
  return request(z.array(clientSchema), MCP_CLIENTS + toQueryString({
    after_id: afterID, limit: MCP_PAGE_LIMIT,
  }), { signal })
}

export function listConversations(clientID: string | undefined, beforeID: string | undefined, signal: AbortSignal) {
  return request(z.array(conversationSchema), '/api/v1/mcp/conversations' + toQueryString({
    client_id: clientID, before_id: beforeID, limit: MCP_PAGE_LIMIT,
  }), { signal })
}

export function listTurns(conversationID: string, beforeID: string | undefined, signal: AbortSignal) {
  return request(z.array(auditSchema), MCP_AUDIT + toQueryString({
    conversation_id: conversationID, before_id: beforeID, limit: MCP_PAGE_LIMIT,
  }), { signal })
}

export function createMcpClient(settings: ClientSettings) {
  return request(issuedSchema, MCP_CLIENTS, { method: 'POST', body: settings })
}

export function editMcpClient(client: McpClient, settings: ClientSettings, enabled?: boolean) {
  return request(clientSchema, `${MCP_CLIENTS}/${client.id}`, {
    method: 'PUT', body: { ...settings, version: client.version, enabled },
  })
}

export function changeMcpClientStatus(client: McpClient, action: 'disable' | 'revoke') {
  return request(clientSchema, `${MCP_CLIENTS}/${client.id}/${action}`, {
    method: 'POST', body: { version: client.version },
  })
}

export function deleteMcpClient(client: McpClient) {
  return request(z.literal(true), MCP_CLIENTS + '/' + client.id, {
    method: 'DELETE', body: { version: client.version },
  })
}

export function rotateMcpClient(client: McpClient) {
  return request(issuedSchema, `${MCP_CLIENTS}/${client.id}/rotate`, {
    method: 'POST', body: { version: client.version },
  })
}

export function scopeLabel(scope: McpScope) {
  return scope.kind === 'private'
    ? `机器人 ${scope.bot_id} · 私聊 ${scope.target_id}`
    : `机器人 ${scope.bot_id} · 群 ${scope.target_id} · 发言人 ${scope.sender_id}`
}

export function mcpWriteError(error: unknown) {
  if (error instanceof ApiError) {
    if (error.status === 403) return 'MCP 管理需要配置管理员令牌。'
    switch (error.kind) {
      case 'conflict': return '当前版本或客户端名称存在冲突。请检查是否重名，或刷新后重新打开操作。'
      case 'invalid': return '后端拒绝了提交。请检查名称、权限和会话授权。'
      case 'unauthorized': return '管理端鉴权失败，请检查管理服务配置。'
      case 'not-found': return '客户端已不可用，列表将自动更新。'
      case 'unavailable': return 'MCP 管理服务暂不可用，请稍后再试。'
    }
  }
  return '未能确认操作结果。列表将自动更新并核对状态后再试。'
}
