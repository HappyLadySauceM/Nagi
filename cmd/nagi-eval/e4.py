"""Project authorized, same-run E4 ledger extracts into acceptance JSONL."""
import argparse
from collections import Counter
from datetime import datetime, timedelta
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from uuid import UUID

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'semantic-metrics'))
from score import recipient_target


def rows(stream, key):
    result = {}
    for line in stream.splitlines():
        row = json.loads(line)
        value = row[key]
        if not isinstance(value, str) or value in result:
            raise ValueError(f'invalid or duplicate {key}')
        result[value] = row
    return result


def alias(secret, namespace, bot, value):
    msg = f'{namespace}\0{bot}\0{value}'.encode()
    return hmac.new(secret, msg, hashlib.sha256).hexdigest()[:32]


def elapsed(start, end):
    delta = datetime.fromisoformat(end) - datetime.fromisoformat(start)
    if delta.total_seconds() < 0:
        raise ValueError('negative ledger duration')
    return delta // timedelta(milliseconds=1)


def project_window(window):
    if (not isinstance(window, dict) or window.get('schema_version') != 'intent-semantic-v3'
            or window.get('outcome') not in ('answered', 'dispatch_unknown')
            or type(window.get('truncated')) is not bool):
        raise ValueError('invalid ledger window')
    trigger, candidates = window.get('trigger_id'), window.get('candidates')
    if (not isinstance(trigger, str) or not re.fullmatch('m[1-9][0-9]*', trigger)
            or not isinstance(candidates, list) or len(candidates) > 3):
        raise ValueError('invalid ledger window topology')
    projected = []
    for candidate in candidates:
        if not isinstance(candidate, dict):
            raise ValueError('invalid ledger window candidate')
        cid, source, reply = (candidate.get(k) for k in ('id', 'source_id', 'reply_id'))
        if (cid not in ('f1', 'f2', 'f3') or any(c['id'] == cid for c in projected)
                or any(not isinstance(m, str) or not re.fullmatch('m[1-9][0-9]*', m) for m in (source, reply))
                or not (len(source), source) < (len(reply), reply) < (len(trigger), trigger)):
            raise ValueError('invalid ledger window candidate')
        projected.append(dict(id=cid, source_id=source, reply_id=reply))
    return dict(schema_version=window['schema_version'], outcome=window['outcome'],
                trigger_id=trigger, truncated=window['truncated'], candidates=projected)


def project(frozen, trace, ledger, secret):
    bot, job = ledger['bot'], ledger['job']
    request = alias(secret, 'logical-request', bot, 'origin:' + str(ledger['origin']))
    if (request != frozen['id'] or alias(secret, 'conversation', bot, ledger['conversation']) != frozen['conversation']
            or trace['id'] != request or trace['source'] != frozen['source'] or trace['split'] != frozen['split']
            or trace['traceId'] != ledger['traceId'] or not re.fullmatch('[0-9a-f]{32}', trace['traceId'])
            or trace['auditRunId'] != ledger['auditRunId'] or trace['decisionRunId'] != ledger['decisionRunId']
            or trace['model'] != ledger['model'] or trace['provider'] != ledger['provider']):
        raise ValueError('request, deployment trace or source identity mismatch')
    if frozen.get('requestEvidence', {}).get('g6', {}).get('requestId') != request:
        raise ValueError('missing frozen arrival binding')
    if (trace['variant'] != 'E4' or trace.get('execution') != 'worker' or not ledger.get('semanticStatus')
            or not ledger.get('decisionClaim') or not isinstance(ledger['outbox'], list)):
        raise ValueError('need a worker trace and persisted V3 decision')
    reserved = {'action','state','deliveredReply','deliveredMs','deliveryLatencyMs','decisionLatencyMs','requestEvidence','target','focusRelation','status',
                'recipient','focusCandidateId','selectedFocusId','issues','conversationId','semanticV3Window','toolAuditRef'}
    if reserved.intersection(trace):
        raise ValueError('trace sidecar supplies a ledger-owned field')
    action = {'reply':'reply', 'silent':'silent', 'defer':'wait'}[ledger['decision']]
    audit = dict(runId=trace['runId'], requestId=request, auditRef=ledger['traceId'], decision=action,
                 state='wait' if action == 'wait' else 'pending', delivery='unknown',
                 observedMs=elapsed(ledger['arrival'], ledger['observedAt']))
    allowed = ('id','source','split','runId','startedAt','revision','dirty','variant','mode','model','provider',
               'destinationSHA256','datasetSHA256','policy','prompt','promptHash','requests','httpStatus',
               'payloadSHA256','inputTokens','outputTokens','costUSD','generationEvidenceIds',
               'observedOutcomes')
    row = {k:trace[k] for k in allowed if k in trace}
    row.update(status=ledger['semanticStatus'], action=action,
               decisionLatencyMs=ledger['decisionMs'], requestEvidence=audit)
    for key in ('target', 'focusRelation'):
        if key in ledger:
            row[key] = ledger[key]
    row['conversationId'] = frozen['conversation']
    if 'semanticV3Window' in ledger:
        row['semanticV3Window'] = project_window(ledger['semanticV3Window'])
    for key in ('focusCandidateId', 'selectedFocusId'):
        value = ledger.get(key)
        if value is not None:
            if value not in ('', 'f1', 'f2', 'f3'):
                raise ValueError(f'invalid ledger slot: {key}')
            row[key] = value
    if 'issues' in ledger:
        issues = ledger['issues']
        if not isinstance(issues, list) or any(not isinstance(issue, str) for issue in issues):
            raise ValueError('invalid ledger issues')
        row['issues'] = issues
    if ledger['decisionCount'] == 1:
        usage = ledger.get('lastUsage') or {}
        facts = {'requests': ledger.get('lastRequests'),
                 'inputTokens': usage.get('InputTokens') if usage.get('InputResponses', 0) else None,
                 'outputTokens': usage.get('OutputTokens') if usage.get('OutputResponses', 0) else None}
        if (row['status'] == 'skipped' and ledger.get('skipReason') and facts['requests'] == 0
                and not ledger.get('unknownRequests')):
            if row.get('httpStatus') is not None or row.get('payloadSHA256') is not None:
                raise ValueError('HTTP evidence conflicts with proven zero dispatch')
            row['skipReason'] = ledger['skipReason']
            facts.update(inputTokens=0, outputTokens=0, costUSD=0)
            if any(usage.get(k, 0) for k in ('InputTokens','OutputTokens','Responses')):
                raise ValueError('model usage conflicts with proven zero dispatch')
        for field, value in facts.items():
            if value is not None:
                if row.get(field, value) != value:
                    raise ValueError('trace and decision snapshot usage conflict')
                row[field] = value
    row['decisionRunRef'] = alias(secret,'decision-run',bot,ledger['decisionRunId'])
    row['auditRunRef'] = alias(secret,'audit-run',bot,ledger['auditRunId'])
    if ledger.get('stateVersion') is not None:
        row['waitStateVersion'] = ledger['stateVersion']
    observed = ledger['outbox']
    settled = ledger['jobState'] in ('done','failed','cancelled') and ledger['waitState'] != 'open'
    same_claim = all(o['claim']==ledger['decisionClaim'] and o['bot']==bot and
                     o['conversation']==ledger['conversation'] and o['run']==f'job-{job}' for o in observed)
    if settled and same_claim:
        if not observed or all(o['status'] in ('failed','cancelled','denied') for o in observed):
            audit.update(state='terminal',delivery='failed' if observed else 'none')
            row['deliveredReply'] = False
        elif action == 'reply' and len(observed) == 1:
            o = observed[0]
            final = o['slot'] == 'final'
            tool_event = o.get('toolAuditEventId')
            tool = (isinstance(tool_event, str)
                    and re.fullmatch('[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}', tool_event)
                    and re.fullmatch('explicit:v1:[0-9a-f]{64}', o['slot'] or ''))
            if ((final or tool) and o['status'] == 'sent' and type(o['platformId']) is int and o['platformId'] != 0
                    and o['targetKind'] in ('group','private') and o['targetId'] > 0):
                ms = elapsed(ledger['arrival'], o['settledAt'])
                if ms > audit['observedMs']:
                    raise ValueError('receipt after observation')
                rid = f"onebot/{o['targetKind']}/{o['targetId']}/{o['platformId']}"
                audit.update(state='terminal',delivery='sent',receiptId=alias(secret,'receipt',bot,rid),deliveredMs=ms)
                row.update(deliveredReply=True,deliveredMs=ms)
                if tool:
                    row['toolAuditRef'] = alias(secret, 'tool-audit-event', bot, tool_event)
                elif frozen.get('inboundCount') == 1:
                    row['deliveryLatencyMs'] = ms
    row['state'] = audit['state']
    recipient = trace.get('recipientObservation')
    if recipient is not None:
        if (not isinstance(recipient, dict) or recipient.get('requestId') != request
                or recipient.get('auditRef') != ledger['traceId'] or recipient.get('runId') != trace['runId']):
            raise ValueError('recipient observation belongs to another request or run')
        alias_value = recipient.get('recipient')
        messages = (frozen.get('input') or {}).get('messages', [])
        role = recipient_target(alias_value, messages, 'Nagi')
        if (role is None or role != row.get('target') or row['status'] not in ('complete', 'partial')
                or 'target' in row.get('issues', [])):
            raise ValueError('invalid or inconsistent observed recipient alias')
        row['recipient'] = alias_value
    review = trace.get('review', {})
    if review:
        if review.get('auditRef') != audit['auditRef'] or review.get('requestId') != request:
            raise ValueError('review belongs to another request')
        for k in ('revoked','humanValid','duplicateReply'):
            if k in review:
                if type(review[k]) != bool:
                    raise ValueError('invalid review boolean')
                audit[k] = review[k]
        for k in ('actualTarget','actualTopic'):
            if k in review:
                if not re.fullmatch('[0-9a-f]{32}',review[k]):
                    raise ValueError('invalid reviewed alias')
                audit[k] = review[k]
        if 'humanValid' in audit:
            row['humanValid'] = audit['humanValid']
    return row


def main():
    p=argparse.ArgumentParser(description=__doc__)
    for k in ('dataset','manifest','traces','ledger','nagi-eval'):
        p.add_argument('--'+k,required=True,type=Path)
    p.add_argument('--reviewed-traces-sha256',required=True,
                   help='digest from independent source-side review of the worker trace and billing extract')
    args=p.parse_args()
    data=args.dataset.read_bytes()
    secret=os.environ.get('NAGI_EVAL_HMAC_KEY','').encode()
    if len(secret)<32:
        raise ValueError('source alias key required')
    subprocess.run([args.nagi_eval.resolve(),'freeze','--check',args.manifest],input=data,check=True)
    trace_data=args.traces.read_bytes()
    if hashlib.sha256(trace_data).hexdigest()!=args.reviewed_traces_sha256:
        raise ValueError('unreviewed trace extract')
    gold=rows(data,'id'); traces=rows(trace_data,'id'); records=rows(args.ledger.read_bytes(),'decisionRunId')
    digest=hashlib.sha256(data).hexdigest(); missing=Counter(); output=[]; used=set(); run_ids=set(); trace_ids=set()
    if traces.keys()-gold.keys():
        raise ValueError('trace item outside frozen cohort')
    run_version = None
    for key,item in gold.items():
        t=traces.get(key)
        if not t:
            missing['trace']+=1; continue
        version = tuple(t.get(k) for k in ('runId','startedAt','revision','dirty','variant','mode','model','provider',
                                            'destinationSHA256','datasetSHA256','policy','prompt','promptHash'))
        if run_version is not None and version != run_version:
            raise ValueError('mixed worker configuration')
        run_version = version
        run_ids.add(UUID(t['runId']))
        if t['datasetSHA256']!=digest or t['traceId'] in trace_ids or t['decisionRunId'] in used:
            raise ValueError('trace bound to another dataset or reused')
        trace_ids.add(t['traceId']);used.add(t['decisionRunId']); ledger=records.get(t['decisionRunId'])
        if not ledger:
            missing['ledger']+=1; continue
        r=project(item,t,ledger,secret);output.append(r)
        for k in ('startedAt','revision','dirty','mode','destinationSHA256','policy','prompt','promptHash',
                  'payloadSHA256','requests','httpStatus','inputTokens','outputTokens','costUSD'):
            if k in ('payloadSHA256', 'httpStatus') and r.get('skipReason') and r['requests'] == 0:
                continue
            if r.get(k) is None: missing[k]+=1
        if r['requestEvidence'].get('revoked') is None: missing['revoked']+=1
        if r.get('deliveredReply') is None: missing['delivery']+=1
        if r.get('deliveredReply') is True:
            for k in ('actualTarget','actualTopic','humanValid','duplicateReply'):
                if r['requestEvidence'].get(k) is None: missing[k]+=1
    if len(run_ids)>1 or records.keys()-used:
        raise ValueError('mixed batch runs or unbound ledger rows')
    receipts = [r['requestEvidence']['receiptId'] for r in output if 'receiptId' in r['requestEvidence']]
    if len(set(receipts)) != len(receipts):
        raise ValueError('receipt assigned to multiple requests')
    for r in output:
        print(json.dumps(r,allow_nan=False))
    print(json.dumps(dict(frozen=len(gold),projected=len(output),missing=missing)),file=sys.stderr)
    return 3 if missing else 0


if __name__=='__main__':
    try: sys.exit(main())
    except (ValueError,KeyError,TypeError,OSError,subprocess.CalledProcessError) as e:
        print('invalid E4 evidence:',type(e).__name__,file=sys.stderr);sys.exit(1)
