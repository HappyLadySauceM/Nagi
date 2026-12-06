"""Score GroupParticipation decisions against independently frozen expectations."""
import argparse
from collections import Counter, defaultdict
import json
from pathlib import Path
import sys

import behavior
import score
from dialogue import confirmed_turn
from score import ACTION, TARGET_LABEL_VERSION, load, rate


RELATIONS = {'directed_to_nagi', 'same_speaker_continuation', 'directed_to_other', 'open_group', 'no_response'}
REPLY_PATHS = {'ordinary', 'history_or_memory', 'tool_or_media'}
NAMES = ('relation', 'bound_turn', 'evidence', 'quote', 'reply_path', 'action', 'qq_receipt')


def evaluate(inputs, gold, predictions, deliveries):
    if not gold or gold.keys() != inputs.keys() or (predictions.keys() | deliveries.keys()) - gold.keys():
        raise ValueError('unmatched input/gold/prediction/delivery IDs')
    runs = {p.get('runId') for p in predictions.values()}
    if predictions and (len(runs) != 1 or not next(iter(runs)) or any(p.get('variant') != 'E3' for p in predictions.values())):
        raise ValueError('expected one versioned E3 run')
    receipts = set()
    groups = defaultdict(list)
    results = []
    legacy_gold = {}
    for key, g in gold.items():
        p = predictions.get(key, {})
        label = g.get('expectedOutput', g)
        window = inputs[key].get('input', inputs[key].get('state', inputs[key]))
        candidates = {c['id']: c for c in window.get('candidates', [])}
        receipt = None
        delivery = deliveries.get(key, {})
        if key in deliveries:
            if not p.get('runId') or p['runId'] != delivery.get('runId'):
                raise ValueError(f'{key}: delivery belongs to a different run')
            receipt = confirmed_turn(key, delivery, receipts)
        selected = label.get('expectedFocusId', label.get('focusCandidateId', label.get('interaction_id')))
        expected_turn = None
        if 'expectedBoundTurn' in label:
            expected = label['expectedBoundTurn']
            expected_turn = (expected['sourceId'], expected['replyId'])
        elif selected == '':
            expected_turn = ('', '')
        elif selected:
            if selected not in candidates:
                raise ValueError(f'{key}: gold turn not in frozen input')
            candidate = candidates[selected]
            expected_turn = (candidate['source_id'], candidate['reply_id'])
        if label.get('antecedent_id') and expected_turn and expected_turn[1] != label['antecedent_id']:
            raise ValueError(f'{key}: inconsistent gold antecedent and turn')
        relation = label.get('acceptableRelations')
        if relation is None and label.get('relation') in RELATIONS:
            relation = [label['relation']]
        if relation is None and expected_turn and all(expected_turn) and label.get('target') == 'self_agent':
            relation = ['same_speaker_continuation']
        actions = label.get('acceptableActions')
        if actions is None and label.get('expectedAction'):
            actions = [label['expectedAction']]
        path = label.get('acceptableReplyPaths')
        if path is None and label.get('reply_path') is not None:
            path = [label['reply_path']]
        scores = {}
        for name, expected, value, allowed in (
            ('relation', relation, p.get('relation'), RELATIONS),
            ('reply_path', path, p.get('replyPath'), REPLY_PATHS),
            ('action', actions, p.get('action'), set(ACTION)),
        ):
            if expected is not None:
                if not isinstance(expected, list) or not expected or any(v not in allowed for v in expected):
                    raise ValueError(f'{key}: invalid gold {name}')
                scores[name] = value in expected if value in allowed else None
        if expected_turn is not None:
            actual = (p.get('boundSourceId'), p.get('boundReplyId'))
            scores['bound_turn'] = actual == expected_turn if None not in actual and not p.get('windowTruncated') else None
        evidence = label.get('requiredEvidenceMessageIds')
        if evidence is None and expected_turn and all(expected_turn):
            evidence = list(expected_turn)
        if evidence is not None:
            if not isinstance(evidence, list) or any(not isinstance(v, str) or not v for v in evidence):
                raise ValueError(f'{key}: invalid gold evidence')
            cited = p.get('evidenceMessageIds')
            scores['evidence'] = set(evidence) <= set(cited) if isinstance(cited, list) else None
        if 'explicitReplyTo' in label:
            expected_quote = label['explicitReplyTo']
            quoted = p.get('quotedMessageIds')
            scores['quote'] = quoted == ([expected_quote] if expected_quote else []) if isinstance(quoted, list) else None
        expected_receipt = label.get('expectedQQDelivery')
        if expected_receipt is None and actions in (['reply'], ['silent']):
            expected_receipt = actions == ['reply']
        if expected_receipt is not None:
            if type(expected_receipt) is not bool:
                raise ValueError(f'{key}: invalid gold delivery')
            scores['qq_receipt'] = receipt == expected_receipt if receipt is not None else None
        legacy_label = dict(label)
        if label.get('target') is not None:
            legacy_label.setdefault('acceptableTargets', [label['target']])
        if label.get('focusRelation') is not None:
            legacy_label.setdefault('acceptableFocusRelations', [label['focusRelation']])
        if actions is not None:
            legacy_label.setdefault('acceptableActions', actions)
        legacy_row = {**g, 'expectedOutput': legacy_label}
        observed = {k: v for k, v in p.items() if k not in ('deliveredMs', 'deliveryLatencyMs', 'humanValid')}
        observed['deliveredReply'] = receipt
        if receipt is True:
            for field in ('deliveredMs', 'deliveryLatencyMs', 'humanValid'):
                if field in delivery:
                    observed[field] = delivery[field]
        if selected and p.get('focusCandidateId') is not None:
            observed['selectedFocusId'] = p['focusCandidateId']
        source = g.get('source', inputs[key].get('source', 'synthetic'))
        split = g.get('split', inputs[key].get('split', 'regression'))
        legacy_gold[key] = {**legacy_row, 'source': source, 'split': split}
        groups[source, split].append((key, legacy_row, observed, scores))
        results.append(dict(id=key, scores={n + '_correct': int(v) for n, v in scores.items() if v is not None}))
    legacy = score.evaluate(legacy_gold, {k: {**p, 'deliveredReply': None} for k, p in predictions.items()}, 'synthetic')
    legacy_rows = {r['id']: r['scores'] for r in legacy['rows']}
    for row in results:
        legacy_rows[row['id']].pop('action_correct', None)
        row['scores'].update(legacy_rows[row['id']])
    return dict(schemaVersion=1, targetLabelVersion=TARGET_LABEL_VERSION, rows=results,
                legacySemantic=legacy['overall'], overall=summarize([row for group in groups.values() for row in group]),
                strata=[dict(source=s, split=t, **summarize(group)) for (s, t), group in sorted(groups.items())])


def summarize(rows):
    metrics = {}
    for name in NAMES:
        values = [scores[name] for _, _, _, scores in rows if name in scores]
        known = [value for value in values if value is not None]
        metrics[name] = dict(**rate(sum(known), len(values)), observed=len(known), missing=len(values)-len(known))
    legacy = behavior.summarize([(key, row) for key, row, _, _ in rows], {key: p for key, _, p, _ in rows})
    return dict(count=len(rows), status=Counter(p.get('status', 'missing') for _, _, p, _ in rows),
                participation=metrics, behavior=legacy,
                replyPathCoverage=Counter(p.get('replyPath') or 'unavailable' for _, _, p, _ in rows),
                classificationFailures=Counter(p['classificationFailure'] for _, _, p, _ in rows if p.get('classificationFailure')),
                insufficientFocusSample=metrics['bound_turn']['denominator'] < 30)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--inputs', required=True, type=Path)
    parser.add_argument('--gold', required=True, type=Path)
    parser.add_argument('--approved-gold-sha256', required=True)
    parser.add_argument('--predictions', required=True, type=Path)
    parser.add_argument('--deliveries', type=Path, help='independent, same-run delivery audit JSONL')
    args = parser.parse_args()
    try:
        inputs, input_hash = load(args.inputs)
        gold, gold_hash = load(args.gold)
        predictions, prediction_hash = load(args.predictions)
        deliveries, delivery_hash = load(args.deliveries) if args.deliveries else ({}, None)
        if gold_hash != args.approved_gold_sha256 or any(p.get('datasetSHA256') != input_hash for p in predictions.values()):
            raise ValueError('gold or prediction input differs from the frozen SHA-256')
        report = evaluate(inputs, gold, predictions, deliveries)
        report.update(inputsSHA256=input_hash, goldSHA256=gold_hash, predictionsSHA256=prediction_hash, deliveriesSHA256=delivery_hash)
        print(json.dumps(report, ensure_ascii=False, indent=2))
    except (OSError, ValueError, KeyError, TypeError) as err:
        sys.exit(str(err))


if __name__ == '__main__':
    main()
