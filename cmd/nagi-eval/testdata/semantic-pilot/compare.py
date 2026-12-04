import argparse
import json
import sys
from collections import defaultdict
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "semantic-metrics"))
from score import ACTION, TARGET, LEGACY_TARGET, TARGET_LABEL_VERSION, gold_target


def text(value):
    return isinstance(value, str) and bool(value.strip())


def read_rows(path, gold=False):
    rows = {}
    with path.open(encoding="utf-8") as stream:
        for number, line in enumerate(stream, 1):
            try:
                row = json.loads(line)
            except ValueError as exc:
                raise ValueError(f"{path}:{number}: invalid JSON") from exc
            if not isinstance(row, dict) or not text(row.get("id")):
                raise ValueError(f"{path}:{number}: missing id")
            item = row["id"]
            if item in rows:
                raise ValueError(f"{path}:{number}: duplicate id {item}")
            for key in (("pairId",) if gold else ("target", "action")):
                if not text(row.get(key)):
                    raise ValueError(f"{path}:{number}: missing {key}")
            if gold:
                for key in ("acceptableTargets", "acceptableActions"):
                    values = row.get(key)
                    if not isinstance(values, list) or not values or not all(map(text, values)):
                        raise ValueError(f"{path}:{number}: expected nonempty {key} array")
            rows[item] = row
    return rows


def compare(gold, predictions):
    extras = predictions.keys() - gold.keys()
    if extras:
        raise ValueError("unexpected prediction ids: " + ", ".join(sorted(extras)))
    pairs = defaultdict(list)
    for item, label in gold.items():
        if (not all(v in TARGET + [LEGACY_TARGET] for v in label["acceptableTargets"]) or
                not all(v in ACTION for v in label["acceptableActions"])):
            raise ValueError(f"invalid labels for {item}")
        pairs[label["pairId"]].append(item)
    for pair, members in pairs.items():
        if len(members) != 2:
            raise ValueError(f"gold pair {pair} contains {len(members)} rows, expected 2")

    target_hits, action_hits = set(), set()
    for item, actual in predictions.items():
        if actual["target"] in TARGET and actual["target"] in map(gold_target, gold[item]["acceptableTargets"]):
            target_hits.add(item)
        if actual["action"] in gold[item]["acceptableActions"]:
            action_hits.add(item)
    both = target_hits & action_hits
    pair_hits = {pair for pair, members in pairs.items() if both.issuperset(members)}
    missing = sorted(gold.keys() - predictions.keys())
    for name, hits, expected in (("target", target_hits, gold), ("action", action_hits, gold),
                                 ("both", both, gold), ("pair_both_sides", pair_hits, pairs)):
        total = len(expected)
        rate = f"{len(hits) / total:.2%}" if total else "N/A"
        print(f"{name}: {len(hits)}/{total} ({rate})  missed_ids={json.dumps(sorted(expected.keys() - hits))}")
    print(f"coverage: {len(predictions)}/{len(gold)}  missing_ids={json.dumps(missing)}")
    print(f"evidence: synthetic pilot only (target labels: {TARGET_LABEL_VERSION})")
    if missing or not gold:
        print("INSUFFICIENT: incomplete prediction coverage or empty gold")
        return 3
    return 0


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Compare independent semantic pilot predictions against paired gold.")
    parser.add_argument("gold", type=Path)
    parser.add_argument("predictions", type=Path)
    args = parser.parse_args()
    try:
        sys.exit(compare(read_rows(args.gold, gold=True), read_rows(args.predictions)))
    except (OSError, ValueError) as error:
        sys.exit(str(error))
