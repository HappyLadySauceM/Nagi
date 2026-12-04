import argparse
from collections import Counter, defaultdict
import json
import re
from pathlib import Path
import sys

from response_metrics import cohort, counts, prior_context, report
from score import ACTION, FOCUS, TARGET, TARGET_LABEL_VERSION, gold_target, load, rate, validate_recipient


POSITIVE = {'followup', 'invited_question', 'choice_answer', 'material', 'confirmation'}


def joint(values):
    return False if False in values else (None if None in values else True)


def index(rows, key):
    if not isinstance(rows, list):
        raise ValueError(f'invalid {key} list')
    result = {}
    for row in rows:
        if not isinstance(row, dict) or not isinstance(row.get(key), str) or not row[key] or row[key] in result:
            raise ValueError(f'missing or duplicate {key}')
        result[row[key]] = row
    return result


def confirmed_turn(key, prediction, receipts):
    sent = prediction.get('deliveredReply')
    if sent is not None and type(sent) is not bool:
        raise ValueError(f'{key}: invalid deliveredReply')
    audit = prediction.get('requestEvidence') or {}
    if any(audit.get(field) is None for field in ('requestId','runId','auditRef')):
        return None
    if (audit['requestId'] != key or not audit['runId'] or
            audit['runId'] != prediction.get('runId', audit['runId']) or
            not re.fullmatch('[0-9a-f]{32}', audit['auditRef'])):
        raise ValueError(f'{key}: inconsistent request audit')
    if sent is False and audit.get('delivery') in ('none','failed') and audit.get('state') == 'terminal':
        return False
    receipt = audit.get('receiptId')
    if sent is not True or audit.get('delivery') != 'sent' or not isinstance(receipt,str) or not receipt.strip():
        return None
    if receipt in receipts:
        raise ValueError(f'{key}: reused delivery receipt')
    receipts.add(receipt)
    return True


def grounded_candidates(state, messages, trigger, candidates):
    position = {key:i for i,key in enumerate(messages)}
    self_sender = state.get('self_sender')
    result = set()
    for cid, candidate in candidates.items():
        source = messages.get(candidate.get('source_id'))
        reply = messages.get(candidate.get('reply_id'))
        if not source or not reply or not (position[source['id']] < position[reply['id']] < position[trigger['id']]):
            continue
        if (self_sender and source.get('sender') and source['sender'] != self_sender and
                source['sender'] == trigger.get('sender') and reply.get('sender') == self_sender):
            result.add(cid)
    return result


def evaluate(inputs, gold, predictions, *, frozen_inputs=False):
    if not gold or inputs.keys() != gold.keys() or predictions.keys() - gold.keys():
        raise ValueError('unmatched input/gold/prediction IDs')
    edges = {'protocol': [], 'inferred': []}
    pairs, sessions = defaultdict(dict), defaultdict(list)
    switches, conflicts, coverage = [], [], Counter()
    wire_coverage = Counter()
    rows = []
    arms = {p.get('arm') for p in predictions.values()}
    if len(arms)>1:
        raise ValueError('mixed experiment arms')
    receipts = set()
    run_ids = {run for p in predictions.values() for run in (p.get('runId'), (p.get('requestEvidence') or {}).get('runId')) if run}
    if len(run_ids) > 1:
        raise ValueError('mixed experiment run IDs')
    for key, g in gold.items():
        window, p = inputs[key], predictions.get(key, {})
        conversation = g['conversationId']
        if not conversation or window['conversationId'] != conversation or (p and p['conversationId'] != conversation):
            raise ValueError(f'{key}: inconsistent conversation')
        real = any(row.get('source') == 'real' for row in (window, g, p))
        if real and not frozen_inputs:
            raise ValueError('real dialogue scoring requires an independently frozen inputs digest')
        state = window['state']
        messages = index(state['messages'], 'id')
        trigger = messages[state['trigger_id']]
        protocol = trigger.get('reply_to', '')
        if protocol != g['explicitReplyTo']:
            raise ValueError(f'{key}: protocol annotation differs from trigger')
        candidates = index(state['candidates'], 'id')
        expected = g['focusCandidateId']
        expected_target = gold_target(g['target'])
        if not isinstance(expected,str) or expected_target not in TARGET or g['focusRelation'] not in FOCUS:
            raise ValueError(f'{key}: invalid gold')
        if type(g['topicSwitch']) is not bool:
            raise ValueError(f'{key}: invalid topicSwitch')
        grounded = grounded_candidates(state, messages, trigger, candidates)
        observed = p.get('status') in ('complete','partial')
        clipped = state.get('truncated', False)
        if 'semanticV3Window' in p:
            exported = p['semanticV3Window']
            if (not isinstance(exported, dict) or exported.get('schema_version') != 'intent-semantic-v3'
                    or exported.get('outcome') not in ('answered', 'dispatch_unknown')
                    or type(exported.get('truncated')) is not bool):
                raise ValueError('invalid persisted classifier window')
            topology = [dict(id=c['id'], source_id=c['source_id'], reply_id=c['reply_id'])
                        for c in candidates.values()]
            if (exported.get('trigger_id') != state['trigger_id'] or exported['truncated'] is not clipped
                    or exported.get('candidates') != topology):
                raise ValueError('frozen and persisted classifier window topology differs')
            wire_coverage[exported['outcome']] += 1
            observed = observed and exported['outcome'] == 'answered'
        elif real and (p.get('variant') == 'E4' or not p):
            wire_coverage['missing'] += 1
            observed = False
        issues = p.get('issues') or []
        cid = p.get('focusCandidateId') if observed and 'focus_candidate_id' not in issues else None
        if cid == 'unavailable':
            cid = None
        relation = p.get('focusRelation') if observed and 'focus_relation' not in issues else None
        target = p.get('target') if observed and 'target' not in issues else None
        if cid is not None and not isinstance(cid,str):
            raise ValueError(f'{key}: invalid predicted candidate')
        if expected and expected not in grounded and not clipped:
            raise ValueError(f'{key}: expected confirmed prior reply outside window')
        edge = None if cid is None or (clipped and (not expected or expected not in grounded)) else cid == expected
        target_ok = target == expected_target if target in TARGET else None
        if 'expectedRecipient' in g:
            expected_recipient = g['expectedRecipient']
            validate_recipient(key, expected_recipient, messages.values(), state.get('self_sender'), [expected_target])
            recipient = p.get('recipient') if observed else None
            target_ok = joint([target_ok, recipient == expected_recipient if recipient else None])
        relation_ok = relation == g['focusRelation'] if relation in FOCUS else None
        correct = joint([edge,target_ok,relation_ok])
        coverage['clipped' if clipped else ('candidates' if candidates else 'noCandidates')] += 1
        edges['protocol' if protocol else 'inferred'].append(edge)
        if g['topicSwitch']:
            switches.append(correct)
        conflict = None
        if cid is not None and target in TARGET and relation in FOCUS and not clipped:
            conflict = (relation in POSITIVE and not cid) or (bool(cid) and (cid not in grounded or target == 'human' or relation=='none'))
        conflicts.append(conflict)
        stratum = cohort(key, g, window, p)
        pair = g.get('pairId')
        if pair:
            group = pairs[stratum, pair]
            arm = g.get('pairArm', key)
            if arm in group or len(group)==2:
                raise ValueError(f'{key}: duplicate or extra pair arm')
            group[arm] = (trigger['text'], correct)
        required = g.get('expectedAction') == 'reply' or (g.get('requiredTurn') is True and 'expectedAction' not in g)
        foreign = expected_target == 'human' and g.get('expectedAction') in ('silent', 'wait')
        delivered = confirmed_turn(key, p, receipts) if required or foreign or g.get('requiredTurn') is True else None
        action = p.get('action')
        decision = action == 'reply' if observed and action in ACTION and 'action' not in issues else None
        prior = prior_context(bool(expected), expected in grounded if expected else not clipped,
                              g.get('invitationType'), candidates.get(expected, {}).get('interaction_kind'))
        rows.append(dict(cohort=stratum, required=required, foreign=foreign, topic_switch=g['topicSwitch'],
                         prior=prior, continuation=bool(expected), semantic=correct, decision=decision, delivered=delivered,
                         status=p.get('status', 'missing')))
        if g.get('requiredTurn') is True:
            sessions[stratum, conversation].append(joint([correct, delivered]))
    paired = []
    for pair in pairs.values():
        if len(pair) != 2:
            paired.append(None)
            continue
        (a,x),(b,y) = pair.values()
        if a != b:
            raise ValueError('same-text pair has different trigger texts')
        paired.append(joint([x,y]))
    known = [v for v in conflicts if v is not None]
    return dict(targetLabelVersion=TARGET_LABEL_VERSION, **({'classifierWindowCoverage': wire_coverage} if wire_coverage else {}),
                edge={k: counts(v) for k,v in edges.items()}, coverage=coverage, sameTextPairs=counts(paired),
                topicSwitch=counts(switches), semanticInconsistency=dict(**rate(sum(known),len(known)),eligible=len(conflicts),missing=len(conflicts)-len(known)),
                multiTurnSessions=counts([joint(s) for s in sessions.values() if len(s)>=2]),
                responseMetrics=report(rows))


def main():
    parser = argparse.ArgumentParser()
    for field in ('inputs','gold','predictions'):
        parser.add_argument('--'+field, required=True, type=Path)
    parser.add_argument('--frozen-inputs-sha256', help='independently recorded SHA-256 of the classifier inputs')
    parser.add_argument('--synthetic-turns', type=Path, help='optional prior turn evidence for relation-shadow gold')
    args = parser.parse_args()
    try:
        inputs, input_sha = load(args.inputs)
        gold, gold_sha = load(args.gold)
        frozen = args.frozen_inputs_sha256 is not None
        if frozen and args.frozen_inputs_sha256 != input_sha:
            raise ValueError('frozen classifier inputs digest mismatch')
        metadata = dict(inputsSHA256=input_sha, goldSHA256=gold_sha)
        if gold and all('relation' in row and 'recipient' in row for row in gold.values()):
            from dialogue_shadow import evaluate_shadow, line_digests, load_events

            predictions, pred_sha = load_events(args.predictions)
            turns, turn_digests = {}, None
            if args.synthetic_turns:
                turns, metadata['syntheticTurnsSHA256'] = load(args.synthetic_turns)
                turn_digests = line_digests(args.synthetic_turns)
            result = evaluate_shadow(inputs, gold, predictions, turns, input_digests=line_digests(args.inputs),
                                     gold_digests=line_digests(args.gold), turn_digests=turn_digests, frozen_inputs=frozen)
        else:
            if args.synthetic_turns:
                raise ValueError('synthetic turns require relation-shadow gold')
            predictions, pred_sha = load(args.predictions)
            result = evaluate(inputs, gold, predictions, frozen_inputs=frozen)
        print(json.dumps(dict(**metadata, predictionsSHA256=pred_sha, **result)))
    except (OSError,ValueError,KeyError,TypeError) as exc:
        sys.exit(str(exc))


if __name__ == '__main__':
    main()
