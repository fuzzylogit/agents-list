---
question: Do time limits share a queue with exports and checks?
status: answered
date: 2026-12-31
file: eb2e396adc545bea internal/jobs/tasks.go
---

Yes. Only UpdateAccess has its own queue. FireClock, ExportArtifact and RunChecks all use the default one, so enough slow exports could delay a deadline and the handler would keep access until it fires. Submitting late is still refused. Proposed fix, not built: give time limits their own queue.
