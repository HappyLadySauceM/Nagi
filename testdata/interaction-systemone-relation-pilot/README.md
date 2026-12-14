# SystemOne Interaction-first pilot

`e8b8534` supplies the actual `BuildRelationShadowInput` and `ResolveRelationShadow` implementation. The synthetic `syn-01`–`syn-04` histories come from the existing interaction regression set. The pilot reconstructs synthetic, owner-scoped completed-turn snapshots with synthetic receipt IDs and projects the same structured QQ reply facts the production builder consumes. It derives human alternatives from every visible prior message by another human in each window. No gold labels, pair metadata, or assigned human threads enter the model request. The only model question offers two or three predeclared relationship options, including abstention. Granular relation labels and action ability are outside this measurement.

This differs from the eight-window SystemOne run that picked `human` for every row and cited current-only evidence on bot-directed rows, and from the 144-way joint trial that combined three outputs and permitted contradictions. It also differs from that trial's three-option candidate-only ablation, which kept 13 other questions and omitted a human relationship anchor. The experiment therefore tests a new bounded relationship representation. See the prior results in [the evaluation log](https://github.com/HappyLadySauceM/Nagi/blob/521d1ac/docs/v3-evaluation.md).

## Results

| Row | Frozen gold recipient / context | SystemOne choice | Resolver output | Historical V3 target | Pilot ms |
|---|---|---|---|---|---:|
| syn-01 | Bot clarification, explicit reply to `m2` | Bot turn `m2` | Bot | Human | 274.826 |
| syn-02 | Human anchor `m3`, explicit reply | Bot turn `m2` | `insufficient_evidence` | Human | 206.546 |
| syn-03 | Bot invitation `m3`, implicit reply | Bot turn `m3` | Bot | Human | 211.611 |
| syn-04 | Human offer `m3`, implicit reply | Bot turn `m2` | Bot | Human | 297.136 |

All four requests returned HTTP 200 with a valid categorical choice. Compared on recipient class with the historical V3 rows joined by ID, the pilot corrected 2 rows and regressed 2 rows, with accuracy 2/4 in each run and both sides correct on 0/2 pairs in each. The resolver rejected the explicit wrong selection on syn-02. It bound the implicit wrong selection on syn-04, leaving a false bot binding on 1/2 human rows. Two of the four options yielded the correct recipient and expected evidence binding. The selected options carry trigger, source and reply aliases for both bot-directed rows (2/2). Neither of the two human rows selected its human anchor (0/2). All four selected labels expand to include the trigger (4/4). These references are option metadata checked by the resolver. The API returned a category without separate evidence citations.

Observed pilot median was 243.219 ms and nearest-rank p95 was 297.136 ms (maximum of four). Historical V3 on the same four rows had median 304 ms and p95 311 ms. Input tokens were 1,655 vs. 8,953 historically, with output token usage unreported in both. The observed SystemOne timing was below 1.5 s. The small sample and incorrect bindings leave production direct-decision feasibility unproven. The clock covers the SystemOne request and response parsing, with projection already complete. It excludes history retrieval, policy execution and delivery. The historical comparison spans separate runs, so observed latency differences do not isolate the prompt effect.

## Artifacts

- [Freeze](freeze.json) was committed as `f5f877683b070f32d5e83ae3c29f03f93994d466` before transport. SHA-256 `ec2f81fbc14d53d558e6d2205eb6f7a4793bc6a6d201fd3530860f0c1b2ac4e7` includes gold and per-row wire hashes. The [payloads](payloads.jsonl) contain only synthetic fixture state and scoring instructions.
- [Live ledger](results.jsonl) SHA-256 `5eba92142c32086b2ba89aceba591ba86ba40cfa575fc721e6a5161298be5acf`. Four sequential requests, one per row, zero retries and zero QQ actions. The same designated endpoint hash appears in the historical ledger.
- Historical V3 ledger SHA-256 `7e091096d7105559e0aba6a2af0dfd0a49667d31b809e802e3d57ca8aaf55912`. [Gold](../../cmd/nagi-eval/testdata/interaction-regression-v1/synthetic-gold.jsonl) and [input fixtures](../../cmd/nagi-eval/testdata/interaction-regression-v1/synthetic-inputs.jsonl) remain separate.

`go test ./internal/intent/infrastructure -run '^TestInteractionSystemOnePilot$' -count=1` checks the committed wire freeze locally without dispatch. Authorized live mode requires `NAGI_SYSTEMONE_RELATION_LIVE=1` and `NAGI_SYSTEMONE_RELATION_CREDENTIAL_FILE` set to the path of the designated configuration file.
