import unittest

from participation import evaluate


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


if __name__ == '__main__':
    unittest.main()
