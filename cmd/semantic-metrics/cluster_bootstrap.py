import random
from collections import defaultdict


def paired_rate_delta(rows):
    blocks = defaultdict(list)
    paired = 0
    delta_sum = 0
    for cluster, candidate, baseline in rows:
        if candidate is None or baseline is None:
            continue
        paired += 1
        difference = int(candidate) - int(baseline)
        delta_sum += difference
        if cluster is not None:
            blocks[cluster].append(difference)
    result = dict(eligible=len(rows), paired=paired, pairedClusters=len(blocks), delta=None, interval95=None)
    if not rows:
        return dict(result, status='no_eligible')
    if paired != len(rows):
        return dict(result, status='incomplete_pairs')
    result['delta'] = delta_sum / paired
    if any(cluster is None for cluster, _, _ in rows):
        return dict(result, status='missing_cluster_id')
    if len(blocks) < 2:
        return dict(result, status='insufficient_clusters')
    totals = [(sum(blocks[k]), len(blocks[k])) for k in sorted(blocks)]
    rng = random.Random(0)
    draws = []
    for _ in range(2000):
        sample = rng.choices(totals, k=len(totals))
        numerator, denominator = map(sum, zip(*sample))
        draws.append(numerator / denominator)
    draws.sort()
    return dict(result, status='estimated', interval95=[draws[49], draws[1949]])
