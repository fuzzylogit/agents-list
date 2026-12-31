# Proposal 001: fix how a handler's access ends

| | |
|---|---|
| **From** | Atlas. Sable found the problems while reviewing sprint 1, item 3 |
| **Date** | 2026-12-30 |
| **Decision** | **Approved** by fuzzylogit on 2026-12-30 |
| **Changes** | "Ending access" and the EC2 driver's permissions in the [software design](../software-design.md), and KPP 1 in the [measures](../../agent-team/MEASURES.md) |
| **Cost** | No spending. A little more work in sprint 1, items 1 and 3 |
| **Can be undone** | Yes, until outside users arrive |

## The problem

The design says that when a job stops being active, it is enough for either the gateway or the job endpoint to confirm the cut-off. That is true for the handler's connection. It is not true for programs the handler left running in the machine:

1. If only the gateway confirms, those programs keep running and no alarm goes off.
2. The fallback, stopping the whole machine, is ordered only after 10 seconds. A stall therefore always misses our 10-second limit.
3. The stop order goes through the same host program that may be stalled.
4. Ending the handler's own programs misses Docker containers they started. The outbound proxy isn't told about the cut-off either.

## The change

| | Now | Proposed |
|---|---|---|
| Within 10 seconds | The connection is closed | The connection is closed **and** the proxy blocks all the machine's outbound traffic |
| Leftover programs | Assumed stopped if either part confirms | Stopped by the endpoint, containers included, or by stopping the machine. Nothing is exported until one of those is confirmed |
| Export after the machine was stopped | Not stated | Read its disk without starting it, because programs set to run at start-up would come back |
| A frozen proxy | Not stated | Counts as a missing confirmation, because old connections may resume with it |
| If a confirmation is missing | Stop the machine after 10 seconds | Stop the machine after 4 seconds, and raise an alarm |
| Who can stop the machine | Only the host program | The control plane can too, with a permission that allows stopping and nothing else |
| Admin hold | Not stated in the interface | Counts as "not active" and raises the access number |

**KPP 1 would read:** "When a job stops being active, the handler's connection is closed and the machine's outbound traffic is blocked within 10 seconds. Programs left in the machine are stopped before anything is exported. The one exception: if our parts lose contact with the control plane, access can last up to 10 minutes."

The 10-minute exception is already in the design. The old wording of KPP 1 left it out. On a user's own computer that has gone offline, the control plane can't stop the machine either.

## Why this way

A leftover program with no connection and no outbound traffic has no direct way to send anything to the handler. It can still change the result, use up computing time and attack our host software, so we stop it as soon as we can and export only after that. So the 10-second promise covers what protects the user, and doesn't depend on how fast AWS stops a machine, which AWS doesn't guarantee.

## If it is denied

We keep the current design. The test with a stalled endpoint would fail, and we would have to say that leftover programs may keep running after a job ends.

## Still to test

Sable checked this proposal by reading the design. Nothing here has been run yet. We still need to measure how long stopping a machine takes on AWS, and test locally what happens to open connections when the proxy freezes and resumes.
