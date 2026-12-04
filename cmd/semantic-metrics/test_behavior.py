import unittest

from behavior import report


class BehaviorScores(unittest.TestCase):
    def test_boundary_receipt_and_fragment_coverage(self):
        gold = {'x': dict(group='g', conversation='c', latencyClass='non_wait', deliveryClass='ordinary_text',
                          expectedOutput=dict(expectedFocusId='f',requiredFragmentIds=['m1','m2'],
                                              waitOutcome='unanswered',participation='must_reply',allowProactive=True,
                                              observeWindowMs=[10,20],summon='effective',forbiddenOutcomes=['cross_topic']))}
        ev = {'x':dict(action='reply', selectedFocusId='f',generationEvidenceIds=['m1'], deliveredReply=True,
                       deliveredMs=10,humanValid=True, observedOutcomes=['cross_topic'], requests=1,costUSD=.1,
                       decisionLatencyMs=4, deliveryLatencyMs=9)}
        output = report(gold,ev,{})
        cluster = output['clusters'][0]
        self.assertEqual((cluster['group'],cluster['conversation']),('g','c'))
        result = cluster['candidate']['metrics']
        for name in ['G1.focus','G2.intervention','G5.summon','G7.violation']:
            self.assertEqual(result[name]['fullCohortValue'], 1)
        for name in ['G1b.fragments','G2b.early']:
            self.assertEqual(result[name]['fullCohortValue'], 0)
        self.assertIsNone(cluster['delta']['G1.focus'])
        self.assertEqual(cluster['baseline']['metrics']['G1.focus']['missing'], 1)
        self.assertIsNone(cluster['costRatio'])
        self.assertEqual(cluster['candidate']['G8']['decisionLatencyMs']['p95'], 4)
        ev['x']['deliveredMs'] = 9
        self.assertEqual(report(gold,ev)['overall']['candidate']['metrics']['G2b.early']['value'], 1)

    def test_missing_cost_and_silent_outcomes(self):
        gold = {k:dict(deliveryClass='ordinary_text', expectedOutput=dict(summon='mention_only',waitOutcome='resolved',
                        acceptableActions=['silent'])) for k in 'ab'}
        e = {'a':dict(deliveredReply=False, costUSD=0, requests=0)}
        c = report(gold,e)['overall']['candidate']
        for name in ['G2b.redundant','G5.falseReply']:
            self.assertEqual(c['metrics'][name]['value'],0)
            self.assertEqual(c['metrics'][name]['missing'],1)
            self.assertIsNone(c['metrics'][name]['fullCohortValue'])
        self.assertEqual(c['G8']['costUSD']['observedSum'],0)
        self.assertIsNone(c['G8']['costUSD']['per100'])
        self.assertIsNone(c['G8']['deliveryLatencyMs']['p95'])
        e['a']['deliveryLatencyMs'] = 0
        with self.assertRaisesRegex(ValueError,'confirmed'):
            report(gold,e)

    def test_clustered_paired_delta(self):
        gold = {k: dict(source='synthetic', split='holdout', group='small' if k=='a' else 'large',
                        conversation=k, expectedOutput=dict(expectedFocusId='f')) for k in 'abcd'}
        c = {k: dict(selectedFocusId='f' if k=='a' else '') for k in gold}
        b = {k: dict(selectedFocusId='' if k=='a' else 'f') for k in gold}
        def cohort():
            r = report(gold,c,b)['pairedBootstrap'][0]
            return r['unit'], r['metrics']['G1.focus']
        unit, observed = cohort()
        self.assertEqual(unit,'group')
        self.assertEqual(observed, dict(status='estimated', eligible=4, paired=4, pairedClusters=2,
                                        delta=-0.5, interval95=[-1,1]))
        gold = dict(reversed(gold.items()))
        self.assertEqual(cohort()[1], observed)
        gold['a'].pop('group')
        self.assertEqual(cohort()[1]['status'], 'missing_cluster_id')
        for row in gold.values():
            row.pop('group', None)
        self.assertEqual(cohort()[0], 'conversation')
        self.assertEqual(cohort()[1]['pairedClusters'], 4)
        del b['d']
        incomplete = cohort()[1]
        self.assertEqual((incomplete['paired'],incomplete['eligible'],incomplete['interval95']), (3,4,None))
        for row in gold.values():
            del row['source']
        self.assertIsNone(cohort()[0])

    def test_single_group_and_separate_sources(self):
        gold = {s:dict(source=s,split='regression',group='g',expectedOutput=dict(expectedFocusId='f'))
                for s in ('real','synthetic')}
        pred = {k:dict(selectedFocusId='f') for k in gold}
        result = report(gold,pred,pred)['pairedBootstrap']
        self.assertEqual({r['source'] for r in result},set(gold))
        for cohort in result:
            self.assertEqual(cohort['metrics']['G1.focus']['status'], 'insufficient_clusters')
            self.assertIsNone(cohort['metrics']['G1.focus']['interval95'])
            self.assertEqual(cohort['metrics']['G5.summon']['status'], 'no_eligible')
