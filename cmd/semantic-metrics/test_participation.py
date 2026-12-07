import unittest

from participation import evaluate, natural_routing


class ParticipationEvaluationTests(unittest.TestCase):
    def test_bound_turn_and_receipt_require_separate_evidence(self):
        inputs = {'case': {'candidates': [{'id': 'c', 'source_id': 'question', 'reply_id': 'answer'}]}}
        gold = {'case': {'target': 'self_agent', 'focusCandidateId': 'c', 'expectedAction': 'reply',
                         'acceptableReplyPaths': ['ordinary'], 'explicitReplyTo': 'answer'}}
        predictions = {'case': {'runId': 'run', 'variant': 'E3', 'status': 'complete', 'action': 'reply',
                                'target': 'self_agent', 'relation': 'same_speaker_continuation',
                                'focusCandidateId': 'c', 'boundSourceId': 'question', 'boundReplyId': 'another',
                                'evidenceMessageIds': ['question', 'answer'], 'quotedMessageIds': ['answer'],
                                'replyPath': 'ordinary', 'deliveredReply': True}}
        report = evaluate(inputs, gold, predictions, {})
        metrics = report['overall']['participation']
        self.assertEqual(metrics['bound_turn']['numerator'], 0)
        self.assertEqual(metrics['bound_turn']['observed'], 1)
        for name in ('relation', 'evidence', 'quote', 'reply_path', 'action'):
            self.assertEqual(metrics[name]['numerator'], 1)
        self.assertEqual(metrics['qq_receipt']['missing'], 1)
        self.assertNotIn('qq_receipt_correct', report['rows'][0]['scores'])
        delivery = {'runId': 'run', 'deliveredReply': True, 'requestEvidence': {
            'runId': 'run', 'requestId': 'case', 'auditRef': '0' * 32, 'delivery': 'sent', 'receiptId': 'qq-1'}}
        confirmed = evaluate(inputs, gold, predictions, {'case': delivery})
        self.assertEqual(confirmed['overall']['participation']['qq_receipt']['numerator'], 1)
        with self.assertRaisesRegex(ValueError, 'different run'):
            evaluate(inputs, gold, predictions, {'case': {**delivery, 'runId': 'other'}})


    def test_natural_gate_requires_labeled_real_holdout_and_complete_decisions(self):
        inputs, gold, predictions = {}, {}, {}
        for i in range(100):
            key = str(i)
            inputs[key] = dict(source='real', split='holdout', group='g', segment='a', speaker='p', message=key)
            gold[key] = dict(expectedOutput=dict(cases=['continuation', 'summon'], participation='must_reply'))
            predictions[key] = dict(runId='run', revision='candidate', observationKind='model_rerun',
                                    action='reply' if i < 98 else 'silent', firstDecisionLatencyMs=i,
                                    decisionLatencyMs=i + 10, deliveredReply=True)
        inputs['incident'] = dict(inputs['0'], split='incident', segment='b', message='diagnostic')
        inputs['unlabeled'] = dict(inputs['0'], message='unlabeled', speaker='q')
        report = natural_routing(inputs, gold, predictions, {})['strata'][0]
        self.assertEqual(report['metrics']['continuation']['status'], 'pass')
        self.assertEqual(report['metrics']['summon']['status'], 'fail')
        self.assertEqual(report['metrics']['human_directed']['value'], None)
        self.assertEqual(report['people'], 2)
        self.assertEqual(report['missingLabel'], 1)
        self.assertEqual(report['receipts']['unknown'], 101)
        self.assertEqual(report['latencies']['firstDecisionMs']['p95'], 94)
        self.assertEqual(report['latencies']['firstQQReceiptMs']['p50'], None)
        del predictions['99']
        report = natural_routing(inputs, gold, predictions, {})['strata'][0]
        self.assertEqual(report['metrics']['continuation']['status'], 'insufficient')
        self.assertEqual(report['metrics']['continuation']['missingDecision'], 1)
        inputs['incident']['segment'] = 'a'
        with self.assertRaisesRegex(ValueError, 'multiple cohorts'):
            natural_routing(inputs, gold, predictions, {})


if __name__ == '__main__':
    unittest.main()
