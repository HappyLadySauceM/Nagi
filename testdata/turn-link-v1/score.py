"""Score the sealed experiment offline, including the saved speaker comparison."""
import hashlib
import json
import math
import statistics
from pathlib import Path

here = Path(__file__).resolve().parent
root = here.parents[1]
corpus = root / 'cmd/nagi-eval/testdata/interaction-regression-v1'
speaker = root / 'testdata/interaction-systemone-relation-pilot/speaker-symmetry'


def verified(path, expected):
    data = path.read_bytes()
    assert hashlib.sha256(data).hexdigest() == expected, path
    return data


def read(path, expected):
    return [json.loads(line) for line in verified(path, expected).splitlines()]


freeze_bytes = verified(here / 'freeze.json', '87fb8052796361d46c39c6828d9b5ada51951d53a9ff4a7521f20003a96c0772')
freeze = json.loads(freeze_bytes)
reg_inputs = {r['id']: r for r in read(corpus / 'synthetic-inputs.jsonl', freeze['regression_input_sha256'])}
reg_gold = {r['id']: r for r in read(corpus / 'synthetic-gold.jsonl', '6259c384b32b0ebfb3d50ec05d76190127bda12e0f0431989ea2353122cb86d7')}
unseen = read(here / 'unseen-inputs.jsonl', freeze['unseen_input_sha256'])
fresh = read(here / 'unseen-gold.jsonl', freeze['unseen_gold_commitment_sha256'])
assert [r['id'] for r in unseen] == [r['id'] for r in fresh]
pre, *results = read(here / 'predictions.jsonl', '542b21d00ac91b8196e839eaf687b7024595b5b6c8e74e37940c57c32a0fe910')
assert pre['seal_commit'] == '690332ecd720ab62c4933d535f7da28a9f66b419'
assert pre['freeze_sha256'] == hashlib.sha256(freeze_bytes).hexdigest()
assert pre['destination_sha256'] == freeze['destination_sha256']
assert [(r['id'], r['payload_sha256']) for r in results] == [(r['id'], r['payload_sha256']) for r in freeze['rows']]
assert all(r['requests'] == 1 for r in results)
first = read(speaker / 'results.jsonl', 'c5ecd44577b3d271c9f0458ea3ad5d83daf4a18cdfb1b859754bca1ef4a8dc5a')
holdback = read(speaker / 'holdback/results.jsonl', '44537cb0a775320e6a55484589f632a3206eeef4ae8356e54be5bb4c3a90a78d')
old = {r['id']: r for r in first[1:] + holdback[1:]}


def regression_gold(row):
    g = reg_gold[row]
    state = reg_inputs[row]['state']
    focus = next((c for c in state['candidates'] if c['id'] == g['focusCandidateId']), {})
    anchor = g['explicitReplyTo'] or focus.get('reply_id')
    if row == 'syn-04':
        anchor = 'm3'  # the invitation to ask the human; corpus labels its target only
    recipient = next((m['sender'] for m in state['messages'] if m['id'] == anchor), None)
    return dict(id=row, target=g['target'], recipient=recipient, antecedent_id=anchor,
                interaction_id=focus.get('id'), receipt_id='synthetic-' + focus['id'] if focus else None)


def grades(gold, link, recipient):
    return (link.get('antecedent_id') == gold['antecedent_id'],
            link.get('target') == gold['target'] and (recipient or None) == gold['recipient'],
            link.get('interaction_id') == gold['interaction_id'] and link.get('receipt_id') == gold['receipt_id'])


def baseline(row, gold):
    r = old[row]
    b = r['selected_option']
    selected = b.get('anchor_id')
    if b.get('relation') == 'continue':
        selected = b['refs'][-1]  # Historical speaker binding appended its inferred reply last.
    recipient = r['resolution'].get('recipient')
    target = {'agent': 'self_agent', 'all': 'group', None: 'unknown' if b.get('relation') == 'uncertain' else None}.get(recipient, 'human')
    return selected == gold['antecedent_id'], target == gold['target'] and recipient == gold['recipient']


def score(label, rows, gold):
    print(label)
    assert [r['id'] for r in rows] == [g['id'] for g in gold]
    for mode in ('raw', 'reconciled'):
        grades_by_row = [grades(g, r[mode], r[f'{mode}_recipient']) if r['status'] == 'valid' else (False,) * 3 for g, r in zip(gold, rows)]
        positive = [ok[2] for g, ok in zip(gold, grades_by_row) if g['interaction_id']]
        print(mode, 'antecedent, recipient, interaction+receipt (positive rows), all:',
              f'{sum(x[0] for x in grades_by_row)}/{len(rows)}', f'{sum(x[1] for x in grades_by_row)}/{len(rows)}',
              f'{sum(positive)}/{len(positive)}', f'{sum(all(x) for x in grades_by_row)}/{len(rows)}')
    print('missing/invalid', [r['id'] for r in rows if r['status'] != 'valid'])
    for r, g in zip(rows, gold):
        print(r['id'], 'gold', g['antecedent_id'], g['target'], 'selected', r['raw'].get('antecedent_id'), r['raw'].get('target'))


def timing(label, rows):
    times = sorted(r['duration_us'] / 1000 for r in rows)
    p95 = times[math.ceil(.95 * len(times)) - 1]
    print(label, 'min/median/p95/max ms:', *(round(v, 2) for v in (times[0], statistics.median(times), p95, times[-1])))


regression = [regression_gold(r['id']) for r in results[:8]]
score('regression', results[:8], regression)
score('unseen', results[8:], fresh)
comparison = [baseline(g['id'], g) for g in regression]
print('saved speaker baseline antecedent, recipient:', *(f'{sum(bits)}/8' for bits in zip(*comparison)))
timing('direct all', results)
timing('direct regression', results[:8])
timing('direct unseen', results[8:])
timing('saved speaker same rows', [old[g['id']] for g in regression])
print('model-emitted refs rows:', sum(bool(r['model_emitted_refs']) for r in results))
print('QQ reconciliations:', [r['id'] for r in results if r['reconciled_by']])

context_ledger = here / 'source-context.predictions.jsonl'
if context_ledger.exists():
    context_bytes = verified(here / 'source-context.freeze.json', '50df9fd937940a0fcb1bf749723a3a8a140504e2cb591da57fc54d4bd1835640')
    context = json.loads(context_bytes)
    pre, *treatment = read(context_ledger, 'a7dd6da4850f8e8f46698d13f85e58d42f70db0ce798ac903e16a9919e39a544')
    assert pre['freeze_sha256'] == hashlib.sha256(context_bytes).hexdigest()
    assert pre['destination_sha256'] == context['destination_sha256'] == freeze['destination_sha256']
    assert context['input_sha256'] == freeze['unseen_input_sha256']
    assert context['gold_sha256'] == freeze['unseen_gold_commitment_sha256']
    assert [(r['id'], r['payload_sha256']) for r in treatment] == [(r['id'], r['payload_sha256']) for r in context['rows']]
    assert [(r['id'], r['payload_sha256']) for r in results[8:]] == [(r['id'], r['baseline_payload_sha256']) for r in context['rows']]
    assert all(r['requests'] == 1 and r['http_status'] == 200 for r in treatment)
    score('source context', treatment, fresh)

    def full_correct(rows):
        return {r['id'] for r, g in zip(rows, fresh) if r['status'] == 'valid' and all(grades(g, r['raw'], r['raw_recipient']))}

    def full_pairs(correct):
        return {g['pair_id'] for g in fresh if all(o['id'] in correct for o in fresh if o['pair_id'] == g['pair_id'])}

    before, after = full_correct(results[8:]), full_correct(treatment)
    new_pairs = full_pairs(after) - full_pairs(before)
    lost = before - after
    false_bot = [r['id'] for r, g in zip(treatment, fresh) if g['target'] == 'human' and (r['raw'].get('interaction_id') or r['raw'].get('receipt_id'))]
    print('new full pairs', sorted(new_pairs), 'lost baseline-correct rows', sorted(lost), 'human rows with a bot binding', false_bot)
    print('acceptance:', 'pass' if len(new_pairs) >= 2 and not lost and not false_bot else 'fail')
