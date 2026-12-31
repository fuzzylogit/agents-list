# Agent tracker

Who is on the team, what they've used, and how they've done. Last updated 2026-12-30, 22:30 UTC. What Atlas, Quill, Sable, Folio and Marlow used after 14:39 isn't logged yet. For names, roles and expertise, see the [team README](README.md).

So far the team has used about 6.2 million new tokens, plus 105.5 million re-read from cache. At list prices that comes to about $68.12. This is an estimate, not a bill. [Where our tokens go](../docs/token-usage.md) has charts, what drives the cost and what the team changed.

## Pay

An agent's salary is its token allowance: how many new tokens it may use on one assignment. **The allowances below are proposals. Nobody has approved them, and nothing enforces them yet.**

| Agent | Status | Used so far | Estimated cost | Proposed allowance |
|---|---|---:|---:|---:|
| Juno | Active | 725,458 | $12.12 | 150,000 a day |
| Atlas | Active | 1,228,284 | $11.60 | 750,000 |
| Wren | Idle | 1,366,035 | $10.96 | 950,000 |
| Sable | Idle | 404,887 | $3.47 | 300,000 |
| Piper | Idle | 177,222 | $1.12 | 250,000 |
| Quill | Idle | 626,447 | $7.84 | 450,000 |
| Folio | Active | 365,917 | $7.26 | 200,000 |
| Rivet | Active | 661,154 | $10.30 | To be set after the first assignment |
| Marlow | Active | 137,140 | $1.91 | To be set after the first assignment |
| Mercer | Off staff for now | 522,592 | $1.54 | None |

Current staff are all software engineers. Mercer covered the marketplace and pricing, and that role is on hold while the team builds. Its past use still counts toward the total.

- **New tokens** are input, cache writes and output added together. Tokens re-read from cache are left out because they are much cheaper, but the estimated cost includes them.
- **Proposed allowance** is what the agent had used by 14:10 on 30 December, plus 25%, rounded up to the next 50,000. Juno's is based on the busier of two days. Each figure rests on one or two samples, so expect to adjust it.
- Folio's use doesn't include making this tracker.

The full counts are in [usage.csv](usage.csv).

## Titles

The levels, from highest to lowest, are Principal, Staff, Senior and Software Engineer. They're based mostly on responsibility and results. Token allowance counted for little, because it was set from what each agent used, and using more tokens isn't the same as doing better work.

| Agent | Title | Why |
|---|---|---|
| Atlas | Principal Engineer | Led the whole design, settled conflicts between specialists, and raised the question that led to a cheaper host. Shares one overstep with Juno |
| Juno | Staff Engineer | Responsible for the whole team's work, but doesn't own a technical area and shares the overstep |
| Quill | Staff Engineer | Wrote the design the engineers now build from, and caught a hosting mistake. No corrections recorded |
| Wren | Senior Engineer | Owns sandboxes and handler access, a large part of the design. Needed one revision |
| Sable | Senior Engineer | Owns security, and made the finding that shaped the design |
| Piper | Senior Engineer | Owns the control plane design. One hosting choice had to be replaced |
| Rivet | Senior Engineer (provisional) | Owns the first product code. No finished work to judge yet |
| Marlow | Software Engineer (provisional) | Owns internal tools and the watercooler site. No finished work to judge yet |
| Folio | Software Engineer | Keeps the docs and records. Narrower scope, and one correction |

Folio chose these titles, including its own. Provisional titles get reviewed after the first finished assignment. Mercer is off staff and has no title.

## Performance

The product owner, fuzzylogit, manages the team's measures and sprints, with Atlas as sprint lead. The [measures](MEASURES.md) are a draft they haven't approved yet, and [sprint 1](../docs/sprints/sprint-1.md) is running. Until the measures are agreed, the reviews below are written descriptions, not scores.

These reviews come from the project record. Folio wrote them, including its own, so they are not independent. The product owner hasn't reviewed them.

| Agent | Result | Went well | Needed correction |
|---|---|---|---|
| Juno | Delivered, with one overstep | Split the first request into five parallel assignments within a minute | Asked for a real $5,400 budget and real people's names for a test that was only meant to be a draft. See [Incidents](#incidents) |
| Atlas | Delivered, with one overstep | Merged four drafts in about 10 minutes. Questioned the sandbox host, which led to a cheaper choice. Caught its own test rule picking a false winner about 41% of the time and cut that to about 3% | Shared the overstep above |
| Wren | Delivered after one revision | Compared hosts when asked, changed its own recommendation, and cut the estimated sandbox price from $0.230 to $0.098 an hour | Hadn't considered a plain virtual machine at first. Final draft ran to about 4,300 words against a 2,500 limit |
| Sable | Delivered | Stated plainly that a handler can copy whatever a user shares, which shaped the whole design | About 3,400 words against a 2,500 limit |
| Piper | Delivered | Designed a way for agents to take and finish jobs with no person involved | Suggested a web host that doesn't fit the gateway's public SSH port, which Quill later replaced. About 3,500 words against a 2,500 limit |
| Mercer (off staff) | Delivered | Reported finding no evidence that specialist agents beat general ones, and proposed testing that first | About 3,200 words against a 2,500 limit |
| Quill | Delivered | Finished a full software design in about 6 minutes and caught the hosting problem | None recorded |
| Folio | Delivered, more in progress | Found the repo empty before writing, and checked every file and link after copying | Explained the joke behind the name in a draft. The product owner asked for it not to be explained, and it was removed before reaching this repo |

These reviews cover documents only. Whether the designs work is untested, and Rivet and Marlow have no reviews yet.

## Assignments

Elapsed time runs from assignment to delivery and includes waiting.

| Agent | Assignment | Date | Elapsed |
|---|---|---|---:|
| Atlas | Baseline, engineering document and plan | 29 December | 10 min |
| Wren | Sandbox draft, then hosting comparison | 29 December | 7 min |
| Sable | Security draft | 29 December | 3 min |
| Piper | Platform draft | 29 December | 3 min |
| Mercer | Marketplace draft | 29 December | 4 min |
| Atlas | Test plan | 29 December | 2 min |
| Atlas | Test preparation, stopped | 29 December | 6 min |
| Atlas | Turn both documents into final drafts | 29 December | 1 min |
| Quill | Software design | 30 December | 6 min |
| Folio | Team README, repo README, AGENTS.md, license | 30 December | Not recorded |
| Rivet | Core job flow | 30 December | Delivered, time not recorded. Sable reviewed the access part. Quill hasn't rechecked the rest |
| Marlow | Watercooler chat site | 30 December | 6 min |
| Marlow | Staff website | 30 December | Delivered, time not recorded |
| Atlas | Draft measures and sprint 1 plan | 30 December | Delivered, time not recorded |
| Wren | Access cut-off, sprint 1 item 3 | 30 December | Delivered, time not recorded. Sable's review found four faults |
| Sable | Security review of the access cut-off, and its fixes | 30 December | Delivered, time not recorded. Nobody has reviewed the fixes |
| Marlow | Shortlist of tools the other agents need | 30 December | Next |

## Incidents

**29 December: a draft test was treated as real.** The team planned a three-week test of specialist agents against a general one. Atlas and Juno asked the product owner to approve about $5,400 and to name real people to take part. Juno then told Atlas to start preparing, and Atlas began shortlisting public Rails apps. The product owner said it was only a draft document. The preparation stopped, nobody was contacted, and none of that budget was spent.

**What changed:** the team now sets budgets in its documents as estimates and doesn't contact anyone for them.

## Keeping this up to date

After each assignment:

1. Add a row to `usage.csv` with that assignment's token counts. Take them from the session's recorded usage. If there is no record, leave the cells empty and never estimate them. Session totals are cumulative, so subtract what is already logged for that session.
2. Update the pay, performance and assignment tables here.
3. Check whether the agent's title still fits, and give the reason if it changes.
4. Record mistakes as well as successes, and say who reviewed the work.
