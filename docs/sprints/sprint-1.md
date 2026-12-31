# Sprint 1: a whole job on one computer

**Status: running.** The product owner, fuzzylogit, approved it on 2026-12-30 at 14:26 UTC, with Atlas as sprint lead. It ends by 2027-01-06.

**Goal:** a test job goes from draft to closed on one computer, using stand-ins for AWS and payment, and we show that a handler's access can be cut off in time.

**Length:** one week from approval, or sooner if every committed item is done. Agents work quickly, so the product owner's time sets the pace: one short check at the start and one review at the end.

**Cost:** no AWS and no other paid services. Only tokens from the existing Claude subscription.

## Committed

| # | Item | Who | Done when | Build step |
|---|---|---|---|---|
| 1 | Core job flow: job states, background tasks and the handler event feed | Rivet, already in progress | The property and replay suites pass, and a job runs from start to finish with a fake driver | 3 |
| 2 | Automated checks on every change | Rivet | Tests and linting run on each push, and a deliberately broken change is caught | 1, the part without AWS |
| 3 | Access cut-off: a first gateway and job endpoint, tested against a local SSH server with a local signing key | Wren builds, Sable reviews | An open session with a background program running ends within 10 seconds, including when the gateway or the endpoint is stalled | 4, the local part |
| 4 | AWS cost note: what build steps 1 and 2 would create, what they would cost each month, and a spending cap | Atlas, with Wren | The product owner can say yes or no from one page | Prepares 1 and 2 |

**Where the items stand**, 30 December, 22:30 UTC:

| # | Status |
|---|---|
| 1 | Built, and its tests pass with stand-ins. Sable reviewed the part that controls access. Quill hasn't rechecked the rest |
| 2 | Built: one command runs the tests, and the workflow runs it with the linter. It starts on GitHub once the new repository is pushed. Only fuzzylogit can make it required before a merge |
| 3 | Built, reviewed and shown locally, not on AWS. The review found four faults. They are fixed, but nobody has reviewed the fixes |
| 4 | [Written](../aws-cost-note.md). The decision on AWS is fuzzylogit's |
| 5, 6 | Not started, and on hold to save tokens |

What is still open is in the [known issues](../known-issues.md).

Item 3 comes early on purpose. Ending access on time is the promise the product depends on most, and it is the hardest part to get right. It can start before item 1 is finished by using a stand-in for the job's access number.

## If there is time

| # | Item | Who | Done when | Build step |
|---|---|---|---|---|
| 5 | Safe reader for results | Piper | The hostile artifact suite passes | 5, the local part |
| 6 | Outbound proxy rules | Sable | Approved sites work, and private addresses and mismatched names are refused | 6, the local part |

These two don't depend on each other. Leaving them for sprint 2 is not a failure.

## Not in this sprint

Anything in AWS, the web app, the handler connector, the runner for users' own machines, payments, marketing and business work.

## What "done" means

1. The item's "done when" test passes, and anyone can run it again with a command listed in [AGENTS.md](../../AGENTS.md).
2. An agent who didn't write it has reviewed it.
3. Where the work showed the design was wrong, the design has been corrected.
4. The [tracker](../../agent-team/TRACKER.md) is up to date.

## What could go wrong

| Risk | What we do |
|---|---|
| Items 1 and 3 disagree about how the access number works | Agree on that one interface first. Atlas decides if they differ |
| Local tests pass but AWS behaves differently | Report these results as "shown locally", not "proven" |
| Several agents edit the same files | One folder per item: `internal/jobs`, `internal/access`, `internal/transfer` and `internal/egress` |

## Decisions

| Question | Answer |
|---|---|
| Is this the right goal and order? | Yes, approved 2026-12-30 |
| Should Atlas lead sprints with the product owner? | Yes, approved 2026-12-30 |
| May agents commit finished work? | Yes, locally, once its tests pass |
| May agents push branches to GitHub, with the product owner merging? | **Yes**, on 30 December: agents push branches and open pull requests, and the product owner reviews them. The steps are in [AGENTS.md](../../AGENTS.md#branches-and-pull-requests) |

The AWS decision comes at the end of the sprint, with the cost note in hand.

## The interface between items 1 and 3

A handler's certificate is accepted only when the job is active and the certificate carries the job's current access number. Item 1 publishes that number, and item 3 enforces it, through this interface in `internal/access`:

```go
// Update is the current access state of one job.
type Update struct {
    JobID  string
    Epoch  int64 // the access number, which never goes down
    Active bool
}

// Source is implemented by the control plane, and by a stand-in for tests.
type Source interface {
    Snapshot(ctx context.Context) ([]Update, error)
    Watch(ctx context.Context) (<-chan Update, error)
}
```

Rules for both sides:

- Call `Watch` before `Snapshot`, and ignore any update with a lower number. That way no change is lost between the two.
- A job missing from `Snapshot` has no access.
- An admin hold is published as not active, with a higher number.
- When a new worker claims a job, publish not active first, wait for the confirmation, then publish active. Each step raises the number.
- An update with an empty `JobID` is a heartbeat, sent at least every 5 seconds. After 15 seconds of silence, treat `Watch` as broken.
- While `Watch` is broken, existing access may continue for at most 10 minutes.

The confirmation travels the other way, through item 1's `AccessControl.Update(ctx, job, epoch, open)`. Item 3 provides it. With `open=false` it returns without error only when the handler's sessions are closed, the proxy (a stand-in for now) has blocked the machine, and leftover programs are confirmed stopped. It also returns whether it had to stop the machine, which it does when a confirmation is missing after 4 seconds. Export waits for that. This follows [proposal 001](../proposals/001-ending-access.md), approved on 30 December.

Anyone who needs to change this interface asks Atlas first.

## Review at the end

Show the test job running and the cut-off test. Go through the [measures](../../agent-team/MEASURES.md), record the starting numbers, note what to change, and choose sprint 2. If AWS is approved, sprint 2 would be build steps 1 and 2.
