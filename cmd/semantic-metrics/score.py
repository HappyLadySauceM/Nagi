import argparse
from collections import Counter, defaultdict
import hashlib
import json
import math
from pathlib import Path
import sys


FOCUS = 'none choice_answer confirmation material invited_question followup closure other'.split()
TARGET = 'self_agent human group none unknown'.split()
TARGET_LABEL_VERSION = 'nagi-target-v2'
LEGACY_TARGET = 'other_agent'
RECIPIENT_STATES = ('group', 'none', 'unknown')
ACTION = ['reply', 'wait', 'silent']
DIMENSIONS = [('focus', 'acceptableFocusRelations', 'focusRelation', FOCUS),
              ('target', 'acceptableTargets', 'target', TARGET),
              ('action', 'acceptableActions', 'action', ACTION)]
FAILURES = {'failed', 'skipped', 'invalid_answer', 'request_failed', 'budget_skipped', 'cancelled'}
NA = 'unavailable'


def load(path):
    digest = hashlib.sha256()
    rows = {}
    with path.open('rb') as stream:
        for n, line in enumerate(stream, 1):
            digest.update(line)
            if not line.strip():
                continue
            row = json.loads(line)
            if not isinstance(row, dict) or not isinstance(row.get('id'), str) or not row['id'].strip():
                raise ValueError(f'{path}:{n}: expected an object with a nonempty string id')
            if row['id'] in rows:
                raise ValueError(f'{path}:{n}: duplicate id')
            rows[row['id']] = row
    return rows, digest.hexdigest()


def rate(k, n):
    result = dict(numerator=k, denominator=n, value=None, wilson95=None)
    if n:
        p, z = k / n, 1.959963984540054
        scale = 1 + z*z/n
        center = p + z*z/(2*n)
        delta = z * math.sqrt(p*(1-p)/n + z*z/(4*n*n))
        lower = 0 if k == 0 else (center - delta) / scale
        upper = 1 if k == n else (center + delta) / scale
        result.update(value=p, wilson95=[lower, upper])
    return result


def gold_target(value):
    # The old gold category supplies a role only, never a participant alias.
    return 'human' if value == LEGACY_TARGET else value


def recipient_target(recipient, messages, self_sender):
    if recipient in RECIPIENT_STATES:
        return recipient
    if isinstance(recipient, str) and recipient:
        if recipient == self_sender:
            return 'self_agent'
        if any(m.get('sender') == recipient for m in messages):
            return 'human'
    return None


def validate_recipient(key, expected, messages, self_sender, targets=()):
    expected_role = recipient_target(expected, messages, self_sender)
    if expected_role is None or (targets and expected_role not in targets):
        raise ValueError(f'{key}: expectedRecipient must match a visible sender or recipient state and the gold target')
    return expected_role


def classify(rows, name, classes):
    matrix = {c: dict.fromkeys([*classes, NA], 0) for c in classes}
    multi = []
    for row in rows:
        labels = row['labels'][name]
        if len(labels) == 1:
            matrix[labels[0]][row['values'][name]] += 1
        elif labels:
            multi.append(row['values'][name] in labels)
    stats = {}
    for c in classes:
        support, predicted, tp = sum(matrix[c].values()), sum(v[c] for v in matrix.values()), matrix[c][c]
        stats[c] = dict(support=support, predicted=predicted, precision=rate(tp, predicted), recall=rate(tp, support),
                        f1=2*tp/(support+predicted) if support+predicted else None)
    macro = {}
    for metric in ('precision', 'recall', 'f1'):
        values = [s[metric] if metric == 'f1' else s[metric]['value'] for s in stats.values()]
        macro[metric] = sum(values)/len(classes) if None not in values else None
    return dict(matrix=matrix, classes=stats, macro=macro, setMatch=rate(sum(multi), len(multi)),
                unlabelled=sum(not r['labels'][name] for r in rows))


def summarize(rows):
    focus, target = classify(rows, 'focus', FOCUS), classify(rows, 'target', TARGET)
    positive = FOCUS[1:6]
    positive_rows = [r for r in rows if len(r['labels']['focus']) == 1 and r['labels']['focus'][0] in positive]
    pairs = defaultdict(list)
    foreign = []
    for r in rows:
        if r['pairId']:
            pairs[r['pairId']].append(r)
        targets, actions = r['labels']['target'], r['labels']['action']
        if targets == ['human'] and actions and 'reply' not in actions:
            foreign.append(r)
    eligible = [pair for pair in pairs.values() if len(pair) == 2 and all(r['scores'] for r in pair)
                and pair[0]['scores'].keys() == pair[1]['scores'].keys()]
    observed = [r['deliveredReply'] for r in foreign if r['deliveredReply'] is not None]
    actions = [r['values']['action'] for r in foreign if r['values']['action'] != NA]
    guard = dict(eligible=len(foreign), predictedReply=rate(actions.count('reply'), len(actions)),
                 missingAction=len(foreign)-len(actions), deliveredReply=rate(sum(observed), len(observed)),
                 missingDelivery=len(foreign)-len(observed), insufficientDeliverySample=len(observed)<300)
    if observed and not any(observed):
        guard['zeroEventUpper95'] = 1 - 0.05**(1/len(observed))
    recipients = [r['scores']['recipient_correct'] for r in rows if 'recipient_correct' in r['scores']]
    return dict(recipient=rate(sum(recipients), len(recipients)), count=len(rows), status=Counter(r['status'] for r in rows), focus=focus, target=target,
                positiveFocusRecall=rate(sum(r['values']['focus'] in positive for r in positive_rows), len(positive_rows)),
                pairs=rate(sum(all(all(r['scores'].values()) for r in pair) for pair in eligible), len(eligible)),
                unscorablePairs=len(pairs)-len(eligible), foreignDirected=guard,
                insufficientFocusSample=any(s['support']<30 for s in focus['classes'].values()))


def evaluate(gold, preds, default_source):
    if not gold or preds.keys()-gold.keys():
        raise ValueError('empty gold or predictions outside gold')
    rows = []
    strata = defaultdict(list)
    pair_strata = {}
    for key, g in gold.items():
        p = preds.get(key, {})
        status = p.get('status') if key in preds else 'missing'
        if key in preds and (not isinstance(status, str) or status not in FAILURES | {'complete', 'partial', 'policy_unavailable'}):
            raise ValueError(f'{key}: invalid prediction status')
        source, split = g.get('source', default_source), g.get('split', 'unspecified')
        if source not in ('real', 'reconstructed', 'synthetic', 'unspecified') or split not in ('tuning', 'regression', 'holdout', 'unspecified'):
            raise ValueError(f'{key}: invalid source/split')
        pair = g.get('pairId')
        if pair is not None and (not isinstance(pair, str) or not pair.strip() or pair_strata.setdefault(pair, (source,split)) != (source,split)):
            raise ValueError(f'{key}: invalid or cross-stratum pair')
        label = g.get('expectedOutput', g)
        if not isinstance(label, dict):
            raise ValueError(f'{key}: invalid expectedOutput')
        labels, values, scores = {}, {}, {}
        for name, field, pred_field, classes in DIMENSIONS:
            allowed = label.get(field, [])
            gold_classes = classes + [LEGACY_TARGET] if name == 'target' else classes
            if not isinstance(allowed, list) or not all(v in gold_classes for v in allowed) or len(allowed) != len(set(allowed)):
                raise ValueError(f'{key}: invalid {field}')
            if name == 'target':
                allowed = list(dict.fromkeys(map(gold_target, allowed)))
            pred = p.get(pred_field)
            available = status in ('complete', 'partial') or (status == 'policy_unavailable' and name != 'action')
            value = pred if available and pred in classes and (name != 'target' or 'target' not in (p.get('issues') or [])) else NA
            labels[name], values[name] = allowed, value
            if allowed:
                scores[name+'_correct'] = int(value in allowed)
        if 'expectedRecipient' in label:
            window = g.get('input') or {}
            # The experiment uses Nagi as self; aliases must come from this item's visible window.
            expected = label['expectedRecipient']
            role = validate_recipient(key, expected, window.get('messages', []), 'Nagi', labels['target'])
            scores['recipient_correct'] = int(p.get('recipient') == expected and values['target'] == role)
        sent = p.get('deliveredReply')
        if sent is not None and type(sent) is not bool:
            raise ValueError(f'{key}: invalid deliveredReply')
        row = dict(id=key, labels=labels, values=values, scores=scores, status=status, pairId=pair, deliveredReply=sent)
        rows.append(row)
        strata[(source, split)].append(row)
    return dict(schemaVersion=1, targetLabelVersion=TARGET_LABEL_VERSION, overall=summarize(rows), strata=[dict(source=s, split=t, **summarize(rs)) for (s,t),rs in sorted(strata.items())],
                rows=[dict(id=r['id'], scores=r['scores']) for r in rows])


def main():
    parser = argparse.ArgumentParser(description='Score independent semantic predictions against gold JSONL')
    parser.add_argument('--gold', type=Path, required=True)
    parser.add_argument('--predictions', type=Path, required=True)
    parser.add_argument('--default-source', choices=['synthetic','reconstructed','real'], default='unspecified')
    args = parser.parse_args()
    try:
        gold, gold_hash = load(args.gold)
        preds, pred_hash = load(args.predictions)
        report = evaluate(gold, preds, args.default_source)
        print(json.dumps(dict(goldSHA256=gold_hash, predictionsSHA256=pred_hash, **report), allow_nan=False))
    except (ValueError, OSError) as exc:
        sys.exit(str(exc))


if __name__ == '__main__':
    main()
