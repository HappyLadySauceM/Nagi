import argparse
from collections import defaultdict
import json
import math
from pathlib import Path
import sys

from cluster_bootstrap import paired_rate_delta
from score import load, rate


METRICS = ('G1.focus', 'G1b.fragments', 'G2.intervention', 'G2b.redundant', 'G2b.early',
           'G5.summon', 'G5.falseReply', 'G7.violation')


def number(obj, key, integer=False):
    value = obj.get(key)
    if value is not None and (type(value) not in (int, float) or not math.isfinite(value) or value < 0
                              or (integer and type(value) is not int)):
        raise ValueError(f'invalid {key}')
    return value


def strings(obj, key):
    values = obj.get(key)
    if values is not None and (not isinstance(values, list) or
                               any(not isinstance(v, str) or not v for v in values)):
        raise ValueError(f'invalid {key}')
    return values


def check(row, evidence):
    gold = row.get('expectedOutput', {})
    if not isinstance(gold, dict):
        raise ValueError('invalid expectedOutput')
    scores = {}
    action = evidence.get('action')
    decision = action == 'reply' if action in ('reply','silent') else None
    if action == 'wait' and evidence.get('state') == 'terminal':
        decision = False
    sent = evidence.get('deliveredReply')
    if sent is not None and type(sent) is not bool:
        raise ValueError('invalid deliveredReply')
    when = number(evidence, 'deliveredMs')
    if when is not None and sent is not True:
        raise ValueError('deliveredMs requires confirmed delivery')
    if 'expectedFocusId' in gold:
        expected = gold['expectedFocusId']
        if not isinstance(expected, str) or not expected:
            raise ValueError('invalid expectedFocusId')
        selected = evidence.get('selectedFocusId')
        scores['G1.focus'] = selected == expected if selected is not None else None
    fragments = strings(gold, 'requiredFragmentIds')
    if fragments:
        observed = strings(evidence, 'generationEvidenceIds')
        scores['G1b.fragments'] = set(fragments) <= set(observed) if observed is not None else None
    window = gold.get('observeWindowMs')
    if window is not None:
        if not isinstance(window, list) or len(window) != 2 or any(type(x) is not int or x < 0 for x in window) or window[1] < window[0]:
            raise ValueError('invalid observeWindowMs')
        scores['G2b.early'] = when < window[0] if when is not None else (False if sent is False else None)
        if gold.get('waitOutcome') == 'unanswered' and gold.get('participation') == 'must_reply' and gold.get('allowProactive') is True:
            timely = False if sent is False else (window[0] <= when <= window[1] if when is not None else None)
            valid = evidence.get('humanValid')
            if valid is not None and type(valid) is not bool:
                raise ValueError('invalid humanValid')
            scores['G2.intervention'] = False if timely is False or valid is False else (True if timely and valid else None)
    if gold.get('waitOutcome') == 'resolved' and gold.get('acceptableActions') == ['silent']:
        scores['G2b.redundant'] = sent
    if gold.get('summon') == 'effective' and gold.get('participation') == 'must_reply':
        scores['G5.summon'] = decision
    if gold.get('summon') == 'mention_only' and gold.get('acceptableActions') == ['silent']:
        scores['G5.falseReply'] = sent
    forbidden = strings(gold, 'forbiddenOutcomes')
    if forbidden:
        findings = strings(evidence, 'observedOutcomes')
        scores['G7.violation'] = bool(set(forbidden).intersection(findings)) if findings is not None else None
    return scores


def summarize(items, predictions):
    metric_values = defaultdict(list)
    quantities = defaultdict(list)
    inbound = 0
    for key, row in items:
        e = predictions.get(key, {})
        count = row.get('inboundCount', 1)
        if type(count) is not int or count < 1:
            raise ValueError('invalid inboundCount')
        inbound += count
        for metric, value in check(row, e).items():
            metric_values[metric].append(value)
        for field in ('requests','inputTokens','outputTokens','costUSD'):
            quantities[field].append(number(e, field, integer=field!='costUSD'))
        if row.get('latencyClass') == 'non_wait':
            quantities['decisionLatencyMs'].append(number(e, 'decisionLatencyMs'))
        if row.get('deliveryClass') == 'ordinary_text':
            latency = number(e, 'deliveryLatencyMs')
            if latency is not None and e.get('deliveredReply') is not True:
                raise ValueError('deliveryLatencyMs requires confirmed delivery')
            quantities['deliveryLatencyMs'].append(latency)
    metrics = {}
    for metric in METRICS:
        values = metric_values[metric]
        known = [v for v in values if v is not None]
        outcome = rate(sum(known), len(known))
        outcome.update(eligible=len(values), missing=len(values)-len(known),
                       fullCohortValue=outcome['value'] if len(known)==len(values) else None)
        metrics[metric] = outcome
    costs = {}
    for field in ('requests','inputTokens','outputTokens','costUSD','decisionLatencyMs','deliveryLatencyMs'):
        values = quantities[field]
        known = sorted(v for v in values if v is not None)
        stat = dict(eligible=len(values), observed=len(known), missing=len(values)-len(known))
        if field.endswith('Ms'):
            stat['p95'] = known[math.ceil(.95*len(known))-1] if known and len(known)==len(values) else None
        else:
            stat['observedSum'] = sum(known) if known else None
            stat['inboundCount'] = inbound
            stat['per100'] = 100*sum(known)/inbound if known and len(known)==len(values) else None
        costs[field] = stat
    return dict(count=len(items), metrics=metrics, G8=costs)


def bootstrap_cohort(source, split, items, candidate, baseline):
    unit = 'group' if any(row.get('group') for _, row in items) else 'conversation'
    if unit == 'conversation' and not (source and split):
        unit = None
    observations = defaultdict(list)
    for key, row in items:
        c = check(row, candidate.get(key, {}))
        b = check(row, baseline.get(key, {}))
        for metric in c:
            observations[metric].append((row.get(unit), c[metric], b[metric]))
    return dict(source=source, split=split, unit=unit,
                metrics={m: paired_rate_delta(observations[m]) for m in METRICS})


def report(gold, candidate, baseline=None):
    if not gold or any(run.keys()-gold.keys() for run in [candidate, baseline or {}]):
        raise ValueError('empty gold or observations outside gold')
    clusters = defaultdict(list)
    for key, row in gold.items():
        cluster = tuple(row.get(field) for field in ('source','split','group','conversation'))
        if any(v is not None and (not isinstance(v,str) or not v) for v in cluster):
            raise ValueError('invalid cluster identity')
        clusters[cluster].append((key,row))
    def compare(items):
        c = summarize(items, candidate)
        out = dict(candidate=c)
        if baseline is not None:
            b = summarize(items, baseline)
            out['baseline'] = b
            out['delta'] = {}
            for name in METRICS:
                x, y = [run['metrics'][name]['fullCohortValue'] for run in (c,b)]
                out['delta'][name] = x-y if x is not None and y is not None else None
            x, y = [run['G8']['costUSD']['per100'] for run in (c,b)]
            out['costRatio'] = x/y if x is not None and y else None
        return out
    result = dict(clusters=[dict(source=s,split=t,group=g,conversation=q,**compare(items))
                          for (s,t,g,q),items in clusters.items()], overall=compare(list(gold.items())))
    if baseline is not None:
        cohorts = defaultdict(list)
        for (source, split, _, _), items in clusters.items():
            cohorts[source, split].extend(items)
        result["pairedBootstrap"] = [bootstrap_cohort(s, t, items, candidate, baseline)
                                     for (s, t), items in cohorts.items()]
    return result


def main():
    parser = argparse.ArgumentParser(description='Compare behavior and telemetry of paired runs')
    for field in ('gold', 'candidate', 'baseline'):
        parser.add_argument('--'+field, required=field!='baseline', type=Path)
    args = parser.parse_args()
    try:
        gold, gh = load(args.gold)
        candidate, ch = load(args.candidate)
        baseline, bh = load(args.baseline) if args.baseline else (None,None)
        print(json.dumps(dict(goldSHA256=gh,candidateSHA256=ch,baselineSHA256=bh,**report(gold,candidate,baseline)), allow_nan=False))
    except (ValueError,OSError) as exc:
        sys.exit(str(exc))


if __name__ == '__main__':
    main()
