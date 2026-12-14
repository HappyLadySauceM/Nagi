"""Score GroupParticipation decisions against independently frozen expectations."""
import argparse
from collections import Counter, defaultdict
import json
import math
from pathlib import Path
import sys

import behavior
import score
from dialogue import confirmed_turn
from score import ACTION, TARGET_LABEL_VERSION, load, rate


RELATIONS = {'directed_to_nagi', 'same_speaker_continuation', 'directed_to_other', 'open_group', 'no_response'}
DIALOGUE_POLICY = 'dialogue.2'
REPLY_PATHS = {'ordinary', 'history_or_memory', 'tool_or_media'}
NAMES = ('relation', 'bound_turn', 'evidence', 'quote', 'reply_path', 'action', 'qq_receipt')
ADDRESSEES = {'bot', 'other', 'group', 'unknown', 'none'}


def evaluate(inputs, gold, predictions, deliveries):
    if not gold or gold.keys() != inputs.keys() or (predictions.keys() | deliveries.keys()) - gold.keys():
        raise ValueError('unmatched input/gold/prediction/delivery IDs')
    runs = {p.get('runId') for p in predictions.values()}
    if predictions and (len(runs) != 1 or not next(iter(runs)) or any(p.get('variant') != 'E3' for p in predictions.values())):
        raise ValueError('expected one versioned E3 run')
    receipts = set()
    groups = defaultdict(list)
    scenarios = defaultdict(list)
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
        if inputs[key].get('source', source) != source or p.get('source', source) != source:
            raise ValueError(f'{key}: observation source differs from frozen input or gold')
        split = g.get('split', inputs[key].get('split', 'regression'))
        legacy_gold[key] = {**legacy_row, 'source': source, 'split': split}
        observation = (key, legacy_row, observed, scores)
        groups[source, split].append(observation)
        if g.get('scenarioGroup'):
            scenarios[g['scenarioGroup']].append(observation)
        results.append(dict(id=key, scores={n + '_correct': int(v) for n, v in scores.items() if v is not None}))
    legacy = score.evaluate(legacy_gold, {k: {**p, 'deliveredReply': None} for k, p in predictions.items()}, 'synthetic')
    legacy_rows = {r['id']: r['scores'] for r in legacy['rows']}
    for row in results:
        legacy_rows[row['id']].pop('action_correct', None)
        row['scores'].update(legacy_rows[row['id']])
    return dict(schemaVersion=2, targetLabelVersion=TARGET_LABEL_VERSION, rows=results,
                legacySemantic=legacy['overall'], overall=summarize([row for group in groups.values() for row in group]),
                strata=[dict(source=s, split=t, **summarize(group)) for (s, t), group in sorted(groups.items())],
                scenarioGroups=[dict(name=name, count=len(group), **summarize_dialogue(group))
                                for name, group in sorted(scenarios.items())])


def summarize(rows):
    metrics = {}
    for name in NAMES:
        values = [scores[name] for _, _, _, scores in rows if name in scores]
        known = [value for value in values if value is not None]
        metrics[name] = dict(**rate(sum(known), len(values)), observed=len(known), missing=len(values)-len(known))
    legacy = behavior.summarize([(key, row) for key, row, _, _ in rows], {key: p for key, _, p, _ in rows})
    return dict(count=len(rows), status=Counter(p.get('status', 'missing') for _, _, p, _ in rows),
                participation=metrics, dialogue=summarize_dialogue(rows), behavior=legacy,
                replyPathCoverage=Counter(p.get('replyPath') or 'unavailable' for _, _, p, _ in rows),
                classificationFailures=Counter(p['classificationFailure'] for _, _, p, _ in rows if p.get('classificationFailure')),
                insufficientFocusSample=metrics['bound_turn']['denominator'] < 30)


def audited_latency(values, missing, not_called):
    observed = sorted(values)
    return dict(observed=len(observed), missing=missing, notCalled=not_called,
                p50=observed[math.ceil(.50*len(observed))-1] if observed else None,
                p95=observed[math.ceil(.95*len(observed))-1] if observed else None)


def summarize_dialogue(rows):
    reviewed = []
    actions = {'first': [], 'final': []}
    required_paths = {'first': [], 'final': []}
    changes = defaultdict(list)
    changes_by_source = defaultdict(lambda: defaultdict(list))
    coverage = Counter()
    review_status, conflict_reasons, call_status = Counter(), Counter(), Counter()
    dispatch = Counter()
    latency_values = defaultdict(list)
    latency_missing, latency_not_called = Counter(), Counter()
    token_values = defaultdict(list)
    joint, addressees = defaultdict(list), defaultdict(list)
    case_scores = []
    decision_sources, review_vetoes, failures = Counter(), Counter(), Counter()
    for key, row, pred, _ in rows:
        if not pred:
            coverage['missing'] += 1
        elif pred.get('policy') != DIALOGUE_POLICY:
            coverage['legacyNotComparable'] += 1
        else:
            coverage['current'] += 1
        if pred.get('policy') != DIALOGUE_POLICY:
            continue
        dialogue = pred.get('dialogue') or {}
        conflicts = dialogue.get('conflict_reasons', [])
        review_status[dialogue.get('review_status', 'not_called' if pred.get('requests') == 0 else 'unknown')] += 1
        conflict_reasons.update(conflicts)
        attempted = (pred.get('reviewRequest') or {}).get('requests', 0) > 0
        applied = dialogue.get('review_status') == 'applied'
        decision_sources[dialogue.get('decision_source', 'unknown')] += 1
        if dialogue.get('review_veto'):
            review_vetoes[dialogue['review_veto']] += 1
        if dialogue.get('first') is not None:
            reviewed.append((bool(conflicts), attempted, applied))
        for stage, latency_field in (('first', 'firstDecisionLatencyMs'), ('review', 'reviewDecisionLatencyMs'),
                                     ('final', 'decisionLatencyMs')):
            request = pred.get(stage + 'Request') if stage != 'final' else pred.get('firstRequest')
            state = (request or {}).get('status', 'not_called' if pred.get('requests') == 0 else 'unknown')
            if stage != 'final':
                call_status[stage + '/' + state] += 1
                dispatch[stage] += (request or {}).get('requests', 0)
                if (request or {}).get('failure'):
                    failures[stage + '/' + request['failure']] += 1
            token_source = pred if stage == 'final' else request or {}
            for name in ('inputTokens', 'outputTokens'):
                value = token_source.get(name)
                if isinstance(value, int) and value >= 0:
                    token_values[stage, name].append(value)
            latency = behavior.number(pred, latency_field)
            if latency is not None and state not in ('not_called', 'not_dispatched', 'budget_skipped'):
                latency_values[stage].append(latency)
            elif state in ('not_called', 'not_dispatched', 'budget_skipped'):
                latency_not_called[stage] += 1
            else:
                latency_missing[stage] += 1
        label = row['expectedOutput']
        expected_actions = label.get('acceptableActions', [label.get('expectedAction')])
        if label.get('participation') in ('must_reply', 'must_be_silent') and expected_actions == [None]:
            expected_actions = ['reply' if label['participation'] == 'must_reply' else 'silent']
        action_pair = [pred.get('firstAction'), pred.get('action')]
        for stage, action in zip(actions, action_pair):
            if expected_actions in (['reply'], ['silent']):
                actions[stage].append((expected_actions[0], action))
        path = label.get('acceptableReplyPaths')
        if path is None and label.get('reply_path') is not None:
            path = [label['reply_path']]
        path_pair = [pred.get('firstReplyPath'), pred.get('replyPath')]
        address_pair = [pred.get('firstAddressee'), pred.get('addressee')]
        expected_addressees = label.get('acceptableAddressees')
        if expected_addressees is not None and (
            not isinstance(expected_addressees, list) or not expected_addressees or
            any(value not in ADDRESSEES for value in expected_addressees)
        ):
            raise ValueError(f'{key}: invalid gold addressee')
        if path:
            for stage, value in zip(required_paths, path_pair):
                required_paths[stage].append((path, value if value in REPLY_PATHS else None))
        case = dict(id=key, group=row.get('scenarioGroup'))
        for stage, action, address, route in zip(actions, action_pair, address_pair, path_pair):
            fields = {}
            for name, value, expected, allowed in (
                ('action', action, expected_actions if expected_actions != [None] else None, ACTION),
                ('addressee', address, expected_addressees, ADDRESSEES),
                ('replyPath', route, path, REPLY_PATHS),
            ):
                if expected:
                    fields[name] = value in expected if value in allowed else None
            if 'addressee' in fields:
                addressees[stage].append(fields['addressee'])
            if fields:
                result = False if False in fields.values() else None if None in fields.values() else True
                joint[stage].append(result)
                case[stage] = dict(correct=result, **fields)
        if key is not None:
            case_scores.append(case)
        if attempted:
            for name in ('action', 'addressee', 'replyPath'):
                first = case.get('first', {})
                final = case.get('final', {})
                if name in first and name in final:
                    pair = [first[name], final[name]]
                    changes[name].append(pair)
                    changes_by_source[dialogue.get('decision_source', 'unknown')][name].append(pair)
    routing = {}
    for stage, observed in actions.items():
        missed = [action for target, action in observed if target == 'reply']
        extraneous = [action for target, action in observed if target == 'silent']
        routing[stage] = dict(accuracy=rate(missed.count('reply') + extraneous.count('silent'), len(observed)),
                              missedReply=rate(missed.count('silent'), len(missed)),
                              falseReply=rate(extraneous.count('reply'), len(extraneous)),
                              unknownMustReply=sum(a not in ('reply', 'silent') for a in missed),
                              unknownMustStaySilent=sum(a not in ('reply', 'silent') for a in extraneous))
    paths = {}
    for stage, observations in required_paths.items():
        memory = [value for expected, value in observations if expected == ['history_or_memory']]
        observed = [(expected, value) for expected, value in observations if value is not None]
        paths[stage] = dict(accuracy=rate(sum(value in expected for expected, value in observed), len(observations)),
                            missing=len(observations)-len(observed),
                            memoryPathAccuracy=rate(memory.count('history_or_memory'), len(memory)),
                            memoryPathUnknown=memory.count(None))
    def changes_summary(observations):
        comparable = [pair for pair in observations if None not in pair]
        return dict(corrected=rate(comparable.count([False, True]), sum(not first for first, _ in comparable)),
                    regressed=rate(comparable.count([True, False]), sum(first for first, _ in comparable)),
                    comparable=len(comparable), missing=len(observations)-len(comparable))

    names = ('action', 'addressee', 'replyPath')
    outcomes = {name: changes_summary(changes[name]) for name in names}
    outcomes_by_source = {source: {name: changes_summary(metrics[name]) for name in names}
                          for source, metrics in sorted(changes_by_source.items())}
    triggered = sum(conflict for conflict, _, _ in reviewed)
    attempted = sum(dispatched for _, dispatched, _ in reviewed)
    def accuracy(values):
        return dict(**rate(values.count(True), len(values)), missing=values.count(None))

    def tokens(stage, name):
        values = token_values[stage, name]
        total = coverage['current'] if stage == 'final' else dispatch[stage]
        return dict(total=sum(values) if values else None, observed=len(values), missing=total-len(values))

    return dict(coverage=coverage, routing=routing, replyPaths=paths,
                addressees={s: accuracy(addressees[s]) for s in actions},
                jointAccuracy={s: accuracy(joint[s]) for s in actions}, cases=case_scores,
                review=dict(trigger=rate(triggered, len(reviewed)), dispatched=rate(attempted, triggered),
                            effective=rate(sum(applied for _, _, applied in reviewed), attempted),
                            statuses=review_status, conflictReasons=conflict_reasons, changes=outcomes,
                            changesByDecisionSource=outcomes_by_source, decisionSources=decision_sources, vetoes=review_vetoes),
                requests=dict(dispatched=dispatch, status=call_status, failures=failures,
                              tokens={s: {name: tokens(s, name) for name in ('inputTokens', 'outputTokens')}
                                      for s in ('first', 'review', 'final')}),
                latencies={s + 'DecisionMs': audited_latency(latency_values[s], latency_missing[s], latency_not_called[s])
                           for s in ('first', 'review', 'final')})


ROUTING_GATES = {'continuation': .98, 'summon': .99, 'human_directed': .01}


def natural_routing(inputs, gold, predictions, deliveries):
    if (gold.keys() | predictions.keys() | deliveries.keys()) - inputs.keys():
        raise ValueError('unmatched routing input/gold/prediction/delivery IDs')
    runs = {(p['runId'], p['revision'], p.get('observationKind', 'model_rerun' if p.get('mode') == 'model' else None)) for p in predictions.values()}
    if len(runs) > 1 or any(not run or not rev or kind not in ('model_rerun', 'historical_fixed')
                          for run, rev, kind in runs):
        raise ValueError('expected a single versioned routing run')
    segments = {}
    messages = set()
    strata = defaultdict(list)
    receipts = set()
    for key, row in inputs.items():
        source, split = row['source'], row['split']
        if source not in ('real', 'reconstructed', 'synthetic') or split not in ('holdout', 'tuning', 'regression', 'incident'):
            raise ValueError(f'{key}: invalid routing source or split')
        group, segment, speaker, message = (row[f] for f in ('group', 'segment', 'speaker', 'message'))
        if any(not isinstance(v, str) or not v for v in (group, segment, speaker, message)):
            raise ValueError(f'{key}: missing group, segment, speaker or source message')
        if segments.setdefault((group, segment), (source, split)) != (source, split):
            raise ValueError(f'{key}: conversation segment appears in multiple cohorts')
        if (group, message) in messages:
            raise ValueError(f'{key}: duplicate source message')
        messages.add((group, message))
        label = gold.get(key, {}).get('expectedOutput')
        if label is not None:
            if not isinstance(label, dict):
                raise ValueError(f'{key}: invalid routing label')
            cases = behavior.strings(label, 'cases')
            if cases is None or set(cases) - ROUTING_GATES.keys():
                raise ValueError(f'{key}: invalid routing cases')
            required = {'must_be_silent' if case == 'human_directed' else 'must_reply' for case in cases}
            if required and required != {label.get('participation')}:
                raise ValueError(f'{key}: routing cases conflict with participation')
        prediction = predictions.get(key, {})
        receipt = None
        if key in deliveries:
            delivery = deliveries[key]
            if not prediction or prediction['runId'] != delivery['runId']:
                raise ValueError(f'{key}: delivery belongs to a different run')
            receipt = confirmed_turn(key, delivery, receipts)
        strata[source, split].append((row, label, prediction, receipt, deliveries.get(key, {})))
    strata.setdefault(('real', 'holdout'), [])
    version = next(iter(runs), (None, None, None))
    return dict(runId=version[0], revision=version[1], observationKind=version[2], strata=[
        dict(source=source, split=split, **summarize_routing(rows, (source, split) == ('real', 'holdout')))
        for (source, split), rows in sorted(strata.items())
    ])


def summarize_routing(rows, formal):
    metrics = {}
    for name, target in ROUTING_GATES.items():
        actions = [p.get('action') for _, label, p, _, _ in rows if label is not None and name in label['cases']]
        known = [action for action in actions if action in ('reply', 'silent')]
        result = rate(known.count('reply'), len(actions))
        result.update(missingDecision=len(actions)-len(known), target=target, required=100)
        result['status'] = 'diagnostic'
        if formal:
            result['status'] = 'insufficient'
            if len(actions) >= 100 and len(known) == len(actions):
                value = result['value']
                passed = value <= target if name == 'human_directed' else value >= target
                result['status'] = 'pass' if passed else 'fail'
        metrics[name] = result
    latencies = {
        'firstDecisionMs': [behavior.number(p, 'firstDecisionLatencyMs') for _, _, p, _, _ in rows],
        'finalDecisionMs': [behavior.number(p, 'decisionLatencyMs') for _, _, p, _, _ in rows],
        'firstQQReceiptMs': [behavior.number(d, 'firstReceiptLatencyMs') if receipt is True else None
                             for _, _, _, receipt, d in rows],
    }
    for name, values in latencies.items():
        observed = sorted(v for v in values if v is not None)
        latencies[name] = audited_latency(observed, len(values)-len(observed), 0)
    return dict(count=len(rows), people=len({r['speaker'] for r, *_ in rows}),
                groups=len({r['group'] for r, *_ in rows}), segments=len({(r['group'], r['segment']) for r, *_ in rows}),
                missingLabel=sum(label is None for _, label, _, _, _ in rows),
                missingRunObservation=sum(not p for _, _, p, _, _ in rows),
                receipts=Counter('unknown' if receipt is None else 'sent' if receipt else 'not_sent'
                                 for _, _, _, receipt, _ in rows),
                classificationFailures=Counter(p['classificationFailure'] for _, _, p, _, _ in rows if p.get('classificationFailure')),
                programDecisions=Counter(p['reason'] for _, _, p, _, _ in rows if p.get('reason')),
                reviewReasons=Counter(p['reviewReason'] for _, _, p, _, _ in rows if p.get('reviewReason')),
                reviewOutcomes=Counter(p['reviewOutcome'] for _, _, p, _, _ in rows if p.get('reviewOutcome')),
                metrics=metrics, latencies=latencies,
                dialogue=summarize_dialogue([
                    (None, {'expectedOutput': label or {}}, p, {}) for _, label, p, _, _ in rows
                ]))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--inputs', required=True, type=Path)
    parser.add_argument('--gold', required=True, type=Path)
    parser.add_argument('--approved-gold-sha256', required=True)
    parser.add_argument('--natural-routing', action='store_true')
    parser.add_argument('--approved-inputs-sha256')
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
        if args.natural_routing and input_hash != args.approved_inputs_sha256:
            raise ValueError('natural routing requires the independently frozen input SHA-256')
        report = (natural_routing if args.natural_routing else evaluate)(inputs, gold, predictions, deliveries)
        report.update(inputsSHA256=input_hash, goldSHA256=gold_hash, predictionsSHA256=prediction_hash, deliveriesSHA256=delivery_hash)
        print(json.dumps(report, ensure_ascii=False, indent=2))
    except (OSError, ValueError, KeyError, TypeError) as err:
        sys.exit(str(err))


if __name__ == '__main__':
    main()
