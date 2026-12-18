import { useQuery } from '@tanstack/react-query'
import { apiRequest } from '../../lib/api/client'
import { asArray, asRecord, readNumber, readString } from '../../lib/api/adapters/guard'
import { FeedbackState } from '../../components/feedback-state'

const endpoint = '/api/v1/agent/outbound'
const labels: Record<string, string> = { prepared:'待发送', sending:'发送中', sent:'已送达', failed:'发送失败', unknown:'结果不明，请人工核对，勿重复发送', cancelled:'已取消', denied:'被拒绝' }

export function OutboundTimeline({ botId, jobId }: { botId: number; jobId: number }) {
  const query = useQuery({
    queryKey: ['agent', 'outbound', botId, jobId],
    queryFn: async ({ signal }) => {
      const raw = asRecord(await apiRequest(`${endpoint}?bot_id=${botId}&job_id=${jobId}`, { signal }), endpoint, 'outbound')
      const summary = asRecord(raw.Summary, endpoint, 'Summary')
      const rows = asArray(raw.Items, endpoint, 'Items').map(value => {
        const row = asRecord(value, endpoint, 'record')
        return { id:readString(row, 'ID', endpoint), sequence:readNumber(row, 'Sequence', endpoint), status:readString(row, 'Status', endpoint), text:readString(row, 'Text', endpoint), receipt:readNumber(row, 'PlatformMessageID', endpoint, 0), error:readString(row, 'ErrorCode', endpoint, '') }
      })
      return { rows, outcome:readString(summary,'Outcome',endpoint), reason:readString(summary,'Reason',endpoint), denied:readNumber(summary,'Denied',endpoint) }
    },
  })
  if (query.isError) return <FeedbackState variant="error" title="读取投递记录失败" error={query.error} onRetry={()=>void query.refetch()} />
  if (query.isLoading) return <p role="status">正在读取投递记录…</p>
  const rows = query.data?.rows ?? []
  const sent = rows.filter(row=>row.status==='sent').length
  const outcomes: Record<string,string> = { restricted:'仅展示获准查看的投递记录', completed:'完整送达', partial:'部分完成', failed:'投递失败', unknown:'存在结果不明的投递', blocked:'已被阻止', no_output:'没有输出', processing:'处理中，投递尚未结束' }
  if (['unavailable', 'restricted'].includes(query.data?.outcome ?? '') && !rows.length) return <p role="status">无法确认此任务是否发送。</p>
  const reasons: Record<string, string> = {
    reply_inputs_pending: '等待补充消息，取消本次草稿',
    reply_draft_invalidated: '草稿依据已失效，已停止发送',
    topic_routing_pending: '等待同群新消息归属',
    topic_version_stale: '话题已更新，旧稿已取消',
    topic_routing_expired: '新消息归属已超时，旧稿已取消',
    topic_routing_unavailable: '无法确认新消息归属，旧稿已取消',
    pending_audio_unrecoverable: '待发送音频不可恢复',
    pending_payload_unrecoverable: '待发送内容不可恢复',
    authorization_revoked: '投递授权已撤销',
    budget_changed: '投递额度已变更',
  }
  const reason = query.data?.reason
  if (query.data?.outcome === 'failed' && rows.length && rows.every(row => row.status === 'cancelled' && row.error === 'reply_inputs_pending' && !row.receipt)) {
    outcomes.failed = '草稿已取消，QQ 实际发送 0 次'
  }
  return <section className="mt-5 space-y-3"><p>{outcomes[query.data?.outcome ?? ''] ?? ''} · 拒绝 {query.data?.denied ?? 0} 次</p>{reason ? <p role="alert">投递说明：{reasons[reason] ?? reason}</p>:null}<h3 className="font-semibold">任务全部批次的 QQ 投递 · {sent}/{rows.length} 条已确认送达</h3>{rows.length===0 ? <p className="text-muted-foreground">本任务没有消息投递记录。</p> : rows.map(row=><article key={row.id} className="rounded-lg border p-3 text-sm"><p>第 {row.sequence} 条 · {labels[row.status] ?? row.status}</p><p className="whitespace-pre-wrap break-words">{row.text}</p>{row.receipt ? <p>平台回执：{row.receipt}</p>:null}{row.error ? <p>原因：{reasons[row.error] ?? row.error}</p>:null}</article>)}</section>
}
