import sys
import unittest
from pathlib import Path
from unittest.mock import patch

import acceptance
import e4


class WorkerLedgerTest(unittest.TestCase):
    def setUp(self):
        self.secret = b'x' * 32
        self.item = e4.alias(self.secret, 'logical-request', 11, 'origin:2')
        self.frozen = dict(id=self.item, conversation=e4.alias(self.secret, 'conversation', 11, 'conv'),
                           source='synthetic', split='regression', inboundCount=1,
                           expectedOutput=dict(participation='must_reply', continuation=True),
                           requestEvidence=dict(arrivalEvidence='a'*32, g6=dict(requestId=self.item,
                           source='synthetic',split='regression',eligibleAtArrival=True,deadlineMs=1500)))
        self.trace = dict(id=self.item, runId='batch', traceId='1'*32, decisionRunId='decision',
                          auditRunId='audit', variant='E4', execution='worker', source='synthetic',
                          split='regression', model='fixture', provider='fixture')
        outbound = dict(claim='claim',bot=11,conversation='conv',run='job-21',slot='final',
                        targetKind='group',targetId=17,status='sent',platformId=555,
                        settledAt='2026-10-11T10:00:01Z')
        self.ledger = dict(job=21, bot=11, origin=2, conversation='conv', auditRunId='audit',
                           decisionRunId='decision', traceId='1'*32, decision='reply', model='fixture',
                           provider='fixture',semanticStatus='complete',target='self_agent',focusRelation='followup',
                           arrival='2026-10-11T10:00:00Z', observedAt='2026-10-11T10:00:02Z',
                           decisionMs=30,decisionCount=1,lastRequests=1,decisionClaim='claim',jobState='done',waitState='done',outbox=[outbound])

    def project(self, **kwargs):
        return e4.project(self.frozen, self.trace, dict(self.ledger, **kwargs), self.secret)

    def test_confirmation_enters_acceptance_g6(self):
        self.trace['review'] = dict(requestId=self.item, auditRef=self.trace['traceId'], humanValid=True,
                                    revoked=False,duplicateReply=False,actualTarget='b'*32,actualTopic='c'*32)
        row = self.project()
        self.assertTrue(row['deliveredReply'])
        self.assertEqual(row['deliveryLatencyMs'], 1000)
        self.assertIn(b'"delivery": "sent"', acceptance.g6_rows({self.item:self.frozen}, {self.item:row}, 'batch'))

    def test_dialogue_reads_model_slot_and_receipt_independently(self):
        with patch.object(sys, 'path', [str(Path(__file__).resolve().parents[1] / 'semantic-metrics'), *sys.path]):
            import dialogue
        state = dict(self_sender='agent', trigger_id='m3', candidates=[dict(id='f1', source_id='m1', reply_id='m2')],
                     messages=[dict(id='m1', sender='u', bot=False), dict(id='m2', sender='agent', bot=True),
                               dict(id='m3', sender='u', bot=False, text='new question')])
        inputs = {self.item: dict(conversationId=self.frozen['conversation'], state=state)}
        gold = {self.item: dict(conversationId=self.frozen['conversation'], explicitReplyTo='', focusCandidateId='f1',
                                target='self_agent', focusRelation='followup', topicSwitch=True)}
        row = self.project(focusCandidateId='f1', selectedFocusId='')
        self.assertEqual(row['selectedFocusId'], '')
        self.assertEqual(dialogue.evaluate(inputs, gold, {self.item:row})['edge']['inferred']['numerator'], 1)
        self.assertTrue(dialogue.confirmed_turn(self.item, row, set()))
        row = self.project(issues=['focus_candidate_id'])
        self.assertNotIn('selectedFocusId', row)
        self.assertEqual(dialogue.evaluate(inputs, gold, {self.item:row})['edge']['inferred']['missing'], 1)
        for key in ('conversationId', 'recipient', 'focusCandidateId', 'selectedFocusId', 'issues'):
            with self.subTest(key=key), self.assertRaisesRegex(ValueError, 'ledger-owned'):
                e4.project(self.frozen, dict(self.trace, **{key:'invented'}), self.ledger, self.secret)

    def test_legacy_target_is_preserved_for_independent_scoring(self):
        row = self.project(target='other_agent')
        self.assertEqual(row['target'], 'other_agent')
        self.assertNotIn('recipient', row)
        gold = {self.item: dict(acceptableTargets=['human'], acceptableActions=['silent'])}
        report = acceptance.score.evaluate(gold, {self.item: row}, 'synthetic')
        self.assertEqual(report['rows'][0]['scores']['target_correct'], 0)
        self.assertEqual(report['overall']['foreignDirected']['deliveredReply']['numerator'], 1)

    def test_recipient_observation_requires_same_run_and_visible_alias(self):
        self.frozen['input'] = dict(messages=[dict(sender='member_1'), dict(sender='member_2')])
        observed = dict(requestId=self.item, auditRef=self.trace['traceId'], runId='batch', recipient='member_2')
        self.trace['recipientObservation'] = observed
        self.assertEqual(self.project(target='human')['recipient'], 'member_2')
        for field, value in [('requestId', 'wrong'), ('auditRef', 'wrong'), ('runId', 'wrong'),
                             ('recipient', 'other_agent'), ('recipient', 'missing')]:
            self.trace['recipientObservation'] = dict(observed, **{field:value})
            with self.subTest(field=field), self.assertRaisesRegex(ValueError, 'recipient'):
                self.project(target='human')
        self.trace['recipientObservation'] = observed
        with self.assertRaisesRegex(ValueError, 'recipient'):
            self.project(target='other_agent')

    def test_projects_only_ordered_request_local_window_aliases(self):
        self.assertNotIn('semanticV3Window', self.project())
        window = dict(schema_version='intent-semantic-v3', outcome='answered', trigger_id='m12',
                      truncated=False, candidates=[], text='private trigger text')
        self.assertEqual(self.project(semanticV3Window=window)['semanticV3Window']['candidates'], [])
        candidates = [dict(id='f2', source_id='m9', reply_id='m10'),
                      dict(id='f1', source_id='m9', reply_id='m11')]
        window['candidates'] = [dict(c, platform_id='private id') for c in candidates]
        expected = dict(window, candidates=candidates)
        expected.pop('text')
        self.assertEqual(self.project(semanticV3Window=window)['semanticV3Window'], expected)
        for changes in (dict(schema_version='other'), dict(outcome='other'), dict(truncated=0),
                        dict(trigger_id='private id'), dict(candidates=None),
                        dict(candidates=[dict(id='f2', source_id='m10', reply_id='m9')]),
                        dict(candidates=[dict(id='f2', source_id='42', reply_id='m10')]),
                        dict(candidates=[candidates[0], candidates[0]])):
            with self.subTest(changes=changes), self.assertRaisesRegex(ValueError, 'ledger window'):
                self.project(semanticV3Window=dict(window, **changes))
        self.trace['semanticV3Window'] = window
        with self.assertRaisesRegex(ValueError, 'ledger-owned'):
            self.project()

    def test_validates_ledger_issues_without_conflating_empty_and_missing(self):
        self.assertNotIn('issues', self.project())
        self.assertEqual(self.project(issues=[])['issues'], [])
        for malformed in (None, False, '', {}, 'focus_candidate_id', {'target': True}, [None], ['target', 1], [['target']]):
            with self.subTest(issues=malformed), self.assertRaisesRegex(ValueError, 'invalid ledger issues'):
                self.project(issues=malformed)

    def test_uncalled_model_fields_are_absent_from_projected_decision(self):
        for key in ('target', 'focusRelation'):
            del self.ledger[key]
        row = self.project(semanticStatus='skipped', lastRequests=0, selectedFocusId='f2')
        self.assertTrue({'target', 'focusRelation', 'focusCandidateId', 'issues'}.isdisjoint(row))
        self.assertEqual((row['status'], row['action'], row['selectedFocusId']), ('skipped', 'reply', 'f2'))

    def test_ambiguous_outbound_and_open_wait(self):
        for patch in ({'claim':'other'}, {'run':'job-22'}, {'platformId':None}, {'status':'unknown'}, {'slot':'part'}):
            with self.subTest(patch=patch):
                row = self.project(outbox=[dict(self.ledger['outbox'][0], **patch)])
                self.assertNotIn('deliveredReply',row)
                self.assertEqual(row['requestEvidence']['delivery'],'unknown')
        self.assertNotIn('deliveredReply',self.project(outbox=2*self.ledger['outbox']))
        self.assertEqual(self.project(decision='defer', jobState='pending', waitState='open', outbox=[])['state'],'wait')
        silent = self.project(decision='silent',outbox=[])
        self.assertIs(silent['deliveredReply'],False)
        self.assertNotIn('humanValid',silent)

    def test_tool_confirmation_is_independent_of_g8_delivery_and_human_review(self):
        event = '11111111-1111-4111-8111-111111111111'
        outbound = dict(self.ledger['outbox'][0], slot='explicit:v1:'+'a'*64,
                        toolAuditEventId=event, platformId=-555)
        self.frozen['deliveryClass'] = 'ordinary_text'
        row = self.project(outbox=[outbound])
        self.assertIs(row['deliveredReply'], True)
        self.assertEqual(row['deliveredMs'], 1000)
        self.assertEqual(row['toolAuditRef'], e4.alias(self.secret,'tool-audit-event',11,event))
        self.assertEqual(row['requestEvidence']['receiptId'], e4.alias(self.secret,'receipt',11,'onebot/group/17/-555'))
        for field in ('deliveryLatencyMs','deliveryClass','humanValid'):
            self.assertNotIn(field, row)
        self.assertNotIn('humanValid', row['requestEvidence'])
        self.trace['review'] = dict(requestId=self.item, auditRef=self.trace['traceId'], humanValid=False)
        self.assertIs(self.project(outbox=[outbound])['requestEvidence']['humanValid'], False)
        for change in (dict(status='unknown'), dict(toolAuditEventId=None), dict(toolAuditEventId='guess'),
                       dict(slot='explicit:consent:v1:'+'a'*64), dict(claim='other'), dict(platformId=0),
                       dict(settledAt='2026-10-11T10:00:03Z')):
            with self.subTest(change=change):
                if 'settledAt' in change:
                    with self.assertRaisesRegex(ValueError, 'receipt after observation'):
                        self.project(outbox=[dict(outbound, **change)])
                else:
                    self.assertEqual(self.project(outbox=[dict(outbound, **change)])['requestEvidence']['delivery'], 'unknown')
        self.assertEqual(self.project(outbox=[dict(outbound, status='failed')])['requestEvidence']['delivery'], 'failed')
        self.assertEqual(self.project(outbox=[outbound, outbound])['requestEvidence']['delivery'], 'unknown')
        with self.assertRaisesRegex(ValueError, 'ledger-owned'):
            e4.project(self.frozen, dict(self.trace, toolAuditRef=event), self.ledger, self.secret)

    def test_single_audited_skip_has_zero_dispatch_and_usage(self):
        skip = dict(semanticStatus='skipped', skipReason='observe_only', lastRequests=0,
                    decision='silent', outbox=[], target=None, focusRelation=None)
        row = self.project(**skip)
        self.assertEqual([row[k] for k in ('requests','inputTokens','outputTokens','costUSD')], [0]*4)
        self.assertEqual(row['skipReason'], 'observe_only')
        self.assertNotIn('httpStatus', row)
        self.assertNotIn('costUSD', self.project(**dict(skip, decisionCount=2)))
        self.assertNotIn('costUSD', self.project(**dict(skip, unknownRequests=1)))
        self.trace['httpStatus'] = 200
        with self.assertRaisesRegex(ValueError, 'HTTP evidence'):
            self.project(**skip)

    def test_refuses_wrong_run_or_projected_delivery(self):
        for patch in ({'traceId':'e'*32},{'decisionRunId':'other'},{'auditRunId':'other'},{'origin':5}):
            with self.subTest(patch=patch), self.assertRaises(ValueError):
                self.project(**patch)
        for patch in ({'variant':'E2'},{'execution':'replay'},{'deliveredReply':True},{'requests':2},{'review':{'auditRef':'other'}}):
            with self.subTest(patch=patch), self.assertRaises(ValueError):
                e4.project(self.frozen,dict(self.trace,**patch),self.ledger,self.secret)


if __name__ == '__main__':
    unittest.main()
