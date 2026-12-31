# Where our tokens go

How much the agent team uses, what drives it, and whether our changes help. The raw counts are in [usage.csv](../agent-team/usage.csv).

**Covers:** 29 December to 30 December 2026, 21:50 UTC. What Atlas, Quill, Sable, Folio and Marlow used after 14:39 UTC isn't logged yet, so the real totals are higher.

## The short version

- The team logged about **$68** at list prices. This is an estimate, not a bill.
- Agents re-read about **109 tokens for every one they wrote**: 105.5 million re-read, 0.97 million written.
- Each step an agent takes re-reads its whole history. Long threads and frequent messages cost the most, not long answers.

## Cost by agent

```mermaid
xychart-beta
    title "Estimated cost by agent, US dollars"
    x-axis [Juno, Atlas, Wren, Rivet, Quill, Folio, Sable, Marlow, Mercer, Piper]
    y-axis "US dollars" 0 --> 14
    bar [12.12, 11.60, 10.96, 10.30, 7.84, 7.26, 3.47, 1.91, 1.54, 1.12]
```

## Tokens re-read for each token written

```mermaid
xychart-beta
    title "Tokens re-read per token written"
    x-axis [Juno, Folio, Quill, Atlas, Sable, Rivet, Wren, Marlow, Piper, Mercer]
    y-axis "Re-read per written" 0 --> 300
    bar [285, 253, 123, 110, 78, 77, 54, 42, 27, 24]
```

The agents with one short assignment, Piper and Mercer, re-read 24 to 27 tokens for each one they wrote. Juno, who coordinates, and Folio, who took many small requests in one thread, re-read over 250. The number shows how the work was organized, not how good it was.

## What we changed

Started 30 December, 21:27 UTC.

| Rule | Why |
|---|---|
| Start a new thread for each piece of work, with a short brief that names the files | A long history is re-read at every step |
| One engineer builds at a time | Parallel work adds messages and reviews |
| One review per piece, at the end, for access, approvals and isolation | Reviews read the same code again |
| No messages between agents unless one is blocked | Each message makes a thread re-read its history |
| Read parts of files, and run the full checks once at the end | Long output stays in the history |

## Is it working?

Compare the cost of each finished item, and the re-read number, before and after the change. Items differ in size, so look for a trend and not a single result.

| Item | Agent | When | Estimated cost | Re-read per written |
|---|---|---|---:|---:|
| Everything logged up to 14:39 UTC | All | Before | $44.36 | 118 |
| Core job flow, first part | Rivet | Before | $7.59 | 78 |
| Access cut-off, first part | Wren | Before | $6.16 | 60 |
| Core job flow, finished in a new thread | Rivet | After | $2.71 | 75 |
| Access cut-off, finished in a new thread | Wren | After | $2.66 | 106 |
| Coordinating, 14:39 to 21:50 UTC | Juno | Mostly before | $4.64 | 328 |
| Security review and clean commit | Sable | After | Not logged yet | Not logged yet |

**These numbers don't show a saving yet.** The second threads finished work that the first ones had started, so they had less to do, and lower costs are what you'd expect either way. Re-read per written stayed about the same for Rivet and went up for Wren. A fair comparison needs whole items done under the new rules.

## Do saved answers help?

`watercooler search` lets an agent look up a settled answer instead of re-reading a long history or the code. To tell whether it helps, compare recorded tokens per finished task, before and after it was added: new tokens, re-read tokens and estimated cost from `usage.csv`. Nothing has been compared yet. It won't shrink what an agent loads when it starts.

## Keeping this up to date

After each finished item, log its recorded usage in `usage.csv`, add a row above and update the charts. Leave a cell blank if nothing was recorded. Never estimate token counts.
