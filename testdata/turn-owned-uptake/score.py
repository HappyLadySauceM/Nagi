"""Validate the one-shot ledger and score all six seen windows offline."""
import hashlib
import json
import statistics
from pathlib import Path

here = Path(__file__).resolve().parent
archive = here.with_name('turn-link-v1')


def load(path, digest=None):
    raw = path.read_bytes()
    if digest:
        assert hashlib.sha256(raw).hexdigest() == digest, path.name
    return [json.loads(line) for line in raw.splitlines()]


freeze_bytes = (here / 'freeze.json').read_bytes()
freeze = json.loads(freeze_bytes)
gold = load(archive / 'unseen-gold.jsonl', freeze['gold_sha256'])
old = load(archive / 'predictions.jsonl', '542b21d00ac91b8196e839eaf687b7024595b5b6c8e74e37940c57c32a0fe910')[9:]
context = load(archive / 'source-context.predictions.jsonl', 'a7dd6da4850f8e8f46698d13f85e58d42f70db0ce798ac903e16a9919e39a544')[1:]
pre, *events = load(here / 'results.jsonl')
assert pre['event'] == 'preflight'
assert pre['freeze_sha256'] == hashlib.sha256(freeze_bytes).hexdigest()
assert pre['destination_sha256'] == freeze['destination_sha256']
rows = [r for r in events if r['event'] == 'row']
assert len(rows) == len(gold) == len(old) == len(context) == len(freeze['rows']) == 6
assert [r['id'] for r in rows] == [r['id'] for r in gold] == [r['id'] for r in old] == [r['id'] for r in context]
assert [(r['id'], r['payload_sha256']) for r in rows] == [(r['id'], r['payload_sha256']) for r in freeze['rows']]
assert [r['payload_sha256'] for r in old] == [r['baseline_payload_sha256'] for r in freeze['rows']]
assert all(r['requests'] in (0, 1) for r in rows)
assert sum(r['requests'] for r in rows) <= freeze['max_requests'] == 6
expected = []
ordinal = 0
for r in rows:
    if r['requests'] == 1:
        ordinal += 1
        expected.append(('attempt', r['id'], ordinal, r['payload_sha256']))
    expected.append(('row', r['id'], None, r['payload_sha256']))
assert [(e['event'], e['id'], e.get('ordinal'), e['payload_sha256']) for e in events] == expected
ids = [r['provider_request_id'] for r in rows if r['provider_request_id']]
assert len(ids) == len(set(ids)), 'provider request IDs repeated'

for label, arm in [('direct', old), ('source-context', context), ('excerpts', rows)]:
    print(label)
    grade = []
    for g, r in zip(gold, arm):
        b = r['raw']
        valid = r['status'] == 'valid'
        assert not r['reconciled_by']
        antecedent = valid and b.get('antecedent_id') == g['antecedent_id']
        target = valid and b.get('target') == g['target'] and r['raw_recipient'] == g['recipient']
        binding = valid and b.get('interaction_id') == g['interaction_id'] and b.get('receipt_id') == g['receipt_id']
        grade.append((antecedent, target, binding, antecedent and target and binding))
        print(r['id'], r['status'], r['model_choice'], b.get('antecedent_id', '-'), b.get('target', '-'),
              b.get('interaction_id', '-'), b.get('receipt_id', '-'), r['duration_us'] / 1000)
    pairs = [p for p in ('a', 'b', 'c') if all(s[3] for s, g in zip(grade, gold) if g['pair_id'] == p)]
    wrong_human = [g['id'] for r, g in zip(arm, gold) if g['target'] == 'human' and r['raw'].get('interaction_id')]
    turns = [s[3] for s, g in zip(grade, gold) if g['interaction_id']]
    times = [r['duration_us'] / 1000 for r in arm if r['requests']]
    print('antecedent/target/full:', sum(s[0] for s in grade), sum(s[1] for s in grade), sum(s[3] for s in grade), '/6',
          'bot turn:', sum(turns), '/4', 'pairs:', pairs, 'human misbindings:', wrong_human)
    print('median/p95/max ms:', (statistics.median(times), max(times), max(times)) if times else 'unavailable')
    print('timeouts:', [r['id'] for r in arm if r['status'] == 'timeout'])
print('Attempted:', ordinal, 'HTTP 200:', sum(r['http_status'] == 200 for r in rows), 'provider IDs:', len(ids))
for field in ('input_tokens', 'output_tokens'):
    values = [r[field] for r in rows if r[field] is not None]
    print(field, len(values), '/6 reported, total', sum(values) if values else None)
