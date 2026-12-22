# Evaluating evidence: `pgbot evaluate`

Every conclusion PGBot draws comes from one place, this engine. `pgbot evaluate` is that place
for programs: give it evidence, get the judgement. It needs no database, account, model key or
metrics server, and it is the same code behind `inspect`, `advise`, `analyze`, `workbook` and the
MCP server, so all of them agree.

```sh
pgbot evaluate --describe        # kinds of evaluation, versions, default thresholds
pgbot evaluate < requests.json   # one answer a line, in the order of the requests
```

A request and its answer:

```json
{"evaluate_schema_version": "1.0.0", "id": "a1", "kind": "analysis", "input": {}}
{"evaluate_schema_version": "1.0.0", "engine_version": "…", "id": "a1", "kind": "analysis", "kind_version": "…", "result": {}}
```

An answer holds a `result` or an `error`, never both. `error.code` is `invalid_input` or
`unsupported` (asking again will not help), or `internal`. The exit status is 0 only when every
request got a result.

## What you can rely on

- **The same request gets the same answer.** Nothing is read from the clock, the
  configuration, the network or the disk. The time is part of the evidence.
- **Missing is not zero.** Evidence that is absent gives no finding and is named, not guessed.
- **Nothing is remembered.** State that has to last is in the answer, for the caller to keep and
  hand back.
- **Versions.** The envelope and each kind have their own version. Within a major version fields
  are only added; ignore the ones you do not know. A request of another major version is refused.

## Kinds

| Kind | Answers |
|---|---|
| `analysis` | findings, the health score, advice and what could not be checked, from an inspection; the same document as `pgbot analyze --stdin` |
| `verify` | verdict and performance outcome of a tested change, from the timings and checks a runner recorded |
| `verify_plan` | the policy and sample sizes for such a test, to be fixed before measuring |
| `verify_request` | the request document that asks a runner to test a recommendation |

`pgbot evaluate --describe` is the complete list for the version you have.

## A verdict is not a policy

`verify` says whether a change is correct and how its speed changed, under criteria the
requester set beforehand. Whether a failed verdict blocks a pull request, and who hears about
it, is up to the caller.

## Shared examples

[`testdata/scenarios`](../testdata/scenarios) holds one request and the full answer for each
common situation: a healthy database, blocking, deadlocks, replication lag, missing permissions
and so on. If you build on this interface, run them through your own integration: the answers must
be equal.
