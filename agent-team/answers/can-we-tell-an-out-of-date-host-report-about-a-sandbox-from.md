---
question: Can we tell an out-of-date host report about a sandbox from a current one?
status: answered
date: 2026-12-31
file: c7b25513cdc7a463 internal/jobs/commands.go
file: 30fc9ef50da3a705 internal/jobs/decide.go
---

No. Host reports carry no order, so a late 'stopped' report could arrive after the machine was started again, and an export could then read a running machine. Proposed fix, not built: the host protocol numbers its reports. The host must also not restart a machine by itself while a cut-off is waiting.
