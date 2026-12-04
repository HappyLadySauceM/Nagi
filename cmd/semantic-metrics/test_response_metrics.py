import tempfile
import unittest
from pathlib import Path

from dialogue import evaluate
from dialogue_shadow import evaluate_shadow, load_events
from score import load


FIXTURES = Path(__file__).resolve().parent.parent / 'nagi-eval/testdata/interaction-regression-v1'


class ResponseMetrics(unittest.TestCase):
    def setUp(self):
        self.inputs = load(FIXTURES / 'synthetic-inputs.jsonl')[0]
        self.gold = load(FIXTURES / 'synthetic-gold.jsonl')[0]

    def test_authored_support_and_scored_missing(self):
        r = evaluate(self.inputs, self.gold, {})['responseMetrics']['overall']
        self.assertEqual(r['referenceCounts']['rows'], 18)
        self.assertEqual(r['referenceCounts']['priorContext'], dict(plainConfirmedReply=1, invitedConfirmedReply=7, standaloneNoEdge=1))
        self.assertEqual(r['requiredTopicSwitch']['semantic']['denominator'], 3)
        plain = r['requiredContinuationsWithoutInvitation']['decision']
        self.assertEqual((plain['numerator'], plain['denominator'], plain['missing']), (0, 1, 1))
        self.assertGreater(plain['wilson95'][1], 0)
        foreign = r['foreignFalseReply']['delivered']
        self.assertEqual((foreign['eligible'], foreign['denominator'], foreign['missing']), (4, 0, 4))
        self.assertIsNone(foreign['value'])
        self.assertIsNone(foreign['wilson95'])

    def test_invitation_metadata_conflict_and_selected_gold_edge(self):
        self.gold['syn-11']['invitationType'] = 'invitation'
        self.inputs['syn-13']['state']['candidates'].reverse()
        r = evaluate(self.inputs, self.gold, {})['responseMetrics']['overall']
        self.assertEqual(r['referenceCounts']['priorContext'], dict(unknown=1, invitedConfirmedReply=7, standaloneNoEdge=1))
        self.assertEqual(r['requiredContinuationsWithoutInvitation']['semantic']['denominator'], 0)
        self.assertEqual(r['requiredContinuations']['semantic']['denominator'], 8)

    def test_source_split_pairs_sessions_and_unavailable_foreign(self):
        self.gold['syn-01']['split'] = 'holdout'
        self.gold['syn-11']['split'] = 'holdout'
        self.gold['syn-02']['split'] = 'tuning'
        self.inputs['syn-02']['source'] = self.gold['syn-02']['source'] = 'reconstructed'
        predictions = {'syn-02': dict(conversationId=self.gold['syn-02']['conversationId'], status='complete', action='silent')}
        result = evaluate(self.inputs, self.gold, predictions)
        strata = {(r['source'], r['split']): r for r in result['responseMetrics']['strata']}
        self.assertEqual(result['sameTextPairs']['denominator'], 5)
        self.assertEqual(result['multiTurnSessions']['denominator'], 1)
        self.assertEqual(strata['synthetic', 'holdout']['requiredContinuationsWithoutInvitation']['semantic']['denominator'], 1)
        self.assertEqual(strata['reconstructed', 'tuning']['foreignFalseReply']['decision']['fullCohortValue'], 0)
        self.assertIsNone(result['responseMetrics']['overall']['foreignFalseReply']['decision']['fullCohortValue'])
        predictions['syn-02']['source'] = 'synthetic'
        with self.assertRaisesRegex(ValueError, 'inconsistent source'):
            evaluate(self.inputs, self.gold, predictions)

    def test_confirmed_foreign_reply_and_required_response(self):
        def reply(key):
            return dict(conversationId=self.gold[key]['conversationId'], status='complete', action='reply', deliveredReply=True,
                        requestEvidence=dict(runId='run', requestId=key, auditRef='a'*32, delivery='sent', receiptId=key))
        predictions = {key: reply(key) for key in ('syn-02', 'syn-11')}
        r = evaluate(self.inputs, self.gold, predictions)['responseMetrics']['overall']
        self.assertEqual(r['requiredContinuationsWithoutInvitation']['delivered']['numerator'], 1)
        self.assertEqual(r['requiredContinuationsWithoutInvitation']['semantic']['missing'], 1)
        self.assertEqual(r['foreignFalseReply']['delivered']['numerator'], 1)
        self.assertIsNone(r['foreignFalseReply']['delivered']['fullCohortValue'])

    def test_shadow_action_evidence_timeout_abstention_and_anchor(self):
        ids = ('syn-01', 'syn-02')
        inputs = {key: self.inputs[key] for key in ids}
        gold = {
            'syn-01': dict(relation='answer', anchor='m2', recipient='agent', topic='same_topic', action='reply', pair='p', arm='agent'),
            'syn-02': dict(relation='switch_recipient', anchor='m3', recipient='member_2', topic='same_topic', action='silent', pair='p', arm='human'),
        }
        turns = {'syn-01': dict(turns=[dict(source='m1', reply='m2', synthetic_receipt='synthetic-receipt-syn-01-m2')])}
        digests = dict.fromkeys(ids, 'b'*64)
        def event(status, action, candidate=None, recipient=None):
            return dict(input_sha256='b'*64, gold_sha256='b'*64, request_sha256='c'*64, delivery=None,
                        shadow_action=action, model_result=dict(status=status, candidate=candidate,
                        resolution=dict(status='bound' if recipient else 'no_recipient', recipient=recipient)))
        candidate = dict(relation='answer', topic_relation='same_topic', interaction_id='i1', refs=['m1', 'm2', 'm4'])
        events = {'syn-01': event('BOUND', 'reply', candidate, 'agent'), 'syn-02': event('UNCERTAIN', 'silent')}
        def score():
            return evaluate_shadow(inputs, gold, events, turns, input_digests=digests,
                                   gold_digests=digests)['responseMetrics']['overall']
        r = score()
        self.assertEqual(r['requiredContinuations']['semantic']['numerator'], 1)
        self.assertEqual(r['requiredContinuations']['decision']['numerator'], 1)
        self.assertEqual(r['requiredContinuations']['delivered']['missing'], 1)
        self.assertEqual(r['foreignFalseReply']['decision']['missing'], 1)
        self.assertIsNone(r['foreignFalseReply']['decision']['value'])
        self.assertEqual(r['sameTextPairs']['missing'], 1)
        candidate['refs'].remove('m1')
        self.assertEqual(score()['requiredContinuations']['semantic']['numerator'], 0)
        events['syn-01'] = event('TIMEOUT', None)
        self.assertEqual(score()['requiredContinuations']['decision']['missing'], 1)
        events['syn-01']['delivery'] = 'sent'
        with self.assertRaisesRegex(ValueError, 'cannot carry delivery'):
            score()
        events['syn-01']['delivery'] = None
        events['syn-01']['gold_sha256'] = 'wrong'
        with self.assertRaisesRegex(ValueError, 'digest mismatch'):
            score()

    def test_shadow_loads_only_result_rows(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'events.jsonl'
            path.write_text('{"event":"preflight"}\n{"event":"attempt","id":"a"}\n'
                            '{"event":"row","id":"a"}\n{"event":"summary"}\n')
            self.assertEqual(load_events(path)[0], {'a': dict(event='row', id='a')})
