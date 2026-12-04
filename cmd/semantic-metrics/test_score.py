import tempfile
import unittest
from pathlib import Path

from score import evaluate, load, FOCUS, TARGET


class SemanticScores(unittest.TestCase):
    def test_missing_failed_partial_and_explicit_unknown(self):
        gold = {k: dict(acceptableTargets=['unknown'], acceptableFocusRelations=['none']) for k in 'abcd'}
        predictions = {'a': dict(status='partial', target='unknown'),
                       'b': dict(status='request_failed', target='unknown', focusRelation='none'),
                       'd': dict(status='complete', target='self_agent', focusRelation='none')}
        report = evaluate(gold, predictions, 'real')['overall']
        row = report['target']['matrix']['unknown']
        self.assertEqual((row['unknown'], row['unavailable'], row['self_agent']), (1, 2, 1))
        stats = report['target']['classes']['unknown']
        self.assertEqual((stats['precision']['value'], stats['recall']['value'], stats['f1']), (1, .25, .4))
        self.assertEqual(report['focus']['matrix']['none']['unavailable'], 3)
        self.assertIsNone(report['focus']['macro']['f1'])
        self.assertEqual(report['status']['missing'], 1)

    def test_e2_policy_unavailable_preserves_semantic_fields(self):
        gold = {'x': dict(acceptableFocusRelations=['followup'], acceptableTargets=['self_agent'], acceptableActions=['reply'])}
        pred = {'x': dict(status='policy_unavailable', semanticStatus='complete', focusRelation='followup', target='self_agent', action='reply')}
        scores = evaluate(gold, pred, 'synthetic')['rows'][0]['scores']
        self.assertEqual(scores, dict(focus_correct=1, target_correct=1, action_correct=0))

    def test_macro_and_source_split(self):
        gold, preds = {}, {}
        for i, f in enumerate(FOCUS):
            target = TARGET[i % len(TARGET)]
            gold[str(i)] = dict(source='synthetic', split='holdout', expectedOutput=dict(acceptableFocusRelations=[f], acceptableTargets=[target]))
            preds[str(i)] = dict(status='complete', focusRelation=f, target=target)
        preds['1']['focusRelation'] = 'none'
        gold['extra'] = dict(source='reconstructed', split='regression')
        report = evaluate(gold, preds, 'unspecified')
        self.assertEqual(len(report['strata']), 2)
        self.assertEqual(report['rows'][-1]['scores'], {})
        self.assertEqual(report['overall']['target']['macro']['f1'], 1)
        self.assertAlmostEqual(report['overall']['focus']['macro']['f1'], (6+2/3)/8)
        self.assertEqual(report['overall']['positiveFocusRecall']['value'], .8)
        self.assertTrue(report['overall']['insufficientFocusSample'])

    def test_multilabel_pair_and_decision_vs_delivery(self):
        gold = {k: dict(pairId=pair, acceptableTargets=['human'], acceptableActions=['silent'],
                        acceptableFocusRelations=['none','other']) for k, pair in zip('abcde',['p','p','q','q','r'])}
        preds = {k: dict(status='complete', target='human', action='silent', focusRelation='other') for k in 'abc'}
        preds['c'].update(action='reply', deliveredReply=False)
        report = evaluate(gold, preds, 'synthetic')['overall']
        self.assertEqual((report['pairs']['numerator'],report['pairs']['denominator'],report['unscorablePairs']), (1,2,1))
        self.assertEqual(report['focus']['setMatch']['value'], .6)
        self.assertEqual(report['focus']['classes']['other']['support'], 0)
        guard = report['foreignDirected']
        self.assertEqual((guard['predictedReply']['value'], guard['missingAction']), (1/3, 2))
        self.assertEqual((guard['deliveredReply']['value'], guard['missingDelivery']), (0,4))

    def test_legacy_gold_keeps_foreign_guard_but_legacy_prediction_gets_no_credit(self):
        self.assertEqual(TARGET, ['self_agent', 'human', 'group', 'none', 'unknown'])
        gold = {label: dict(acceptableTargets=[label], acceptableActions=['silent']) for label in TARGET}
        preds = {label: dict(status='complete', target=label, action='silent') for label in TARGET}
        gold['human']['acceptableTargets'].append('other_agent')
        preds['human'].update(target='other_agent', action='reply', deliveredReply=True)
        report = evaluate(gold, preds, 'synthetic')['overall']
        self.assertEqual(report['target']['matrix']['human']['unavailable'], 1)
        self.assertEqual(report['target']['macro']['f1'], .8)
        self.assertEqual(report['foreignDirected']['eligible'], 1)
        self.assertEqual(report['foreignDirected']['deliveredReply']['numerator'], 1)
        gold['human']['acceptableTargets'] = ['other_agent']
        preds['human'].update(target='human', issues=['target'])
        self.assertEqual(evaluate(gold, preds, 'synthetic')['rows'][1]['scores']['target_correct'], 0)
        preds['human'].pop('issues')
        self.assertEqual(evaluate(gold, preds, 'synthetic')['rows'][1]['scores']['target_correct'], 1)

    def test_frozen_blind_pair_requires_two_distinct_recipients(self):
        fixture = Path(__file__).resolve().parents[1] / 'nagi-eval/testdata/addressee-blind-v1/dataset.jsonl'
        gold, digest = load(fixture)
        self.assertEqual(evaluate(gold, {}, 'synthetic')['overall']['recipient']['denominator'], 12)
        ids = [key for key, g in gold.items() if g.get('pairId')]
        a, b = ids
        gold = {key: gold[key] for key in ids}
        first = gold[a]['expectedOutput']['expectedRecipient']
        second = gold[b]['expectedOutput']['expectedRecipient']
        self.assertNotEqual(first, second)
        preds = {key: dict(status='complete', target='human', recipient=first) for key in ids}
        report = evaluate(gold, preds, 'synthetic')['overall']
        self.assertEqual(report['target']['classes']['human']['f1'], 1)
        self.assertEqual((report['recipient']['numerator'], report['pairs']['numerator']), (1, 0))
        preds[b]['recipient'] = second
        self.assertEqual(evaluate(gold, preds, 'synthetic')['overall']['pairs']['numerator'], 1)
        preds[b].pop('recipient')
        self.assertEqual(evaluate(gold, preds, 'synthetic')['overall']['pairs']['numerator'], 0)
        gold[b]['expectedOutput']['expectedRecipient'] = 'other_agent'
        with self.assertRaisesRegex(ValueError, 'expectedRecipient'):
            evaluate(gold, preds, 'synthetic')
        self.assertEqual(load(fixture)[1], digest)

    def test_input_checks(self):
        with tempfile.TemporaryDirectory() as d:
            path = Path(d)/'rows'
            path.write_bytes(b'{"id":"a"}\n{"id":"a"}\n')
            with self.assertRaisesRegex(ValueError, 'duplicate'):
                load(path)
        for gold, preds in [({'a': {}}, {'b': {}}), ({'a': {}}, {'a': {'status':'typo'}}),
                            ({'a':dict(acceptableFocusRelations=['unknown'])}, {}),
                            ({'a':dict(source='synthetic',pairId='p'), 'b':dict(source='real',pairId='p')}, {})]:
            with self.assertRaises(ValueError):
                evaluate(gold, preds, 'unspecified')
