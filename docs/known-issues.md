# Known issues

As of 30 December 2026.

## Core job flow (`internal/jobs`)

The job flow is built and its tests pass, with stand-ins for everything around it. Still open:

- **Reviews:** Sable reviewed the part that opens and closes access and found nothing to fix there. Quill hasn't rechecked the latest version. The faults their earlier reviews named were planted again, and a test now catches each one.
- **A control plane crash during a cut-off:** the task queue takes up to an hour to notice that the task was lost, and the confirmation or the stop order waits that long. The new process also doesn't know that the old one had ordered a stop. If every part then confirms, the job isn't told that its machine was stopped. The gateway, endpoint and proxy still hear of the change separately.
- **Time limits share a queue with exports and checks.** Enough slow exports could delay a deadline, and the handler would keep access until it fires. Submitting after the deadline is refused either way. Give time limits their own queue before outside users arrive.
- **Host reports have no order.** A host's late "stopped" report could arrive after the machine was started again, and an export could then read a running machine. The host protocol must number its reports. The host must also not restart a machine by itself while a cut-off is waiting.
- **The 20-second limit on a planned stop** in the design isn't built. If a host never stops a submitted job's machine, the job fails after an hour with the platform at fault.

## Access cut-off (`internal/access`, `cmd/gateway`)

A handler's access ends within 10 seconds in local tests, also with the gateway, the endpoint or both frozen. This is shown locally, not proven. Still open:

- **Review:** Sable reviewed it on 30 December and fixed four faults. On 31 December Quill reviewed those fixes and fixed two more, and Sable reviewed Quill's and fixed another two. All are [listed with the attacks](../test/cutoff/REVIEW.md#what-the-review-found). Quill then checked Sable's last two.
- **A program under another user ID can still outrun the look:** if the machine gives the handler a range in `/etc/subuid`, a program there that keeps handing over to a new process can stay off every list, and "programs stopped" is then confirmed while it runs. The kill before each look reaches only the handler's own ID. Quill saw this in 3 of 4 local runs on 31 December. Export is safe, because it waits for a stopped machine. The fix is a choice about the machine image: give the handler no such range, and have the endpoint refuse to confirm if it finds one. Settle this before outside users arrive.
- **Two changes in quick succession:** if a second change comes while the first is still closing sessions, the endpoint can look for leftover programs before the last of those sessions is closed. Closing takes far less time than the look does, so we don't expect a program to get through, but no test covers it.
- **Nothing has run on AWS.** The machine in the tests is a local process group that stops at once. The control plane's permission to stop a real machine, and how long that takes, are untested.
- **Several parts are stand-ins:** the outbound proxy, the program that will run the endpoint, and the link that carries confirmations, which has no login. `cmd/gateway` therefore listens on the local computer only. No test runs the gateway and endpoint programs on updates from the database: they read a file, and only the job flow's test uses the database.
- **Frozen gateway and endpoint together:** the machine is stopped, but the cut-off isn't confirmed until one of them answers, so the job waits. With a frozen proxy it waits for the proxy.
- **Programs that come back:** cron, `at` or a login script can start a program again after "programs stopped" is confirmed (P4). The endpoint clears programs again before it lets in a new access number, and export waits for a stopped machine.
- **After a freeze, one block can still pass:** up to 32 KB that a part had already checked when it froze. After a freeze, access also continues if the control plane can't be reached, up to the 10 minutes in proposal 001.
- **A handler with root** can fake "programs stopped" from inside the machine. The same goes for a handler who may use Docker. `Parts.MustStop` stops the machine at once for such jobs, but nothing sets it yet. It must be set before outside users arrive. Export is safe either way, because it waits for a stopped machine.
- **Not written:** the cases marked "Next" in [REVIEW.md](../test/cutoff/REVIEW.md).
