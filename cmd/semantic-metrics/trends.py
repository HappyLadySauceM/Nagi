import argparse
from collections import defaultdict
from datetime import datetime
import json
from pathlib import Path
import sys

from behavior import summarize
from score import TARGET_LABEL_VERSION, evaluate, load, rate


VERSION = ('runId', 'startedAt', 'revision', 'dirty', 'variant', 'model', 'mode', 'provider', 'policy')


def trend(gold, digest, paths):
    runs = []
    seen = set()
    for path in paths:
        predictions, prediction_digest = load(path)
        if not predictions or predictions.keys() != gold.keys():
            raise ValueError('each run must cover exactly the frozen cohort')
        first = next(iter(predictions.values()))
        version = {k: first.get(k) for k in VERSION}
        if not all(version.values()) or version['runId'] in seen:
            raise ValueError('missing version or duplicate run ID')
        seen.add(version['runId'])
        strata = defaultdict(list)
        for key, p in predictions.items():
            g = gold[key]
            if p.get('datasetSHA256') != digest or any(p.get(k) != v for k, v in version.items()):
                raise ValueError('dataset or run version mismatch')
            if any(p.get(k) != g.get(k) or not g.get(k) for k in ('source','split')):
                raise ValueError('source or split mismatch')
            strata[(g['source'], g['split'])].append((key, g))
        series = []
        for (source, split), items in sorted(strata.items()):
            subset = {key: predictions[key] for key, _ in items}
            semantic = evaluate(dict(items), subset, None)
            stats = summarize(items, subset)
            labels = {}
            for dim in ('focus', 'target', 'action'):
                values = [r['scores'][dim + '_correct'] for r in semantic['rows'] if dim + '_correct' in r['scores']]
                labels[dim] = dict(**rate(sum(values), len(values)), unlabelled=len(items)-len(values))
            summary = semantic['overall']
            series.append(dict(source=source, split=split, count=len(items), status=summary['status'],
                               semantic=labels, focusMacroF1=summary['focus']['macro']['f1'],
                               targetMacroF1=summary['target']['macro']['f1'], recipient=summary['recipient'],
                               pairs=summary['pairs'], foreignDirected=summary['foreignDirected'],
                               usage=stats['G8']))
        runs.append(dict(**version, predictionsSHA256=prediction_digest, strata=series))
    def instant(run):
        time = datetime.fromisoformat(run['startedAt'].replace('Z','+00:00'))
        if time.utcoffset() is None:
            raise ValueError('run timestamp needs a time zone')
        return time.timestamp(), run['runId']
    return dict(targetLabelVersion=TARGET_LABEL_VERSION, datasetSHA256=digest, runs=sorted(runs,key=instant))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Compare frozen experiment runs by version, time and partition')
    parser.add_argument('--gold', required=True, type=Path)
    parser.add_argument('predictions', nargs='+', type=Path)
    args = parser.parse_args()
    try:
        print(json.dumps(trend(*load(args.gold), args.predictions), allow_nan=False))
    except (ValueError, OSError) as exc:
        sys.exit(str(exc))
