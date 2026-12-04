import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from subprocess import CompletedProcess

import acceptance as a


class AcceptanceTest(unittest.TestCase):
    def test_synthetic_manifest_cannot_pass(self):
        with tempfile.TemporaryDirectory() as d:
            path = Path(d)/'gold'
            path.write_text('{"id":"one","source":"synthetic","split":"regression"}\n')
            with patch('acceptance.subprocess.run', return_value=CompletedProcess([],0)):
                with self.assertRaisesRegex(a.Insufficient,'real/holdout'):
                    a.acceptance(path,path,path,path,path)

    def test_real_mode_and_identity(self):
        digest = hashlib.sha256(b'dataset').hexdigest()
        gold = {i:dict(id=i,source='real',split='holdout') for i in ('a','b')}
        fields = dict(datasetSHA256=digest, destinationSHA256='e'*64, revision='b'*40, dirty='false',
                      mode='model', policy='combined', variant='E4', model='example', provider='example',
                      prompt='v3', promptHash='f'*64, startedAt='2026-01-01T00:00:00Z',
                      runId='12345678-1111-4111-8111-111111111111',requests=1,httpStatus=200,payloadSHA256='e'*64)
        runs = {k:dict(**v,**fields) for k,v in gold.items()}
        self.assertEqual(a.version(gold,runs,digest)['runId'],fields['runId'])
        for key,value in [('dirty','true'),('mode','stub'),('runId','mixed'),('datasetSHA256','x'*64),('source','synthetic')]:
            with self.subTest(key=key), self.assertRaises(a.Insufficient):
                a.version(gold,{**runs,'b':{**runs['b'],key:value}},digest)

    def test_g6_requires_same_run_outcome(self):
        key='b'*32
        frozen=dict(id=key,source='real',split='holdout',expectedOutput=dict(participation='must_reply',continuation=True),
                    requestEvidence=dict(arrivalEvidence='a'*32,g6=dict(requestId=key,source='real',split='holdout',eligibleAtArrival=True,deadlineMs=1000)))
        audit=dict(requestId=key,runId='candidate',auditRef='c'*32,state='terminal',decision='silent',observedMs=1100,revoked=False,delivery='none')
        observation=dict(requestEvidence=audit,action='silent',state='terminal',deliveredReply=False)
        out=json.loads(a.g6_rows({key:frozen},{key:observation},'candidate'))
        self.assertIs(out['eligibleAtArrival'],True)
        for override in [dict(deliveredReply=True),dict(action='reply'),dict(requestEvidence={**audit,'runId':'other'})]:
            with self.subTest(override=override), self.assertRaises(a.Insufficient):
                a.g6_rows({key:frozen},{key:{**observation,**override}},'candidate')

    def test_g4_distinguishes_role_recipient_decision_and_delivery(self):
        gold = {str(i): dict(source='real', split='holdout', input=dict(messages=[dict(sender='a'), dict(sender='b')]),
                             expectedOutput=dict(acceptableTargets=['human'], acceptableActions=['silent'],
                                                 expectedRecipient='a')) for i in range(300)}
        candidate = {key: dict(status='complete', target='human', recipient='a', action='silent',
                               deliveredReply=False) for key in gold}
        def checks():
            return a.assess(gold, candidate, candidate, 3)
        for name in ('G4.recipient', 'G4.falseReplyDecision', 'G4.falseReply'):
            self.assertEqual(checks()[name]['state'], 'PASS')
        for key in list(gold)[:10]:
            candidate[key].update(recipient='b', action='reply')
        self.assertEqual(checks()['G4.recipient']['state'], 'FAIL')
        self.assertEqual(checks()['G4.falseReplyDecision']['state'], 'FAIL')
        self.assertEqual(checks()['G4.falseReply']['state'], 'PASS')
        candidate['0'].pop('action')
        self.assertEqual(checks()['G4.falseReplyDecision']['state'], 'INSUFFICIENT')
        for item in gold.values():
            item['expectedOutput'].pop('expectedRecipient')
        self.assertEqual(checks()['G4.recipient']['state'], 'INSUFFICIENT')

    def test_missing_metrics_never_pass(self):
        gold={'a':dict(id='a',source='real',split='holdout',expectedOutput={'acceptableTargets':['human'],'acceptableActions':['silent']})}
        rows={'a':dict(id='a',status='complete',target='human',action='silent')}
        checks=a.assess(gold,rows,rows,3)
        for name in ('G1.focus','G2.intervention','G3.focus','G3b.pairs','G4.falseReply','G5.summon','G6','G8.costRatio'):
            self.assertEqual(checks[name]['state'],'INSUFFICIENT',name)


if __name__=='__main__':
    unittest.main()
