"""Shared dialogue rollups for legacy replay and relation shadow observations."""
from collections import Counter, defaultdict

from score import rate


def counts(values):
    missing = values.count(None)
    return dict(**rate(values.count(True), len(values)), observed=len(values)-missing, missing=missing)


def false_reply(values):
    observed = [value for value in values if value is not None]
    result = counts(observed)
    result.update(eligible=len(values), missing=len(values)-len(observed),
                  fullCohortValue=result['value'] if len(observed) == len(values) else None)
    return result


def cohort(key, gold, window, prediction):
    labels = []
    for field in ('source', 'split'):
        values = [row[field] for row in (gold, window, prediction) if field in row]
        if any(not isinstance(value, str) or not value.strip() or value != values[0] for value in values):
            raise ValueError(f'{key}: inconsistent {field}')
        labels.append(values[0] if values else 'unspecified')
    return tuple(labels)


def prior_context(has_edge, grounded, *invitation_types):
    if not has_edge:
        return 'standaloneNoEdge' if grounded else 'unknown'
    if not grounded:
        return 'unknown'
    kinds = set()
    for value in invitation_types:
        if value in ('none', 'general'):
            kinds.add('plainConfirmedReply')
        elif value in ('invitation', 'clarification', 'confirmation', 'material', 'choice'):
            kinds.add('invitedConfirmedReply')
        elif value not in (None, '', 'unknown', 'unavailable'):
            return 'unknown'
    return kinds.pop() if len(kinds) == 1 else 'unknown'


def summarize(rows):
    def outcomes(items):
        return {field: counts([row[field] for row in items]) for field in ('semantic', 'decision', 'delivered')}

    required = [row for row in rows if row['required']]
    continuations = [row for row in required if row['continuation']]
    foreign = [row for row in rows if row['foreign']]
    return dict(referenceCounts=dict(rows=len(rows), requiredReplies=len(required),
                                    foreignNoReply=len(foreign), observationStatus=Counter(row['status'] for row in rows),
                                    priorContext=dict(Counter(row['prior'] for row in required))),
                requiredReplies=outcomes(required),
                requiredContinuations=outcomes(continuations),
                requiredContinuationsWithoutInvitation=outcomes([row for row in continuations if row['prior']=='plainConfirmedReply']),
                requiredStandaloneNoEdge=outcomes([row for row in required if row['prior']=='standaloneNoEdge']),
                requiredTopicSwitch=outcomes([row for row in required if row['topic_switch']]),
                topicSwitchSemantic=counts([row['semantic'] for row in rows if row['topic_switch']]),
                foreignFalseReply={field: false_reply([row[field] for row in foreign])
                                   for field in ('decision', 'delivered')})


def report(rows):
    strata = defaultdict(list)
    for row in rows:
        strata[row['cohort']].append(row)
    return dict(overall=summarize(rows), strata=[dict(source=source, split=split, **summarize(items))
                                               for (source, split), items in sorted(strata.items())])
