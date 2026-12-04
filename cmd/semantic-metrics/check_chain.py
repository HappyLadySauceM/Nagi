"""从仓库根目录执行 python3 cmd/semantic-metrics/check_chain.py /path/to/clean/nagi-eval。"""
import hashlib
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
import secrets
from pathlib import Path
import subprocess
import sys
import tempfile
from threading import Thread


class Model(BaseHTTPRequestHandler):
    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        assert not self.headers.get('Authorization')
        prompt = json.dumps(request['messages'])
        assert all(field not in prompt for field in ('acceptableTargets', 'expectedRecipient', 'expressionFamily'))
        answer = dict(primary_scene='A01', target='unknown', focus_relation='none',
                      message_state='complete', control='none', confidence=0.8, already_resolved=0)
        if 'intent-semantic-v3' in prompt:
            answer.update(schema_version='intent-semantic-v3', speech_act='question', focus_candidate_id='',
                          response_need='unknown', topic_relation='unknown', resolution='unknown',
                          incremental_value='unknown', evidence_message_ids=['m'])
        body = json.dumps({'choices':[{'message':{'content':json.dumps(answer)}}]}).encode()
        self.send_response(200)
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass


def run(binary, directory, endpoint):
    def cli(*args, data=None, codes=(0,), env=None):
        result = subprocess.run([binary, *args], input=data, capture_output=True, timeout=20, env=env)
        if result.returncode not in codes:
            raise RuntimeError(f'{args[0]} exited {result.returncode}: {result.stderr.decode().strip()}')
        return result.stdout

    source = dict(authorized=True, botId=1, request='request', group='group', conversation='episode',
                  messages=['origin'], source='synthetic', split='regression', expressionFamily='demo',
                  labelVersion='v1', arrivedAt='2026-01-01T00:00:00Z', observedAt='2026-01-01T00:00:01Z',
                  deadlineMs=1000, eligibleAtArrival=True, arrivalEvidence='evidence', revoked=False,
                  state='wait', decision='wait', delivery='none', expectedOutput=dict(participation='must_reply',continuation=True))
    prepared = cli('evidence','prepare','v1',data=json.dumps(source).encode(),
                   env={**os.environ, 'NAGI_EVAL_HMAC_KEY':secrets.token_hex(32)})
    evidence = json.loads(prepared)
    assert len(evidence['id']) == 32 and evidence['source'] == source['source'] and evidence['split'] == source['split']
    assert evidence['group'] != source['group'] and evidence['conversation'] != source['conversation']
    cli('freeze',data=prepared)
    g6 = json.loads(cli('evidence','g6',data=prepared))
    assert g6['requestId'] == evidence['id'] and g6['source'] == evidence['source'] and g6['split'] == evidence['split']
    dataset = directory/'gold'
    manifest = directory/'manifest'
    rows = []
    for i, split in enumerate(('regression', 'holdout'), 1):
        key = str(i)*32
        rows.append(dict(id=key, group=key, conversation=key, expressionFamily='family'+str(i),
                         source='synthetic', split=split, aliasVersion='v1', labelVersion='v1',
                         input=dict(id=key, triggerId='m', decisionAtMs=1,
                                    messages=[dict(id='m',sender='alias',text='synthetic '+str(i),atMs=0)]),
                         expectedOutput=dict(acceptableTargets=['unknown'],expectedRecipient='unknown',acceptableActions=['silent'])))
    dataset.write_bytes(b''.join((json.dumps(r)+'\n').encode() for r in rows))
    manifest.write_bytes(cli('freeze', data=dataset.read_bytes()))
    digest = hashlib.sha256(dataset.read_bytes()).hexdigest()
    batches = []
    for variant in ('E0','E2'):
        pred = directory/(variant+'.jsonl')
        metrics = directory/(variant+'.json')
        pred.write_bytes(cli('experiment','--mode','stub','--variant',variant,'--model','test',
                             '--endpoint',endpoint,'--max-requests','1','--dataset-file',dataset,
                             '--manifest',manifest,'--approved-dataset-sha256',digest,codes=(1,)))
        output = [json.loads(line) for line in pred.read_bytes().splitlines()]
        assert [(r['id'],r['source'],r['split']) for r in output] == [(r['id'],r['source'],r['split']) for r in rows]
        assert output[1]['status']=='budget_skipped' and output[0]['target']=='unknown', output
        if variant=='E2':
            assert output[0]['status']=='policy_unavailable', output
        metrics.write_bytes(subprocess.check_output([sys.executable, str(Path(__file__).with_name('score.py')),
                                                     '--predictions',pred,'--gold',dataset]))
        report = json.loads(metrics.read_bytes())
        assert [r['scores']['target_correct'] for r in report['rows']] == [1,0]
        assert [r['scores']['recipient_correct'] for r in report['rows']] == [0,0]
        assert report['targetLabelVersion'] == 'nagi-target-v2'
        assert report['goldSHA256']==digest and report['predictionsSHA256']==hashlib.sha256(pred.read_bytes()).hexdigest()
        batches.append((pred,metrics))
    def publish(pred, metrics, codes):
        return cli('publish','--dataset','chain','--dataset-file',dataset,'--manifest',manifest,
                   '--predictions',pred,'--metrics',metrics,codes=codes)
    for pred, metrics in batches:
        summary = publish(pred,metrics,(0,)).decode()
        assert 'items=2' in summary and 'scores=6' in summary, summary
    publish(batches[0][0],batches[1][1],(1,))
    print('E0 and E2 passed: 2 strata, gold unknown and skipped prediction, 6 item scores per run; cross-run report rejected')


if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as d, HTTPServer(('127.0.0.1',0),Model) as server:
        Thread(target=server.serve_forever,daemon=True).start()
        try:
            run(sys.argv[1],Path(d),'http://127.0.0.1:'+str(server.server_port))
        finally:
            server.shutdown()
