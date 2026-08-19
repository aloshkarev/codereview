# Models

crev talks to an OpenAI-compatible Chat Completions endpoint (`llm.base_url`,
typically vLLM). Role profiles live under `llm.roles`. Temperature 0 and a
fixed seed (default 1) keep a given prompt byte-stable on a deterministic
backend.

There is no evaluation corpus. The assignments below are starting points
for local models in the size class the default config already names, not
measured quality.

## Structured-output tiers (as implemented)

`internal/llm` walks tiers from `llm.structured_output` until one is
accepted or `extract` runs. Successful completions increment
`Usage.CompletionsByTier`.

| Config value / tier | Wire format | When |
| --- | --- | --- |
| `json_schema` (default start) | `response_format.type=json_schema` with `strict: true` | OpenAI-style servers. |
| `vllm_structured_outputs` | top-level `structured_outputs.json` (the schema) | vLLM extra body; `guided_*` was removed in vLLM 0.12.0 and is not sent. |
| `none` as **starting** mode | neither field | Skip constrained tiers; go straight to extract. |
| `extract` (always last) | unconstrained completion; JSON parsed out of the text | Used when constrained tiers are unsupported or when start is `none`. Schema is still validated client-side. |

Fallback rules:

- HTTP **unknown parameter** for `response_format` / `structured_outputs`
  (or equivalent) marks that tier failed for the process and tries the
  next tier, including extract.
- HTTP **400/422 schema compilation** (the server understood the field
  and rejected the schema) **does not** fall through. The call fails
  closed so a bad schema cannot silently become free-form text.
- If start is `json_schema` and the server supports none of the
  constrained fields, the client still attempts **extract**. If extract
  cannot parse/validate JSON, the `Complete` call fails; the review pass
  records `schema_invalid` / `error` and the run is degraded, not a
  clean empty review.
- `structured_output: none` never sends the constrained fields. There is
  no retry of json_schema after that.

`TierExtract` findings get `review.verify.unconstrained_floor` (default
0.8) on top of `min_confidence`. Set the floor to `0` to disable that
extra gate.

Client HTTP: `max_retries` default 2. First unreachable dial
circuit-breaks. 408 is not retried. 5xx/429 after connect still retry.

## Role-to-model assignment

Default model for every role in `config.Default()` is
`Qwen2.5-Coder-14B-Instruct`. Replace the `model:` strings with whatever
vLLM is serving (`GET {base_url}/models`).

Suggested splits when you have more than one local model. These are
operator choices, not benchmark winners.

### GLM 5.2 (one model for all roles)

Use the same served name for every role. Keep `temperature: 0` and
`seed: 1`. Start with `structured_output: json_schema`; if GLM's
OpenAI layer rejects `json_schema`, the client falls through to
`vllm_structured_outputs` then extract.

Give `review` and `architecture` the larger `max_tokens` (4096);
`triage` can stay at 1024; `critic` and `summary` at 2048.

### Qwen3 8B–27B on vLLM

| Role | Size | Why |
| --- | --- | --- |
| `triage` | 8B | Cheap, bounded JSON, high volume. |
| `review` | 14B–27B | Main findings. |
| `critic` | 14B–27B, **not the same replica if you can avoid it** | Adversarial; a copy of the reviewer is weaker but still useful. |
| `architecture` | 14B–27B | One pass per MR, needs callers from the index. |
| `summary` | 8B | Short prose; `summary_llm: false` skips this call. |

vLLM: start at `json_schema`. Recent vLLM accepts it; older builds
unknown-parameter into `structured_outputs.json`. Do not set
`guided_json`.

### DeepSeek 4 on vLLM

Same role table as Qwen3. If the server only returns unconstrained JSON,
set `llm.structured_output: none` so you do not spend two failing
constrained round-trips per call, and raise `review.verify.unconstrained_floor`
(or `review.min_confidence`) rather than pretending the output was
schema-bound.

## Tuning false positives versus recall

There is no measured operating point. Change one knob at a time.

Too many findings (noise):

1. Raise `review.min_confidence` (default 0.6) or `CREV_REVIEW_MIN_CONFIDENCE`.
2. Leave `review.critic_enabled: true`. Set `review.verify.keep_on_unusable: false`
   only if you prefer dropping findings when the critic is down (that
   also marks degraded unless the critic actually runs).
3. Raise `review.verify.unconstrained_floor` if logs show `tier=extract`.
4. Cap with `review.max_findings_total` / `max_findings_per_file` (this
   withholds verified findings; Markdown/SAST say so).
5. Disable a noisy class: `review.triage.classes.performance.enabled: false`
   or `review.packs.performance.enabled: false` (these are not the same;
   see [configuration.md](configuration.md)).

Too few findings (misses):

1. Lower `review.min_confidence` (explicit `0` on the verify overlay is
   a real floor of zero, not “use the default”).
2. Do not disable the critic until you have looked at refute reasons;
   `critic_enabled: false` increases recall and noise together.
3. `consult_model: false` on triage is deterministic and will miss the
   uncertain-class path (error-handling present-but-not-swallowed,
   exported bodies with callers).
4. Check doctor/logs: skipped analyzers, `TierExtract`, degraded critic,
   `max_files_reviewed` / `max_hunk_lines` cuts, and `max_passes` drops
   (visible in Markdown, not a failed gate).

`fail_on` (default `critical`) is the CI/commit gate, not a filter on
what is published. Published findings can be below the gate; the job
still exits 0 if the run is complete and not degraded.
