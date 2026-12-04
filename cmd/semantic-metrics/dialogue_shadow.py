"""Score relation-shadow JSONL against its independently authored labels."""
from collections import defaultdict
import hashlib
import json
import re

from response_metrics import cohort, counts, prior_context, report
from score import LEGACY_TARGET, TARGET_LABEL_VERSION, recipient_target

RELATIONS = ('continue', 'new_topic', 'answer', 'supplement', 'correct', 'complete',
             'switch_recipient', 'broadcast', 'unrelated', 'uncertain')
TOPICS = ('same_topic', 'new_topic', 'unrelated', 'unknown')
STATUSES = ('BOUND', 'NO_SUPPORT', 'UNCERTAIN', 'TIMEOUT', 'CANCELED', 'ERROR', 'INVALID', 'MISSING')


def line_digests(path):
    with path.open('rb') as stream:
        return {json.loads(line)['id']: hashlib.sha256(line.removesuffix(b'\n')).hexdigest()
                for line in stream if line.strip()}


def load_events(path):
    from dialogue import index

    digest = hashlib.sha256()
    rows = []
    with path.open('rb') as stream:
        for line in stream:
            digest.update(line)
            if not line.strip():
                continue
            row = json.loads(line)
            if not isinstance(row, dict) or row.get('event') not in (None, 'row', 'attempt', 'preflight', 'summary'):
                raise ValueError('invalid shadow event')
            if row.get('event') in (None, 'row'):
                rows.append(row)
    return index(rows, 'id'), digest.hexdigest()


def recipient_alias(value):
    # Historical shadow wire uses all for a broadcast and an empty recipient for no support.
    return {'all': 'group', '': 'none'}.get(value, value)


def evaluate_shadow(inputs, gold, events, turns, *, input_digests, gold_digests, turn_digests=None, frozen_inputs=False):
    # Import lazily so the legacy scorer remains the source of topology checks.
    from dialogue import grounded_candidates, index, joint

    if not gold or inputs.keys() != gold.keys() or (events.keys() | turns.keys()) - gold.keys():
        raise ValueError('unmatched input/gold/prediction/turn IDs')
    rows = []
    pairs = defaultdict(dict)
    for key, g in gold.items():
        window, event = inputs[key], events.get(key)
        stratum = cohort(key, g, window, event or {})
        if stratum[0] == 'real' and not frozen_inputs:
            raise ValueError('real dialogue scoring requires an independently frozen inputs digest')
        state = window['state']
        messages = index(state['messages'], 'id')
        trigger = messages[state['trigger_id']]
        anchor, recipient, action = g['anchor'], g['recipient'], g['action']
        if (not isinstance(anchor, str) or not isinstance(recipient, str) or
                g['relation'] not in RELATIONS or g['topic'] not in TOPICS or action not in ('reply', 'wait', 'silent')):
            raise ValueError(f'{key}: invalid shadow gold')
        recipient = recipient_alias(recipient)
        role = None if recipient == LEGACY_TARGET else recipient_target(recipient, messages.values(), state['self_sender'])
        if role is None and recipient != LEGACY_TARGET:
            raise ValueError(f'{key}: shadow gold recipient is not visible or a recipient state')
        candidates = index(state['candidates'], 'id')
        grounded = grounded_candidates(state, messages, trigger, candidates)
        expected = [c for cid, c in candidates.items() if cid in grounded and c['reply_id'] == anchor]
        verified_turns = {}
        for turn in turns.get(key, {}).get('turns', []):
            reply = turn['reply']
            if (stratum[0] != 'synthetic' or reply in verified_turns or
                    turn.get('synthetic_receipt') != f'synthetic-receipt-{key}-{reply}'):
                raise ValueError(f'{key}: invalid synthetic turn evidence')
            verified_turns[reply] = dict(source_id=turn['source'], reply_id=reply, interaction_kind=turn.get('invitation_type'))
        grounded_turns = grounded_candidates(state, messages, trigger, verified_turns)
        if grounded_turns != verified_turns.keys():
            raise ValueError(f'{key}: invalid synthetic turn topology')
        expected_turns = [c for c in verified_turns.values() if c['reply_id'] == anchor]
        expected += expected_turns
        prior = prior_context(bool(anchor), bool(expected) if anchor else not state.get('truncated'),
                              g.get('invitationType'), *(c.get('interaction_kind') for c in expected))

        status, semantic, decision, decision_ok = 'MISSING', None, None, None
        if event is not None:
            if event.get('input_sha256') != input_digests[key] or event.get('gold_sha256') != gold_digests[key]:
                raise ValueError(f'{key}: shadow input/gold digest mismatch')
            if turn_digests is not None and event.get('synthetic_turns_sha256') != turn_digests.get(key):
                raise ValueError(f'{key}: shadow synthetic turns digest mismatch')
            if not re.fullmatch('[0-9a-f]{64}', event['request_sha256']):
                raise ValueError(f'{key}: invalid shadow request digest')
            if event.get('delivery') is not None or event.get('deliveredReply') is not None:
                raise ValueError(f'{key}: shadow events cannot carry delivery')
            prediction = event['model_result']
            status = prediction['status']
            observed_action = event.get('shadow_action')
            if status not in STATUSES or observed_action not in (None, 'reply', 'silent', 'wait'):
                raise ValueError(f'{key}: invalid shadow status/action')
            candidate = prediction.get('candidate') or {}
            resolution = prediction['resolution']
            if status == 'BOUND' and resolution.get('status') == 'bound' and resolution.get('recipient'):
                refs = set(candidate['refs'])
                interaction = candidate.get('interaction_id')
                if interaction:
                    # shortcut: the authored runner projects one interaction; consume projected topology for multi-interaction scoring.
                    anchor_ok = (not candidate.get('anchor_id') and interaction == 'i1' and anchor in refs
                                 and any(turn['source_id'] in refs for turn in expected_turns))
                else:
                    anchor_ok = candidate.get('anchor_id', '') == anchor and (not anchor or anchor in refs)
                refs_ok = trigger['id'] in refs and refs <= messages.keys()
                semantic = joint([candidate['relation'] == g['relation'], candidate['topic_relation'] == g['topic'],
                                  role is not None and recipient_alias(resolution['recipient']) == recipient, anchor_ok, refs_ok])
                if observed_action is not None:
                    decision = observed_action == 'reply'
                    decision_ok = observed_action == action
            elif (status == 'NO_SUPPORT' and candidate.get('relation') == 'unrelated' and
                  resolution.get('status') == 'no_recipient'):
                semantic = (g['relation'] == 'unrelated' and not anchor and recipient == 'none' and
                            candidate.get('topic_relation') == g['topic'])
        rows.append(dict(cohort=stratum, required=action == 'reply' and role == 'self_agent',
                         foreign=role == 'human' and action != 'reply',
                         topic_switch=g['topic'] == 'new_topic', prior=prior, continuation=bool(anchor), semantic=semantic,
                         decision=decision, delivered=None, status=status))
        if g.get('pair'):
            group = pairs[stratum, g['pair']]
            if g['arm'] in group or len(group) == 2:
                raise ValueError(f'{key}: duplicate or extra pair arm')
            group[g['arm']] = (trigger['text'], semantic, decision_ok)
    paired_semantics, paired_decisions = defaultdict(list), defaultdict(list)
    for (stratum, _), pair in pairs.items():
        if len(pair) != 2:
            paired_semantics[stratum].append(None)
            paired_decisions[stratum].append(None)
            continue
        (text_a, semantic_a, decision_a), (text_b, semantic_b, decision_b) = pair.values()
        if text_a != text_b:
            raise ValueError('same-text pair has different trigger texts')
        paired_semantics[stratum].append(joint([semantic_a, semantic_b]))
        paired_decisions[stratum].append(joint([semantic_a, semantic_b, decision_a, decision_b]))
    result = report(rows)
    result['overall'].update(sameTextPairs=counts([x for values in paired_semantics.values() for x in values]),
                             sameTextPairsWithDecision=counts([x for values in paired_decisions.values() for x in values]))
    for item in result['strata']:
        stratum = (item['source'], item['split'])
        item.update(sameTextPairs=counts(paired_semantics[stratum]), sameTextPairsWithDecision=counts(paired_decisions[stratum]))
    return dict(targetLabelVersion=TARGET_LABEL_VERSION, responseMetrics=result)
