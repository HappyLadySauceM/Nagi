# Capture a group trigger for relation shadow diagnostics

Build `go build -o /tmp/nagi-shadow-capture ./cmd/nagi-shadow-capture` before the trigger arrives. Supply a local PostgreSQL DSN in `NAGI_SHADOW_CAPTURE_DSN` and use a read-only database role. Invoke after the ordinary inbound message commits. `-row` takes the internal database row ID, while `-sender` takes the sender's QQ ID.

```sh
/tmp/nagi-shadow-capture -enable -bot 1 -group 2 \
  -conversation 6c04348a-b0da-43ff-a168-cbee59dda601 -sender 3 -row 4
```

The command writes one `RelationShadowInput` JSON value to stdout. Treat the output as group chat text. The callable Go equivalent is `shadowcapture.Capture`.

Capture requires explicit authorization for this invocation and a group-specific policy that already allowed storage and history reads when the message arrived. The capture uses the exact inbound row, up to 24 earlier ordinary rows from that account and group, and the trigger sender's confirmed interaction evidence. PostgreSQL supplies the time reference. A trigger older than 90 seconds or an interaction that was active at the trigger and has expired by the authorization recheck produces an error and no JSON. Policy and retention changes committed before the final check invalidate the result. These errors are missing evidence for evaluation.

This operator command is disabled by default. It has no HTTP route, migration, model call, or outbound action. The snapshot is a contemporaneous database read. PostgreSQL does not retain a versioned record of every later row edit or late interaction projection for historical reconstruction.

## Worker capture summaries

Set `observability.relation-shadow-capture.bot-id` and `observability.relation-shadow-capture.group-id` to the explicitly authorized test pair. The pair must also appear in the `SemanticV3Groups` diagnostics allowlist, and the worker must be recording traces. The allowlist governs capture authorization. Group participation decisions use the active conversation policy. Omitting the pair from either capture setting stops worker capture.

A successful worker commit can start a read-only capture with a 500 ms deadline. Each worker allows one in-flight capture and marks busy skips on the process span. The `nagi.intent.relation_shadow.capture` span is a child of that process span. Its `capture_delay_ms` measures time from persisted ingress to diagnostic start. The message offsets are relative to the triggering row. The worker exports only counts, offsets, gap and result (`captured`, `stale`, or `unavailable`) under both raw-content settings. The authorized database read uses the same policy and retention fence as the command and can miss late projections. The reply and its delivery have already completed before the diagnostic starts.
