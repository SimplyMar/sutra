# Worker protocol

This page is for people who write a Sutra worker in another language. It lists every rule a worker must follow, so you don't have to read the Go code. To write workflows in Go, start with [Writing workflows](../guides/writing-workflows.md) instead.

The [HTTP API](http-api.md#worker-routes) page lists the routes and their fields. This page says what to do with them. Each part ends with the Go tests that check it.

You can build a worker in two parts, and the first is useful alone:

1. **Activities**: run one function and report the result.
2. **Workflows**: run workflow code, and replay it after a crash.

## Words used here

| Word | Meaning |
|---|---|
| Task | A piece of work the server hands to a worker |
| Lease | The right to work on a task for a limited time. The `lease_token` proves it |
| Step | One saved call of a workflow, such as an activity or a timer. Steps are numbered 1, 2, 3 (`seq`) |
| Journal | All saved steps of a run |
| Workflow task | One turn of the workflow code: run until it has to wait. Tasks are numbered 1, 2, 3 (`task_number`) |
| Replay | Running the code again from the top, with the saved results |

## Rules for every call

- Ignore JSON fields you don't know. New servers may add some.
- A field that is `0`, empty or `false` can be missing from a reply. Treat a missing `seen_task` as `0`.
- Send a duration as a string such as `"30s"`, `"1h30m"` or `"250ms"`. The units are `h`, `m`, `s`, `ms`, `us` and `ns`. Replies use the same form, sometimes with decimals: `"1h30m0s"`, `"1.5s"`, `"1.5µs"`.
- `task_id` and signal `id` are 64-bit whole numbers. In JavaScript, numbers above 2^53 lose digits.
- Retry network errors, `429`, `499` and `5xx`. Wait longer each time, add some randomness, and follow `Retry-After`. The Go SDK starts at 100 ms, stops growing at 5 seconds and gives up after 2 minutes.
- Don't retry other `4xx` replies. The same request will fail again.
- For a body that is far too large, the server can answer `413` and close the connection while you're still sending. Read the reply before you treat it as a network error.
- **`409 LEASE_LOST` means stop.** Drop the result and send nothing more for that task. It's a normal reply. You also get it when your first request was saved but its reply got lost, so never turn it into a failure.

Tests: [`TestLeaseRenewedWhileCompleting`](../../sdk/complete_lease_test.go), [`TestCallErrorKeepsLastFailure`](../../sdk/transport_test.go) and [`TestStartRetriesNamespaceLimitAfterRetryAfter`](../../sdk/limits_test.go).

## Asking for work

- Ask only when you have a free slot. A task's lease starts when the server hands it out, not when you start it.
- A poll can wait up to a minute (`SUTRA_POLL_TIMEOUT`). Set your HTTP timeout higher. The Go SDK uses 90 seconds.
- `204` means there's no work. Ask again right away.
- After an error, wait before you ask again.
- Ask for activities only if you have activities, and for workflows only if you have workflows.
- Give each language its own queues. A worker can't choose tasks by name, so a Go worker would also get the Python tasks on a shared queue, and fail them.

Tests: [`TestWorkerHealthServerDown`](../../sdk/health_test.go) and [`TestStartWithNothingRegistered`](../../sdk/register_test.go).

## Activities

### Run and report

1. Poll, and get an activity task.
2. If its `deadline` has already passed, don't run it. The server will time it out.
3. Find the function by `name`. If you don't have it, fail the attempt with type `UnknownActivity`.
4. Run it with `input`. Let the function read its `attempt`, `idempotency_key` and last `heartbeat`.
5. Report `complete` with the output, or `fail` with an error.

An error has a `type`, a `message` and `non_retryable`. The server decides if there is another attempt. The worker never retries an activity itself.

| Problem | What to report |
|---|---|
| The input can't be decoded | `BadInput`, with `non_retryable: true` |
| The function crashed | `Panic`, with a short message. Keep the stack trace in your own log |
| The attempt ran past its `deadline` | `StartToCloseTimeout`. The server often notices first, and you get `LEASE_LOST`. That's fine |
| The activity stopped because the workflow cancelled it | `Canceled` |
| The server refused the result with `413` | `ActivityResultTooLarge`, with `non_retryable: true` |
| The server refused the result with `400` | `ActivityResultRejected` |

Report the last two at once. Otherwise the workflow waits until the attempt times out.

The `idempotency_key` is the same for every attempt. Make it easy to pass on to other services, because an activity can run more than once.

Tests: [`TestExpiredActivityDeliverySkipsUserCode`](../../sdk/activity_deadline_test.go), [`TestActivityResultRejection`](../../sdk/activity_result_test.go) and [`TestActivityPanicIsLoggedWithItsStack`](../../sdk/worker_panic_test.go).

### Heartbeats

If `options.heartbeat_timeout` is set, the lease lasts only that long. A heartbeat extends it. Without that option, the lease lasts until `deadline`, and the Go SDK sends no heartbeats.

A heartbeat reply is the only way a running activity learns that it was cancelled. So an activity that should stop early needs a `heartbeat_timeout`.

- **Send a heartbeat only when the activity has reported new progress.** If the worker sends them by itself, a stuck activity looks alive forever.
- Send at most one every third of the timeout. The Go SDK never waits more than 30 seconds.
- `details` is the saved progress. The next attempt gets it in `heartbeat`. If you leave it out, the server keeps the last one. Don't send `null`, because that erases it.
- If a heartbeat fails for a moment, keep that progress and send it again, unless newer progress has replaced it.
- If the reply says `cancel_requested: true`, tell the activity to stop. Then report how it ended. If it failed, the server closes the step as `CANCELED`, whatever the error type. If it finished anyway, its result is kept.
- If the attempt fails with progress you haven't sent yet, send that first, then report the failure.

Tests: [`TestHeartbeatLoopRetriesSameCheckpoint`](../../sdk/heartbeat_retry_test.go), [`TestHeartbeatSlowServerStillCounts`](../../sdk/heartbeat_retry_test.go), [`TestLastHeartbeatByOutcome`](../../sdk/last_heartbeat_test.go) and [`TestLastHeartbeatLeaseLostReportsNothing`](../../sdk/last_heartbeat_test.go).

### Stopping the worker

1. Stop asking for work, and close the polls that are still open. If a task arrives anyway, `release` it.
2. Give running activities some time to finish. Go waits 10 seconds by default.
3. Tell the rest to stop, send their last progress, and `release` them. Another worker gets them at once, and it doesn't count as a new attempt.

Tests: [`TestLastHeartbeatBeforeShutdownRelease`](../../sdk/last_heartbeat_test.go).

## Workflows

### The main idea

A workflow function may wait for days, so it isn't kept in memory. For each task, the worker runs the function again from the top. Calls that already have a saved result get that result. New calls become **commands** that the server saves.

This only works if the code makes the same calls in the same order every time. So the worker must do two things: show the code its results in the original order, and stop when the code no longer matches the journal.

### The loop

1. Poll with `omit_consumed_signal_payloads: true`, and get a workflow task.
2. Find the function by `run.workflow_type`. If you don't have it, fail the task with type `UnknownWorkflowType`.
3. Replay the earlier tasks. Then run the current one until all code is waiting or the function returns.
4. Send `complete` with the new commands.

Renew the lease while this runs. The lease is 30 seconds by default, and the Go SDK sends a heartbeat every 5. If the code runs for more than a minute, it's probably stuck: stop renewing and send nothing, so another worker can try.

`complete` saves everything or nothing. Send `task_number` back as you got it. If the reply is `400`, `409 CONFLICT` or `413`, nothing was saved. The Go SDK logs it and drops the task, and the server hands it out again after the lease ends.

Tests: [`TestLeaseAcrossStagingAndCompletion`](../../sdk/complete_lease_test.go) and [`TestWorkflowResultIOStops`](../../sdk/complete_lease_test.go).

### Which results the code may see

This is the most important rule. Each step and each signal has a `seen_task`: the number of the task that first saw its result.

Replay one task number at a time, called a **round**. In round `r`, the code may see a closed step or a signal when:

- its `seen_task` is between 1 and `r`, or
- its `seen_task` is `0` and `r` is the current task. That means it's new.

A step is closed when its status is `COMPLETED`, `FAILED` or `CANCELED`.

For each round:

1. Make every result of this round visible, before any code runs.
2. Run the code until everything is waiting.
3. Go to the next round.

You only need the rounds where something happened: round 1, the current task, and every number found in `scheduled_task`, `seen_task` or `cancel_task`.

When you complete the task, list what was new:

- `seen_steps`: every closed step whose `seen_task` was `0` in the task you got
- `seen_signals`: every signal whose `seen_task` was `0`

List them all, even if the code didn't use them. Don't list steps you create in this task. The server handles those.

#### Example: the second activity finishes first

The code starts `A` and `B` together, then uses whichever finishes first.

| Task | The worker gets | The worker sends |
|---|---|---|
| 1 | No steps | `schedule_activity` 1 (`A`) and 2 (`B`) |
| 2 | `A` is still running. `B` is done, `seen_task` 0 | No commands, `seen_steps: [2]` |
| 3 | `A` is done, `seen_task` 0. `B` has `seen_task` 2 | `complete_workflow`, `seen_steps: [1]` |

In task 3 both results are there. A simple worker would show `A` first, because it's step 1. The code would then take a different path than it did in task 2. With rounds, `B` appears in round 2 and `A` in round 3, just like the first time.

Tests: [`TestReplayFollowsOriginalTaskOrder`](../../sdk/replay_test.go), [`TestWideReplayVisibilityAndCancellation`](../../sdk/replay_safety_test.go) and [`TestReplaySparseRounds`](../../sdk/replay_safety_test.go).

### Running code in a fixed order

- Run one piece of workflow code at a time. When several are ready, always pick them in the same order, such as the order they were started in.
- When the code waits for the first of several things and more than one is ready, always pick the first one listed.
- Never let the order depend on a set, a hash map, a thread or a clock.
- `now`, random IDs and other local values must be saved with `record_local`, and read from the journal on replay.

Tests: [`TestReplayGoOrdering`](../../sdk/replayer_test.go) and [`TestReplayNowUUIDAndRunAreReadFromHistory`](../../sdk/replayer_test.go).

### Step numbers

Each of these calls takes the next number, starting at 1:

| Call | `kind` | `name` | Command |
|---|---|---|---|
| Activity | `activity` | The activity name | `schedule_activity` |
| Timer | `timer` | `timer` | `start_timer` |
| Saved local value | `local` | A name you choose | `record_local` |
| Received signal | `signal` | The signal name | `consume_signal` |
| Child workflow | `child` | The child's workflow type | `start_child` |

The number is taken when the call is made. A signal is different: it takes its number when it arrives in the code, not when the code starts to wait for it. Versions, tags, state and cancels take no number.

When the code makes a call, look up its number in the journal:

- **Found.** `kind` and `name` must match, and `scheduled_task` must be the number of the round you're replaying. Then use the saved result, or wait if it isn't visible yet.
- **Not found, in the current task.** It's a new call. Send a command.
- **Not found, in an earlier round.** The code has changed. Stop.

`scheduled_task` is `0` in old journals. Skip that check then. For an old `local` or `signal` step, use its `seen_task` instead.

A live worker doesn't compare inputs. [Replay testing](../guides/replay-testing.md) does that before a deploy.

The server accepts gaps in the numbers, and it saves the names you send. It won't tell you about a mistake here, so test it.

`schedule_activity` always needs a queue. Use the workflow's own queue (`run.queue`) if the code doesn't name one.

Tests: [`TestReplayDetectsMismatch`](../../sdk/replay_test.go), [`TestLiveAndOfflineRejectHistoricalChanges`](../../sdk/evolution_test.go) and [`TestWorkerDoesNotCheckInputs`](../../sdk/replay_inputs_test.go).

### When the code no longer matches

Fail the task with type `NonDeterminism`, and name the step and both calls. For example: `step 4: journal has activity "Charge" but code now calls timer "timer"`. The run stays open, and the server tries again later, so a fixed deploy can continue it.

Stop when:

- a call doesn't match its step, as above
- all earlier rounds are done and the journal still has a step the code never called
- the function returned in an earlier round
- a cancel happens in a different round than before (see [Cancel](#cancel))
- a saved version is outside the range the code supports

Check all of this **before** the code can see anything new. Otherwise wrong code could use up a signal or finish the run.

If the workflow code catches your error and goes on, the task must still fail. Remember the first mismatch.

Tests: [`TestRecoveredMismatchStillRejectsTask`](../../sdk/replay_safety_test.go), [`TestReplayMissingStep`](../../sdk/replayer_test.go), [`TestReplayExtraStepAfterHistoryEnds`](../../sdk/replayer_test.go) and [`TestReplayJournalGap`](../../sdk/replay_safety_test.go).

### Signals

- A signal becomes visible by the same `seen_task` rule as a step.
- When the code receives a signal by name, give it the visible signal with that name and the lowest `id`. A signal with a lower `id` can become visible later than one that is still waiting, and it then goes first.
- Then take a step number. If the step is already in the journal, its `signal_id` must match, and the value is the step's `output`. If it's new, send `consume_signal` with the `signal_id`.
- Leave signals nobody has received. They stay for later, and move to the next run on continue-as-new.
- `sutra.cancel` isn't a normal signal. Never consume it. It asks the whole workflow to cancel.

Tests: [`TestReplaySignalsRespectVisibilityAndQueueOrder`](../../sdk/replay_test.go) and [`TestReplaySignalIdentity`](../../sdk/replay_safety_test.go).

### Cancel

Code can cancel a step it's waiting for. When `sutra.cancel` becomes visible, the whole workflow is cancelled: first make the other results of that round visible, then cancel every step that is still waiting, and only then run code. Skip steps the code marked as cleanup (see below).

For each waiting step, from the lowest number up:

1. The waiting code gets a `Canceled` error at once. It doesn't wait for the activity to stop.
2. Send `cancel_activity`, `cancel_timer` or `cancel_child`, unless the step is already closed or has `cancel_requested`.

After that, new activities, timers and children in the cancelled part of the code fail with `Canceled` right away. They take **no** step number. Saved local values still work, and so do signals that have already arrived.

Give people a way to start cleanup steps in a part that isn't cancelled, for example to refund a payment. A cancel never touches those steps.

Code that is only waiting for a signal has no step to cancel. In Go, that wait goes on unless the code also waits for the cancel. Another SDK can give it the `Canceled` error instead, because it saves nothing.

On replay, `cancel_task` says which round sent the cancel. The code must cancel the step in that same round, and you don't send the command again. Stop with `NonDeterminism` if the code cancels a step in a round where the journal has no such cancel, or if it doesn't cancel one that the journal says it did. Old journals can have cancelled steps without `cancel_task`. Allow those.

If the function ends with the `Canceled` error after `sutra.cancel`, close the run with `cancel_workflow`. In any other case, `Canceled` is a normal failure.

Tests: [`TestReplayCancellationBoundary`](../../sdk/replay_safety_test.go), [`TestReplayPendingChildCancellation`](../../sdk/evolution_test.go) and [`TestReplayCanceledRunAndTerminatedRun`](../../sdk/replayer_test.go).

### Versions, tags and state

**Versions** let people change code while runs are open. Code asks for a change ID, with the lowest and highest version it supports:

- If `run.versions` has the ID, use that. Stop if it's outside the range.
- If not, and this is an earlier round, the answer is `-1` (the old code). Don't save it. Stop if the code no longer supports `-1`.
- If not, and this is the current task, use the highest version and send `set_version`.

Give the same answer for the rest of the replay.

**Tags and state** change only in the current task. Ignore changes made in earlier rounds, because the run already has the newer values. If something changed, send one `set_tags` with all tags, and one `set_state`. Put them after the step commands and before the command that ends the run.

The task's `attempt` is for the current task. For an earlier round, use `run.replay_attempts` for that number, or `1` if it's missing.

Tests: [`TestVersionAroundUnrecordedWait`](../../sdk/evolution_test.go), [`TestGetVersionBoundsAndRepeatedCalls`](../../sdk/evolution_test.go), [`TestReplayPreservesCommittedProgress`](../../sdk/replayer_test.go) and [`TestReplayTaskMetadata`](../../sdk/evolution_test.go).

### Ending a run

Send the commands in the order the code made the calls, then tags and state. The command that ends the run is always last:

| The function | Command |
|---|---|
| Returned a value | `complete_workflow` |
| Asked to continue as new | `continue_as_new` with the new input |
| Ended with `Canceled` after a cancel request | `cancel_workflow` |
| Failed on purpose | `fail_workflow` |

A bug is different. If the code crashes, fail the **task** with type `Panic`. The run stays open, and it continues after a fix. In Go, a returned error fails the run and a panic fails the task. A language with only exceptions has to choose which ones mean "fail this run", and say so in its docs.

Continue-as-new starts with an empty journal and no state. Pass what the next run needs in its input.

If the workflow input can't be decoded, end the run with `fail_workflow` and type `BadInput`.

Tests: [`TestReplayFailedActivityAndFailedRun`](../../sdk/replayer_test.go), [`TestReplayChildWorkflowAndContinueAsNew`](../../sdk/replayer_test.go) and [`TestToAPIError`](../../sdk/workflow_test.go).

## What a first version can skip

| Feature | What to do instead |
|---|---|
| [Sticky workers](../concepts/sticky-workers.md) | Leave out `sticky_id`. You then always get the full journal, and `partial` is never set |
| [Uploading big payloads early](../concepts/payloads-and-gcs.md) | Send everything in `complete`. One request can be about 10 MB, so very large fan-outs fail with `413` |
| [Tracing](../concepts/tracing.md) | Ignore `trace_parent` |
| Health checks | Log errors from polling |

Don't skip leases, rounds or the `NonDeterminism` checks. Without them a worker looks fine until the first crash.

## Server and SDK versions

The protocol has no version number. Instead, changes follow these rules:

- New reply fields are optional, and old workers ignore them.
- A worker asks for new behaviour with a request field, such as `omit_consumed_signal_payloads`. An old server ignores the field and answers as before.
- If ignoring a field could lose data, the feature gets its own route. An old server answers `404`, and the worker falls back. `complete-staged` works this way.
- A server refuses a command it doesn't know with `400`, and saves nothing.

We chose this over a version check when a worker connects. A version check can stop workers that would have worked fine, in the middle of an upgrade. If we ever need a change that breaks old workers, it gets new routes.

Each SDK must say which server versions it was tested with. Upgrade the servers before the workers. See [Upgrades](../guides/upgrades.md).

Tests: [`TestStageOldServerFallsBack`](../../sdk/staging_test.go) and [`TestCompleteStagedFallsBackOnOldServer`](../../sdk/staging_test.go).

## Check your worker

- Kill it in the middle of an activity. The next attempt must have the same `idempotency_key`.
- Kill it between two tasks of a workflow that starts `A` and `B` together, where `B` finishes first. The order must not change.
- Send a signal while no worker runs, then start one. The signal must arrive once.
- Rename an activity while a run is waiting. The run must stop with `NonDeterminism`, and finish after you change the name back.
- Pause it for longer than its lease, then let it continue. Its late result must be dropped.

Before these, run the [shared SDK tests](../../test/sdk-conformance/README.md). They are JSON files with the task a worker gets and the commands it must send, so they need no server.

## See also

- [HTTP API](http-api.md)
- [Workflows and the journal](../concepts/workflows-and-journal.md)
- [Queues, workers and leases](../concepts/queues-workers-leases.md)
- [Versioning and BLOCKED runs](../concepts/versioning-and-blocked.md)
