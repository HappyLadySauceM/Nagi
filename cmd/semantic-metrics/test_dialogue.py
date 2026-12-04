import unittest

from dialogue import evaluate


class DialogueLinks(unittest.TestCase):
    def setUp(self):
        self.inputs, self.gold, self.pred = {}, {}, {}
        for key in ('a', 'b'):
            quote = 'm1' if key == 'a' else ''
            state = dict(self_sender='agent', messages=[dict(id='m0',sender='u',bot=False), dict(id='m1',bot=True,sender='agent'), dict(id='m2',sender='u',bot=False,text='same',reply_to=quote)],
                         trigger_id='m2', candidates=[dict(id='f',source_id='m0',reply_id='m1')])
            self.inputs[key] = dict(conversationId='c',state=state)
            self.gold[key] = dict(conversationId='c', explicitReplyTo=quote, focusCandidateId='f',
                                  target='self_agent', focusRelation='followup', topicSwitch=True, pairId='p', requiredTurn=True)
            self.pred[key] = dict(conversationId='c', status='partial', focusCandidateId='f', target='self_agent',
                                  focusRelation='followup', deliveredReply=True,runId='run',
                                  requestEvidence=dict(runId='run',requestId=key,auditRef=key*32,delivery='sent',receiptId='ack-'+key))

    def report(self):
        return evaluate(self.inputs, self.gold, self.pred)

    def test_confirmed_reply_and_joint_rates(self):
        r = self.report()
        for metric in [*r['edge'].values(),r['topicSwitch'],r['sameTextPairs'],r['multiTurnSessions']]:
            self.assertEqual(metric['value'], 1)
        del self.pred['b']['deliveredReply']
        self.assertEqual(self.report()['multiTurnSessions']['missing'], 1)
        self.pred['b']['target'] = 'human'
        self.assertEqual(self.report()['semanticInconsistency']['numerator'], 1)
        self.assertEqual(self.report()['topicSwitch']['value'], .5)
        self.assertEqual(self.report()['sameTextPairs']['value'], 0)

    def test_frozen_nonself_bot_flag_does_not_change_role_or_grant_target_credit(self):
        self.inputs['a']['state']['messages'][0]['bot'] = True
        self.inputs['a']['state']['messages'][-1]['bot'] = True
        self.assertEqual(self.report()['edge']['protocol']['numerator'], 1)
        self.gold['b'].update(target='other_agent', expectedAction='silent', requiredTurn=False)
        self.pred['b'].update(target='other_agent', action='reply')
        report = self.report()
        self.assertEqual(report['sameTextPairs']['numerator'], 0)
        self.assertEqual(report['sameTextPairs']['missing'], 1)
        self.assertEqual(report['responseMetrics']['overall']['foreignFalseReply']['decision']['numerator'], 1)

    def test_no_candidate_unavailable_and_clipped(self):
        key = 'a'
        self.inputs[key]['state']['candidates'] = []
        self.gold[key]['focusCandidateId'] = ''
        self.pred[key]['focusCandidateId'] = ''
        self.assertEqual(self.report()['edge']['protocol']['numerator'], 1)
        self.inputs[key]['state']['truncated'] = True
        self.assertEqual(self.report()['coverage']['clipped'], 1)
        self.assertEqual(self.report()['edge']['protocol']['missing'], 1)
        self.inputs[key]['state']['truncated'] = False
        self.pred[key]['focusCandidateId'] = 'unavailable'
        self.assertEqual(self.report()['edge']['protocol']['missing'], 1)
        self.assertEqual(self.report()['coverage']['noCandidates'], 1)

    def test_real_e4_requires_freeze_and_distinguishes_proven_empty(self):
        key = 'a'
        self.gold[key].update(source='real', focusCandidateId='')
        self.pred[key].update(variant='E4', focusCandidateId='')
        self.inputs[key]['state']['candidates'] = []
        with self.assertRaisesRegex(ValueError, 'independently frozen'):
            self.report()
        def frozen_report():
            return evaluate(self.inputs, self.gold, self.pred, frozen_inputs=True)
        report = frozen_report()
        self.assertEqual(report['classifierWindowCoverage'], {'missing': 1})
        self.assertEqual(report['edge']['protocol']['missing'], 1)
        exported = dict(schema_version='intent-semantic-v3', outcome='answered', trigger_id='m2',
                        truncated=False, candidates=[])
        self.pred[key]['semanticV3Window'] = exported
        report = frozen_report()
        self.assertEqual(report['classifierWindowCoverage'], {'answered': 1})
        self.assertEqual(report['edge']['protocol']['numerator'], 1)
        exported['outcome'] = 'dispatch_unknown'
        report = frozen_report()
        self.assertEqual(report['classifierWindowCoverage'], {'dispatch_unknown': 1})
        self.assertEqual(report['edge']['protocol']['missing'], 1)
        for field, value in (('trigger_id','m1'), ('truncated',True), ('candidates',None)):
            self.pred[key]['semanticV3Window'] = dict(exported, **{field:value})
            with self.subTest(field=field), self.assertRaisesRegex(ValueError, 'topology differs'):
                frozen_report()

    def test_compares_candidate_tuples_in_export_order(self):
        state = self.inputs['b']['state']
        state['candidates'].append(dict(id='f2', source_id='m0', reply_id='m1'))
        export = dict(schema_version='intent-semantic-v3', outcome='answered', trigger_id='m2',
                      truncated=False, candidates=list(reversed(state['candidates'])))
        self.pred['b']['semanticV3Window'] = export
        with self.assertRaisesRegex(ValueError, 'topology differs'):
            self.report()
        export['candidates'].reverse()
        self.assertEqual(self.report()['edge']['inferred']['numerator'], 1)
        export['candidates'][0] = dict(export['candidates'][0], reply_id='m0')
        with self.assertRaisesRegex(ValueError, 'topology differs'):
            self.report()

    def test_invalid_pair_and_later_reply(self):
        for g in self.gold.values():
            g['pairArm'] = 'duplicate'
        with self.assertRaisesRegex(ValueError, 'duplicate'):
            self.report()
        self.gold['b']['pairArm'] = 'different'
        self.inputs['b']['state']['messages'][-1]['text'] = 'different'
        with self.assertRaisesRegex(ValueError, 'texts'):
            self.report()
        self.inputs['a']['state']['messages'].reverse()
        with self.assertRaisesRegex(ValueError, 'prior reply'):
            self.report()

    def test_turn_receipt_binding(self):
        audit = self.pred['b']['requestEvidence']
        audit.pop('receiptId')
        self.assertEqual(self.report()['multiTurnSessions']['missing'], 1)
        audit['receiptId'] = 'ack-a'
        with self.assertRaisesRegex(ValueError, 'reused'):
            self.report()
        audit.update(receiptId='ack-b', requestId='a')
        with self.assertRaisesRegex(ValueError, 'request audit'):
            self.report()
        audit.update(requestId='b', runId='another')
        with self.assertRaisesRegex(ValueError, 'run IDs'):
            self.report()

    def test_source_owner_and_reply_sender(self):
        messages = self.inputs['a']['state']['messages']
        for row, value in ((messages[0], 'other-human'), (messages[1], 'other-bot')):
            original = row['sender']
            row['sender'] = value
            with self.assertRaisesRegex(ValueError, 'prior reply'):
                self.report()
            row['sender'] = original
