import { FeedbackState } from '../../../components/feedback-state'
import { Skeleton } from '../../../components/ui/skeleton'
import type { IntentRun } from '../../../lib/api/contracts'
import { DecisionConclusion } from './decision-conclusion'
import { DeliveryPanel } from './delivery-panel'
import { FlowCanvas } from './flow-canvas'
import { ReplayControls } from './replay-controls'
import { selectFlow } from './flow-versions'
import { useIntentFlow } from './queries'

/** Complete read-only view of one run: conclusion, flow nodes and delivery. */
export function FlowRunView({
  run,
  recording,
  compact = false,
  showDelivery = true,
  showReplay = true,
}: {
  run?: IntentRun
  recording?: Pick<IntentRun, 'nodes' | 'edges'>
  compact?: boolean
  showDelivery?: boolean
  showReplay?: boolean
}) {
  const flow = useIntentFlow()
  const displayed = recording ?? run
  const flowData = selectFlow(flow.data, displayed)
  if (!flowData) {
    // Only the fetched (v2) definition can still be loading or failing; legacy
    // records render from the stored v1 copy without any request.
    // 只有接口返回的 v2 定义会加载或失败；v1 历史记录用本地副本渲染，不发请求。
    if (flow.isError) {
      return <FeedbackState variant="error" error={flow.error} onRetry={() => void flow.refetch()} />
    }
    return <Skeleton className="h-64 w-full" />
  }
  const showSnapshotStatus = Boolean(!recording && run && run.decisionId > 0)
  return (
    <div className="space-y-4">
      {(run || !recording) && <DecisionConclusion run={run} showSnapshotStatus={showSnapshotStatus} />}
      <FlowCanvas flow={flowData} run={run} recording={recording} compact={compact} showSnapshotStatus={showSnapshotStatus} />
      {showDelivery ? <DeliveryPanel run={run} /> : null}
      {showReplay && run && run.decisionId > 0 ? <ReplayControls decisionId={run.decisionId} /> : null}
    </div>
  )
}
