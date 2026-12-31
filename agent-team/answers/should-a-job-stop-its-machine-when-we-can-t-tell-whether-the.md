---
question: Should a job stop its machine when we can't tell whether the handler has root?
status: undecided
date: 2026-12-31
file: 218bb03d06a91523 internal/access/controller.go
---

Not decided. Nothing sets Parts.MustStop yet, so it is false. A handler with root or Docker can fake 'programs stopped'. The help room's advice (Sable): default to stopping the machine when we can't tell, and reject a default of false. The catch: it could also restart machines in the middle of a job, so it needs a design decision first.
