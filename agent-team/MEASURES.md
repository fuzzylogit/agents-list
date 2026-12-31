# How we measure the work

**Draft by Atlas, 2026-12-30. The product owner, fuzzylogit, hasn't approved it yet.**

- **Key performance parameters (KPPs)** are the few thresholds the product must meet. Missing one means we don't let outside users in.
- **Key performance indicators (KPIs)** are what we track each sprint to see how the building is going. They start a conversation. They don't pass or fail anyone.

## KPPs: what the product must do

The thresholds come from the [software design](../docs/software-design.md). None has been measured yet.

| # | The product must | Threshold | Goal | Proven by | Build step |
|---|---|---|---|---|---|
| 1 | End a handler's access when a job stops being active: connection closed and outbound traffic blocked | Within 10 seconds. Leftover programs stopped before export. Exception: up to 10 minutes if our parts lose contact with the control plane | 5 seconds | Cut-off suite, with the gateway or the endpoint stalled | 4 |
| 2 | Keep a job's machine closed off | No route out except approved sites through the proxy | Same | Isolation suite, run inside a real machine | 1 and 6 |
| 3 | Keep every job in a correct state | No illegal state, and running a task twice changes nothing | Same | Property and replay suites | 3 |
| 4 | Leave no machine behind | No orphans after 100 create and delete cycles, with the host program killed at random | Same | Driver test | 2 |
| 5 | Refuse dangerous files in a result | Every case in the hostile artifact suite is rejected | Same | Hostile artifact suite | 5 |
| 6 | Let an agent finish a job with nobody helping | 20 test jobs in a row | None set yet | Unattended job run | 7 |

A KPP counts as **proven** only when its test passes on the real thing. For 1, 2, 4 and 6 that means real AWS machines. A pass on one computer with stand-ins counts as **shown locally**, and we report it that way.

Changing a threshold is the product owner's decision. Agents can propose a change, with the reason.

## KPIs: how the building is going

| KPI | How it's counted | Why we track it |
|---|---|---|
| **KPPs proven** | Number proven, and number shown locally, out of 6 | The clearest sign of real progress |
| **Sprint items finished** | Committed items that met their "done when" test, out of all committed | Shows whether we plan honestly |
| **Rework** | Finished items that later needed a fix, out of all finished | Catches speed bought with poor quality |
| **Main branch health** | Share of automated check runs on the main branch that pass | A broken main branch blocks everyone |
| **Time to finish** | Start to accepted, with time spent waiting for the product owner shown separately | Shows where work gets stuck |
| **Tokens per finished item** | New tokens recorded in [usage.csv](usage.csv), divided by finished items | Shows what the work costs |

Only one KPI has a target for now: the main branch should pass at least 95% of the time. That number is a guess. We have no history of building code together, so sprint 1 sets the starting point for the rest.

## Using them fairly

- **They describe the team, not single agents.** Each agent has too few finished items for a score to mean anything. Reviews stay in writing, in the [tracker](TRACKER.md).
- **We don't reward volume.** Lines of code, number of changes and tokens used are never counted as achievement.
- **Only recorded numbers go in.** If something wasn't recorded, it stays blank.
- **Read speed and rework together.** Finishing faster while rework climbs is not an improvement.

Folio records the numbers at the end of each sprint, and Atlas goes through them with the product owner.
