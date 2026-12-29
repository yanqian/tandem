# Tandem

**Two agents. One contract. Continuous delivery.**

Tandem is a local-first software engineering harness for implementing and independently verifying features. The design goal is to deliver ordinary features in under five minutes at P90 while keeping every required acceptance check.

**[M0 calibration complete](docs/benchmarks/M0-report.md)** · One isolated D04 development trial reached a verified local commit and receipt in **146.846 seconds**, including an interrupted delivery and recovery. All 63 external checks matched on the delivered commit. This single, prewarmed fixture cannot establish P90 or accuracy on new work.

## Getting started with an existing Go project

Run `tandem --project "$repo" onboard` to discover Go modules and commands without executing the project. Choose the entry point and exact editable files, preview the policy and confirm its digest. See [Go onboarding](docs/M17.md) for the complete workflow and supported checkout formats.

For a CLI feature that passes results between commands, start the contract interface with `[sequence]`. The verifier can feed one isolated command’s stdout into the next. See [multi-step verification](docs/M18.md) and the [hex example](runtime/examples/hex.yaml).

## Milestones 22–25 — Faster full checks and local edits

Self-hosting runs the core suite in separate sandboxes and checks each group against the Go test inventory. New projects can use `init --local-edits` to bind changes to the current file digest and exact source snippets. A repair uses the last checked candidate. Independent planning, durable tests, Full and final review still apply. The optional `--preserve-diagnostics` guard protects existing CLI diagnostic returns during self-hosting.

[Full verification](docs/M22.md) · [Local edits](docs/M23.md) · [Acceptance review](docs/M24.md) · [Ten new Go tasks](docs/M25.md) · [Results](docs/M25-report.md)

Nine of ten new HTTP tasks delivered verified local commits within five minutes. The observed P90 was **126.335 seconds** from confirmation, including the blocked task in the denominator. Every delivered commit passed external verification. On the full Tandem repository, three separate cold self-host checks took **67.43–73.69 seconds**.

## Milestones 19–21 — Developing Tandem with Tandem

An external controller keeps a verified version of Tandem outside the checkout. In self-host mode, Tandem can work on approved CLI and core files together. Tests that link either package run in isolation. A delivery remains local until a separate operator action, and selecting a new runtime requires a verified receipt and a full regression of that exact commit. A fresh clone starts the next generation.

Before coding, `plan` now shows which Go declarations, tests and entry points informed the proposed file scope. An independent reviewer checks the breakdown against the same frozen repository. The projection is bounded. Check the public contracts and file references before confirming a plan.

[Core package isolation](docs/M19.md) · [Build, promote and roll back](docs/M20.md) · [Repository-aware planning](docs/M21.md) · [Trial and timing (中文)](docs/M19-M21-report.md)

Try the read-only command developed in the two rounds from the repository root. It needs no initialization or subscription. The first invocation lists engineering constraint IDs in order. The second checks for an exact, case-sensitive match. Both keep requirement text out of the output.

```sh
(cd runtime && go run ./cmd/tandem constraints examples/inspect.yaml)
(cd runtime && go run ./cmd/tandem constraints examples/inspect.yaml --id EC02)
```

## Milestone 16 — Missing evidence and repair instructions

When the HTTP collector loses its input directory before observing a candidate, Tandem retries that check once. A second confirmed absence blocks delivery with a recorded `INCONCLUSIVE`. An assertion failure still requires evidence review. A missing reviewer response still counts as no verdict.

Public engineering constraints can carry stable IDs. A rejection can now point directly to a violated preservation rule, even when all the new feature's acceptance criteria pass. Repair requests contain public requirements and a verified source location. Hidden probes and reviewer explanations stay private.

[Contract format and recovery](docs/M16.md) · [M14 sample rerun](docs/M16-report.md) · [Repair trial](docs/M16-repair.md)

## Milestones 10–15 — From a request to a verified delivery

[Roadmap (中文)](docs/roadmap.md) · [Architecture](docs/architecture.md)

| Milestone | What you can do |
| --- | --- |
| [M10 · Go projects](docs/M10.md) | Enroll a trusted multi-module Go CLI, protect existing tests and verify every module offline. |
| [M11 · Self-hosting](docs/M11-report.md) | Run `tandem inspect CONTRACT.yaml` outside a project. Tandem implemented this command on its own M9 checkout. |
| [M12 · Recovery](docs/M12.md) | Check `recovery ID` and resume eligible work without discarding verified steps or a rejection. |
| [M13 · Background regression](docs/M13.md) | Run `regression-worker` separately. Require `release-check COMMIT` before publishing that exact commit. |
| [M14 · Acceptance accuracy](docs/M14-report.md) | Inspect the 30 blind trials, including five missing-evidence cases with no verdict. |
| [M15 · Feature Planning](docs/M15.md) | Run `plan REQUEST.txt`, review the independently checked contracts, then use `enqueue-plan PLAN_ID` to confirm the whole batch. |

Planning uses the current Codex subscription. Start from a clean, initialized project with a narrow write scope. The [worked example](docs/M15-report.md) follows one request through planning and execution. Source, transcripts, unredacted evidence and hidden checks remain outside this repository.

## Milestone 9 — Compile private tests before coding

Tandem now compiles the independent suite in isolation before coding starts. The original D15 replay removed one unused import, preserved the test body byte for byte and passed independent review. The original run remains blocked. A fresh D15 run needed no correction, delivered in **117.454 seconds** and passed **378/378** external checks. This single repeat leaves the M8 percentiles unchanged.

[Preflight and review rules](docs/M9.md) · [Replay and trial results](docs/M9-report.md)

## Milestone 8 — Five-minute delivery on ten fresh Normal tasks

After a launcher fix, **9 of 10** isolated Go HTTP tasks reached a correct local delivery in under five minutes. The empirical P50 was **114.678 seconds** and P90 was **130.428 seconds**. One private test failed to compile and blocked delivery. The nine delivered commits passed 3,754 external checks. Two earlier confirmations in the interrupted environment are reported separately. This sample does not establish a general production P90.

[Preregistered workload](docs/M8.md) · [Results, failures and reproduction](docs/M8-report.md)

## Milestone 7 — Correcting acceptance errors

The runtime derives the final decision from separate code, test and contract assessments. For a narrowly defined HTTP probe error, two independent sessions must derive the same correction from the contract. Tandem reruns the private suite on the unchanged candidate and requires an independent audit of the correction.

A fresh D05 trial reached a local receipt in **112.992 seconds** and passed 341 external checks. Reusing the six M6 controls, both correct implementations passed, both seeded defects were identified and both missing-evidence cases stayed blocked. This repeat trial cannot establish P90 on new work. [Rules and limits](docs/M7.md) · [Replay and trial report](docs/M7-report.md)

## Milestone 6 — Ordinary features and independent acceptance

One of two new Normal features reached a verified local delivery in under five minutes. The order transition preview took 113.745 seconds and passed 101 external HTTP checks. Search was blocked during review. Its frozen candidate later passed all 341 external checks. In six blind controls, the acceptance process identified both seeded defects and accepted neither of the two candidates labeled correct. One rejection turned on a disputed test-coverage requirement. [Pilot protocol](docs/M6.md) · [Timing and blind review results](docs/M6-report.md)

## Milestone 5 — Planning during queue time

[Worker behavior (中文)](docs/M5.md) · [Controlled comparisons and subscription trials (中文)](docs/M5-report.md)

A continuous worker can prepare one waiting feature’s private acceptance plan while working on the current feature. Coding and delivery stay serial. The planner sees only the confirmed public contract. `timing ID` reports `queue_overlap_ms` so time spent planning in the queue is counted once. The subscription adapter stops invalid event streams early and pauses new model requests for a minute after a recognized 429 response.

The controlled comparison reduced median batch time by 13%. The first two live batches on `gpt-6-astra` encountered rate limits. On `gpt-6.2-astra`, all three Simple features passed 111 independent checks each, with confirmation-to-delivery times of 71, 67 and 64 seconds. All nine model calls used separate sessions and succeeded. The [M8 trial](docs/M8-report.md) subsequently measured ordinary features.

## Milestone 4 — Continuous delivery on one worker

[Queue guide (中文)](docs/M4.md) · [Pilot results (中文)](docs/M4-report.md) · [Independent observations](docs/benchmarks/results/m4-observations.json)

Start one worker and add contracts from another terminal. Run `tandem --project "$repo" queue` to see which feature is active, which are ready, what is waiting on dependencies and how long each has waited. The optional `files` list on a contract narrows the project’s approved write scope through implementation and repair. The next feature starts from the previous verified delivery.

Replay the three-arrival pilot's published numbers offline with `go run ./cmd/queuestats < docs/benchmarks/results/m4-observations.json`. A [fresh live pilot](docs/M4.md#复现) uses the current Codex subscription and a new isolated project.

## Milestone 3 — Repair after independent rejection

[Repair and recovery (中文)](docs/M3.md) · [Validation report (中文)](docs/M3-report.md) · [Controlled trials](docs/benchmarks/results/m3-d04.json)

When independent review confirms a defect, the worker can repair it in the same run. Tandem reconstructs the public coding conversation for two attempts and starts with fresh context for one last attempt. Reviewers can identify a public requirement, defect category and location in the candidate. Their private probes, logs and explanations stay hidden from coding.

Each changed candidate gets its own Full, independent probes and verdict. Evidence gaps alone trigger targeted checks on the existing candidate. See `timing ID` for per-candidate costs, observed test failures and decisions. The receipt binds the successful candidate, the evidence chain and the complete attempt history.

## Milestone 2 — Timing and recovery

[Measure a feature (中文)](docs/M2.md) · [Trial report (中文)](docs/M2-report.md) · [Timing and external results](docs/benchmarks/results/m2-d04.json)

A D04 trial took **166.300 seconds** from confirmation to receipt, including a forced stop between the Git update and receipt. Recovery reused all five completed steps. Full ran once and the delivered commit matched all 63 external checks. The three model calls accounted for 158.009 seconds. This is a single observation.

In the [isolated walkthrough](docs/M1.md#从空目录复现), after adding D04, use the following commands to run the worker with temporary idle sleep prevention and inspect its timing. The timing query is read-only and works during processing too.

```sh
"$lab/tandem" --project "$repo" worker --once --keep-awake
"$lab/tandem" --project "$repo" timing D04
"$lab/tandem" --project "$repo" verify
```

## Milestone 1 — Local runtime

[Run the CLI (中文)](docs/M1.md) · [Validation report (中文)](docs/M1-report.md) · [Public contract](runtime/examples/d04.yaml)

The first runtime supports small single-package Go HTTP services on Apple Silicon macOS. The worker uses the current Codex subscription, a private SQLite journal, a declared file scope and a local Git ref. The original checkout stays in place. Code, service tests and independent HTTP probes run with separate access boundaries.

```sh
make check
out=$(mktemp -d)
(cd runtime && go build -o "$out/tandem" ./cmd/tandem)
"$out/tandem" --help
```

The normal suite does not contact a model. The [walkthrough](docs/M1.md#从空目录复现) creates an isolated repository and explicitly starts real development. Private state contains source code, hidden tests and model output. Only enroll projects authorized for subscription processing.

## Target delivery model

1. The user and the main agent agree on a public contract. The Acceptance Agent derives private scenarios from that contract and freezes them before coding starts.
2. The Coding Agent implements the feature and writes regression tests without seeing the hidden plan.
3. The harness freezes a candidate and runs the required checks. The Acceptance Agent reviews the implementation, the actual assertions and the evidence for each scenario.
4. Missing evidence triggers targeted verification in the same run. A confirmed defect goes back to coding with a concrete counterexample. Each revised candidate needs evidence valid for that revision.
5. Once all required checks and independent review pass, the harness records a local commit and a delivery receipt. High-risk or unknown changes require Full before delivery. Release requires Full on the exact release commit.

The worker processes one feature at a time. Users can add and reprioritize queued work while the worker runs. An unresolved defect blocks that feature. A separate local worker checks delivered revisions. Parallel development and deployment remain outside the current runtime.

## Milestone 0 — Benchmark

| Question | Measure |
| --- | --- |
| How quickly can a feature ship locally? | Time from user confirmation to a valid local commit and receipt, including queueing and retries. Report P50, P90 and unfinished work. |
| Can we trust acceptance? | Compare verdicts against independently labeled correct, defective and inconclusive candidates. Track missed defects and false rejections separately. |
| Can work resume safely? | Interrupt individual tasks, change inputs and corrupt evidence. Check for duplicate work, stale approvals and unintended side effects. |

The benchmark keeps its expected results separate from both agents. A missed time target never authorizes delivery.

## Design notes

The core and the independent benchmark driver will use Go. Target projects can use other languages. See the [technology choices (中文)](docs/architecture.md#技术选型) for component boundaries and the validation plan.

- [Architecture and delivery model (中文)](docs/architecture.md) — roles, recovery, evidence reuse and publication.
- [M0 benchmark protocol (中文)](docs/benchmark.md) — independent scoring, single-worker queue tests and calibration criteria.
- [M0 results and reproducibility (中文)](docs/benchmarks/M0-report.md) — development timing, independent controls and recovery evidence.
- [Offline scoring (中文)](docs/benchmarks/metrics.md) — unfinished work, latency and the verdict matrix.
- [D04 public task (中文)](docs/benchmarks/D04-pagination.md) — the frozen pagination contract for the first calibration exercise.

## Run the M0 checks

The Go scorer and [standalone pre-feature catalog](fixtures/d04/README.md) use the standard library. Run both modules with Go 1.23 or newer, local loopback access and a race-detector toolchain.

```sh
go vet ./...
go test -race -count=1 ./...
(cd fixtures/d04 && go vet ./... && go test -race -count=1 ./...)
go run ./cmd/m0stats < docs/benchmarks/results/m0-observations-v1.json
```

The [M0 report](docs/benchmarks/M0-report.md) explains how to verify the result, which materials stay with the operator, and what remains unmeasured. Only the standalone fixture and public task belong in a participant workspace.
