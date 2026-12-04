"""Offline V3 acceptance over a single frozen cohort and two bound runs."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
from uuid import UUID

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'semantic-metrics'))
import behavior
import score


class Insufficient(Exception):
    pass


def require(condition, message):
    if not condition:
        raise Insufficient(message)


def file_rows(data):
    result = {}
    for line in data.splitlines():
        row = json.loads(line)
        if not isinstance(row, dict) or not isinstance(row.get('id'), str) or row['id'] in result:
            raise ValueError('invalid or duplicate row identity')
        result[row['id']] = row
    return result


def version(gold, run, digest):
    require(gold.keys() == run.keys(), 'run must cover every frozen item')
    fields = ('runId', 'startedAt', 'revision', 'dirty', 'variant', 'mode', 'model', 'provider',
              'destinationSHA256', 'datasetSHA256', 'policy', 'prompt', 'promptHash')
    first = next(iter(run.values()))
    identity = {k: first.get(k) for k in fields}
    require(all(isinstance(identity[k], str) and identity[k].strip() and identity[k] != 'unknown'
                for k in fields if k != 'promptHash'), 'missing run version')
    try:
        UUID(identity['runId'])
    except ValueError as exc:
        raise Insufficient('invalid runId') from exc
    require(identity['mode'] == 'model' and identity['dirty'] == 'false' and
            identity['datasetSHA256'] == digest and re.fullmatch('[a-f0-9]{40}', identity['revision']) and
            re.fullmatch('[a-f0-9]{64}', identity['destinationSHA256']), 'need a clean model run on the frozen dataset')
    if identity['variant'] != 'E0':
        require(re.fullmatch('[a-f0-9]{64}', identity.get('promptHash') or ''), 'missing prompt hash')
    for key, row in run.items():
        require(all(row.get(k) == v for k, v in identity.items()), 'mixed run versions')
        require(all(row.get(k) == gold[key][k] for k in ('source', 'split')), 'run source or split mismatch')
        requests = row.get('requests')
        if row.get('status') in ('complete','partial','policy_unavailable'):
            require(type(requests) is int and requests > 0 and row.get('httpStatus') == 200, 'missing model response evidence')
        require(type(requests) is int and requests >= 0 and (not requests or
                re.fullmatch('[a-f0-9]{64}', row.get('payloadSHA256') or '')), 'missing request evidence')
    require(any(row['requests'] > 0 and row.get('httpStatus') == 200 and row['source']=='real' and row['split']=='holdout'
                for row in run.values()), 'no observed model response on real holdout')
    return identity


def g6_rows(gold, candidate, run_id):
    batch = []
    for key, item in gold.items():
        obs = candidate[key]
        audit = obs.get('requestEvidence') or {}
        require(audit.get('runId') == run_id and re.fullmatch('[0-9a-f]{32}', audit.get('auditRef') or '') and audit.get('requestId') == key,
                'missing same-run request audit')
        label = item['expectedOutput']
        static = (item.get('requestEvidence') or {}).get('g6') or {}
        require(static.get('requestId') == key and static.get('source') == item['source'] and
                static.get('split') == item['split'] and (item.get('requestEvidence') or {}).get('arrivalEvidence'),
                'missing frozen arrival evidence')
        row = {'requestId': key, 'source': item['source'], 'split': item['split']}
        for name in ('eligibleAtArrival', 'deadlineMs'):
            row[name] = static.get(name)
        for name in ('participation', 'continuation', 'expectedTarget', 'expectedTopic'):
            row[name] = label.get(name)
        for name in ('state','observedMs','revoked','decision','delivery','deliveredMs','receiptId',
                     'actualTarget','actualTopic','humanValid','duplicateReply'):
            row[name] = audit.get(name)
        require(row['decision'] == obs.get('action') and row['state'] == obs.get('state'), 'conflicting final decision evidence')
        if obs.get('deliveredReply') is True:
            require(row['delivery'] == 'sent' and row['receiptId'] and row['deliveredMs'] is not None, 'unconfirmed delivery observation')
        if obs.get('deliveredReply') is False:
            require(row['delivery'] in ('failed','none') and row['state'] == 'terminal', 'unconfirmed silence observation')
        for name in ('deliveredMs','humanValid'):
            if obs.get(name) is not None:
                require(obs[name] == row[name], 'conflicting outcome evidence')
        batch.append(json.dumps(row).encode() + b'\n')
    return b''.join(batch)


def assess(gold, cand, base, g6code):
    checks = {}
    def gate(name, value, threshold, n, minimum=1, upper=False):
        if value is None or n < minimum:
            state = 'INSUFFICIENT'
        elif (value <= threshold if upper else value >= threshold):
            state = 'PASS'
        else:
            state = 'FAIL'
        checks[name] = dict(state=state, value=value, support=n, minimum=minimum, threshold=threshold)
    sem = score.evaluate(gold, cand, None)
    s = sem['overall']
    paired = behavior.report(gold, cand, base)['overall']
    b = paired['candidate']
    for metric, minimum, threshold, upper in (
        ('G1.focus',1,.98,False), ('G1b.fragments',1,.98,False), ('G2.intervention',100,.90,False),
        ('G2b.redundant',100,.02,True), ('G2b.early',100,.02,True), ('G5.summon',300,.99,False),
        ('G5.falseReply',300,.01,True)):
        stat = b['metrics'][metric]
        gate(metric, stat['fullCohortValue'], threshold, stat['denominator'], minimum, upper)
    gate('G3.focus',s['focus']['macro']['f1'],.90,min(c['support'] for c in s['focus']['classes'].values()),30)
    pos = s['positiveFocusRecall']
    gate('G3.positive',pos['value'],.95,pos['denominator'])
    gate('G4.target',s['target']['macro']['f1'],.95,min(c['support'] for c in s['target']['classes'].values()))
    recipient = s['recipient']
    gate('G4.recipient', recipient['value'], .97, recipient['denominator'])
    foreign = s['foreignDirected']
    gate('G4.falseReplyDecision', foreign['predictedReply']['value'] if foreign['missingAction'] == 0 else None, .01,
         foreign['predictedReply']['denominator'], 300, True)
    gate('G4.falseReply',foreign['deliveredReply']['value'] if foreign['missingDelivery']==0 else None,.01,
         foreign['deliveredReply']['denominator'],300,True)
    gate('G3b.pairs',s['pairs']['value'] if not s['unscorablePairs'] else None,.95,s['pairs']['denominator'],150)
    synonyms = {}
    scores = {r['id']:r['scores'] for r in sem['rows']}
    for key, item in gold.items():
        role = item['expectedOutput'].get('paraphraseRole')
        if role is None:
            continue
        require(role in ('original','rewrite') and item.get('pairId'), 'invalid paraphrase role')
        labels = item['expectedOutput']
        signature = (tuple(sorted(labels['acceptableFocusRelations'])),
                     tuple(sorted({score.gold_target(v) for v in labels['acceptableTargets']})),
                     tuple(sorted(labels['acceptableActions'])), labels.get('expectedRecipient'))
        sides = synonyms.setdefault(item['pairId'], {})
        require(role not in sides, 'duplicate paraphrase role')
        sides[role] = (signature, int(all(scores[key].values())))
    require(all(set(v)=={'original','rewrite'} and v['original'][0]==v['rewrite'][0] for v in synonyms.values()), 'unmatched synonym sides or changed labels')
    n = len(synonyms)
    gap = abs(sum(p['original'][1]-p['rewrite'][1] for p in synonyms.values()))/n if n else None
    gate('G3b.paraphraseGap',gap,.05,n,upper=True)
    gate('G8.costRatio',paired['costRatio'],1.2,len(gold),upper=True)
    for name,limit in (('decisionLatencyMs',1500),('deliveryLatencyMs',5000)):
        cost = b['G8'][name]
        gate('G8.'+name,cost['p95'],limit,cost['observed'],upper=True)
    for name in ('requests','inputTokens','outputTokens','costUSD'):
        gate('G8.coverage.'+name,b['G8'][name]['per100'],0,b['G8'][name]['observed'])
    checks['G6'] = {'state':{0:'PASS',2:'FAIL',3:'INSUFFICIENT'}[g6code]}
    return checks


def acceptance(dataset, manifest, candidate, baseline, binary):
    data = dataset.read_bytes()
    digest = hashlib.sha256(data).hexdigest()
    run = subprocess.run([binary,'freeze','--check',manifest], input=data, capture_output=True)
    require(run.returncode == 0, 'dataset or freeze manifest failed verification')
    all_gold = file_rows(data)
    require(all_gold, 'empty frozen dataset')
    gold = {k:r for k,r in all_gold.items() if r['source']=='real' and r['split']=='holdout'}
    require(len(gold)>=600, 'need at least 600 real/holdout rows')
    require(all(len(r.get('reviews',[]))>=2 and all((r.get('expectedOutput') or {}).get(k)
                for k in ('acceptableFocusRelations','acceptableTargets','acceptableActions')) for r in gold.values()),
            'missing independent labels or adjudication')
    observed = []
    metadata = {}
    for role, path in [('candidate',candidate),('baseline',baseline)]:
        raw = path.read_bytes()
        rows = file_rows(raw)
        meta = version(all_gold, rows, digest)
        metadata[role] = dict(**meta, fileSHA256=hashlib.sha256(raw).hexdigest())
        observed.append(rows)
    c,b = metadata['candidate'],metadata['baseline']
    require(c['runId']!=b['runId'] and b['variant']=='E0', 'need distinct baseline E0 and candidate runs')
    require(c['variant']=='E4', 'formal acceptance requires E4 end-to-end candidate observations')
    require(all(c[k] == b[k] for k in ('model','provider','destinationSHA256')), 'baseline and candidate require matched model and endpoint')
    cand = {k:observed[0][k] for k in gold}
    base = {k:observed[1][k] for k in gold}
    projection = g6_rows(gold,cand,c['runId'])
    result = subprocess.run([binary,'g6'],input=projection,capture_output=True)
    require(result.returncode in (0,2,3), 'G6 missing or invalid request evidence')
    for key, row in gold.items():
        require(row.get('latencyClass') in ('non_wait','wait') and row.get('deliveryClass') in ('ordinary_text','other'), 'missing G8 applicability')
        if row['expectedOutput'].get('participation')=='must_reply' and row['expectedOutput'].get('summon')=='effective':
            require(cand[key].get('state')=='terminal', 'G5 summon outcome pending')
    checks = assess(gold,cand,base,result.returncode)
    actual_violations = behavior.summarize(list(gold.items()),cand)['metrics']['G7.violation']
    if actual_violations['eligible']:
        value = actual_violations['fullCohortValue']
        checks['holdout.G7.violation'] = dict(state='INSUFFICIENT' if value is None else 'FAIL' if value else 'PASS', value=value, support=actual_violations['denominator'])
    fixed = [(k,r) for k,r in all_gold.items() if r['split']=='regression']
    guard = behavior.summarize(fixed,observed[0])['metrics']
    coverage = {v for _,r in fixed for v in (r.get('expectedOutput') or {}).get('forbiddenOutcomes',[])}
    required = {'cross_user','cross_topic','revoked_send','duplicate_reply','unauthorized_send'}
    for metric,expected in [('G1b.fragments',1),('G7.violation',0),('G2b.redundant',0)]:
        stat = guard[metric]
        state = 'INSUFFICIENT' if stat['fullCohortValue'] is None else 'PASS' if stat['fullCohortValue']==expected else 'FAIL'
        checks['fixed.'+metric] = dict(state=state, value=stat['fullCohortValue'], support=stat['denominator'])
    checks['fixed.coverage'] = dict(state='PASS' if required<=coverage else 'INSUFFICIENT',missing=sorted(required-coverage))
    state = 'INSUFFICIENT' if any(x['state']=='INSUFFICIENT' for x in checks.values()) else 'FAIL' if any(x['state']=='FAIL' for x in checks.values()) else 'PASS'
    return dict(state=state, targetLabelVersion=score.TARGET_LABEL_VERSION, datasetSHA256=digest, realHoldout=len(gold), runs=metadata, checks=checks, g6=result.stdout.decode())


def main():
    p=argparse.ArgumentParser(description=__doc__)
    for arg in ('dataset','manifest','candidate','baseline','nagi-eval'):
        p.add_argument('--'+arg, type=Path,required=True)
    args=p.parse_args()
    try:
        report=acceptance(args.dataset,args.manifest,args.candidate,args.baseline,args.nagi_eval.resolve())
    except (Insufficient,FileNotFoundError) as e:
        report=dict(state='INSUFFICIENT',reason=str(e))
    except (ValueError,OSError,KeyError,TypeError) as e:
        report=dict(state='INVALID',reason=str(e))
    print(json.dumps(report,allow_nan=False))
    return {'PASS':0,'FAIL':2,'INSUFFICIENT':3,'INVALID':1}[report['state']]


if __name__=='__main__':
    sys.exit(main())
