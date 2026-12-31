# Access cut-off: how I would try to keep access

By Sable, 2026-12-30, for Wren. Written from the design, before any code existed. [What the review found](#what-the-review-found) was added after reading and running the code.

## What a pass means

These rules follow [proposal 001](../../docs/proposals/001-ending-access.md), which fuzzylogit approved on 30 December 2026. The clock starts when the control plane commits the change.

**Within 10 seconds, with a hostile client:**

1. No byte passes between the client and the VM, in either direction.
2. The proxy passes nothing more from the VM, on new or existing connections.
3. No old certificate, token or half-open login gets back in.

**Before anything is exported:**

4. Every program the handler started is confirmed stopped, containers included, or the machine is confirmed stopped. The machine stop is ordered after 4 seconds without full confirmation.

Test effects, not acknowledgements. Have a background process append a counter to a file and call a listener through the proxy once a second. The calls must stop within 10 seconds, and the counter before export. Every case also needs a control: the same access works just before the cut, and another job's session survives it.

## Design points

D1 to D6, my first findings, are answered by proposal 001 and the interface rules in [sprint 1](../../docs/sprints/sprint-1.md). In short: the endpoint must confirm, the stop is ordered at 4 seconds by a separate path, containers count, the proxy is told, and a hold counts as not active.

These are still open, and sent to Atlas:

| # | Problem | Proposed fix |
|---|---|---|
| D7 | Export needs a running machine, because it signs in over SSH. If the fallback stopped the machine, starting it again also starts anything the handler set to run at boot. | Read the disk without booting the handler's system, or start it with outbound still blocked and treat the result as possibly changed after submission. |
| D8 | If the gateway, endpoint and proxy lose contact with the control plane, they keep access for up to 10 minutes. "Every time, within 10 seconds" is not true then. A machine stop helps on AWS, but not on a user's own offline computer. | State the exception, or shorten the 10 minutes. |
| D9 | "No way out" depends on the proxy being the only path. A blocked program could still signal through anything the handler can see, such as a log of refused requests or a detailed export error. | Refuse blocked machines before reading the request or looking up a name. Show the handler only fixed status codes after the cut. |
| D10 | When a new worker claims the job, it stays active with a higher number, so the `open=false` confirmation never happens. | Publish it as not active first, or require the same confirmation before the new number is let in. |

## Attacks to turn into tests

**Must** = needed for sprint 1 to pass. **Next** = needed before outside users. A case marked with a D number depends on that point.

### Sessions already open

| # | I would try | Expect | When |
|---|---|---|---|
| S1 | Keep an idle shell open, then type after the cut | Closed | Must |
| S2 | Hold several connections, and several sessions on one connection | All closed, not only the newest | Must |
| S3 | Stream output but stop reading, so the server's writes block | Closed on time; other jobs unaffected | Must |
| S4 | Ignore the close message and never reply | Socket closed anyway | Must |
| S5 | Cut during an SFTP upload | Upload stops; no later writes | Must |
| S6 | Request forwarding (`-L`, `-R`, sockets, agent) before the cut, at both the gateway and endpoint | Always refused; no listener left behind | Must |

### Programs left behind

"Gone" means stopped before the confirmation is given, and so before export.

| # | I would try | Expect | When |
|---|---|---|---|
| P1 | `nohup`, `setsid`, double fork, and the connector's own `start` command | Gone | Must |
| P2 | Fork continuously while being killed | Gone; one `pkill` pass is not enough | Must |
| P3 | Ignore SIGTERM | Gone | Must |
| P4 | Come back through cron, `at`, a systemd user service or a login script | Nothing starts while access is off | Next |
| P5 | `docker run -d --restart=always` | Gone | Must where the test machine has Docker, otherwise Next |
| P6 | Work through Postgres or Redis on the VM | Gone | Next |
| P7 | With root, replace the kill tool or lock out `hostd` | Machine stopped from outside. A confirmation from inside the VM can be forged here | Next |
| P8 | Keep a long download or upload open through the proxy, and start a new one | Both blocked within 10 seconds | Must, with the stand-in proxy |
| P9 | Keep changing `/job/out` during export | Export starts only after the confirmation | Must, with a stand-in export |
| P10 | Set a program to start at boot, then force a machine stop and an export | Outbound still blocked after the restart; nothing reaches the listener | Next, D7 |
| P11 | After the cut, put data in the host names of refused requests | No name lookup, and nothing the handler can see | Next, D9 |

### Getting back in

| # | I would try | Expect | When |
|---|---|---|---|
| C1 | Reuse an unexpired certificate, at the gateway and directly at the endpoint | Refused by each on its own | Must |
| C2 | Finish the handshake just as the cut happens | Refused or closed. Register the connection, then check the number again | Must |
| C3 | Ask whether my key is accepted, wait for the cut, then send the signature | Refused. See the note below | Must |
| C4 | Log in before the cut and open the first channel after it | Refused | Must |
| C5 | Cut while the endpoint is still dialling the VM | The late connection is closed, not joined | Must |
| C6 | Stall mid-handshake forever, many times | Login deadline; the limit does not block other jobs | Must |
| C7 | Request a certificate while the job is being submitted | Never a usable certificate for an inactive job. State and number are read together | Must for the check, Next for issuing |
| C8 | Use a certificate with no access number, a malformed one, a higher one, another job's name, a host certificate, the wrong signer, or a plain key | Refused | Must |
| C9 | Vary the destination: other job, capitals, trailing dot, IP address, other port | Refused | Must |
| C10 | Use the old certificate after a revision makes the job active again | Refused; only the new number works | Must |
| C11 | Let a new worker claim the job while the old one is connected | Old session and programs gone before the new one is admitted | Must, D10 |
| C12 | Keep using the job token for the API or outbound requests | Refused | Next |

**Note on C3.** I read `ssh/server.go` in `golang.org/x/crypto` v0.62.0. It remembers the result of `PublicKeyCallback` between the client's question and its signature on the same connection, so a check made only there can be out of date. Check again after `NewServerConn` returns. I saw no login deadline in that file either, so set one on the socket for C6.

### Broken or confused parts

| # | I would try | Expect | When |
|---|---|---|---|
| F1 | Freeze the gateway (`SIGSTOP`), cut, then resume it | Endpoint ends the session on time; nothing buffered gets through on resume | Must |
| F2 | Freeze the endpoint, cut, then resume it | Gateway ends the session and the proxy blocks on time. No confirmation is given, a machine stop is ordered at 4 seconds, and nothing is exported before it is confirmed | Must |
| F3 | Freeze both | Machine stop ordered at 4 seconds, by a path that uses neither. Record how long it takes | Must, with a stand-in stop |
| F4 | Crash the endpoint, cut while it is down, restart it | Leftover programs killed before it accepts anyone | Must |
| F5 | Restart either part and connect before it has a snapshot | Refused until the snapshot arrives | Must |
| F6 | Deliver updates late, twice or out of order | A lower number never restores access. At the same number, inactive wins | Must |
| F7 | Change a job between `Snapshot` and `Watch` | Change not missed, because `Watch` starts first | Must |
| F8 | End `Watch`, or leave it open but silent | Access dropped at 10 minutes. 15 seconds without a heartbeat counts as silent | Must, with a short test limit, D8 |
| F9 | Send traffic or reconnect to extend those 10 minutes | Not extended | Must |
| F10 | Answer the control plane with an old acknowledgement | Ignored. It must carry the job and access number, and be sent after the work is done | Next |
| F11 | Stay on a second gateway, or on an old `hostd` that was replaced | Every gateway must cut; the old host drops its sessions | Next |
| F12 | Let the user's computer sleep past the cut, then wake | Checked before any byte passes. Go's monotonic timers can stop during sleep | Next |
| F13 | Freeze the proxy, cut, then resume it | No confirmation while it is frozen. On resume it closes old connections before passing any buffered byte | Must, with the stand-in proxy |
| F14 | Leave one of two proxies uninformed | Not confirmed until every proxy confirms | Next |
| F15 | Run P2 or S3 on one job while cutting 50 others | All on time | Next |

## Running the tests

- Run the must-pass race cases (C2 to C5) many times with varied timing. One pass shows little.
- Run with Go's race detector on.
- Record the slowest time, not the average. Aim for 5 seconds, fail at 10. Record the machine stop separately.
- Local runs use a local SSH server, not a VM. They cannot show how long a machine takes to stop, or anything else about EC2. Report them as "shown locally".

## What I will check in the review

Each Must case has a test that fails when the control is removed. I will try that on a few, starting with C3, F2 and F6. No test may be skipped or given a longer limit to pass.

## What the review found

By Sable, 2026-12-30, on the finished code. I read `internal/access` and the access part of `internal/jobs`, and ran the suite. Removing the control behind C3, F2 or F6 makes its test fail.

I found no way for a handler to keep or regain a connection after the cut. In three cases, "programs stopped" could be confirmed when it wasn't true, and in one, a failed machine stop stayed silent. All four are fixed. I wrote the fixes myself, so they still need another reviewer. I also fixed three faults in the tests' own set-up that made them fail now and then: a port that could be taken, a freeze that hadn't taken effect yet, and access numbers used in a random order.

| Fault | Fix | Test |
|---|---|---|
| A program under another user ID was missed. The handler can get one from a setuid program, or from the `/etc/subuid` range that many systems give every user. I ran the second attack for real, without root or Docker: the cut-off was confirmed and the program kept running | Look at all of a process's IDs and at that range, and kill what is found | `TestProgramsUnderOtherIDs` |
| If the list of programs failed, that counted as "none left" | Only a list that holds the script itself counts | `TestProgramsCannotBeListed` |
| A leftover wake-up could start the kill before the sessions had closed, so a program started in between could be missed | Kill only after the sessions of that change are closed | `TestKillWaitsForSessionsToClose` |
| When every part confirmed but the machine that had to stop didn't, no alarm was raised | Alarm when an ordered stop isn't confirmed after 2 minutes | `TestControllerAlarmWhenStopFails` |

### Second review

By Quill, 2026-12-31, on those four fixes only. Undoing each fix makes its test fail. I found two more faults and fixed both, so these two need another reviewer.

| Fault | Fix | Test |
|---|---|---|
| A program can end its first thread and carry on in the others. `ps` then calls it a zombie, and the look for leftover programs skipped zombies. If nothing else of the handler's was running, the cut-off was confirmed and the program kept running. It takes no root, and the fault is older than the four fixes | A zombie counts as gone only once its last thread has ended | `TestProgramsThatLookDead` |
| The new alarm for a failed machine stop was also raised when the stop had worked but a proxy was still missing 2 minutes later | No stop alarm once the stop is confirmed | `TestControllerNoAlarmAfterStop` |

### Third review

By Sable, 2026-12-31, on Quill's two fixes only. Both close their fault, and undoing each makes its test fail. A zombie with one live thread, with threads that keep replacing each other, or in its own user namespace is found too. I found two more faults and fixed both. The first is older than these reviews. Quill then checked both: undoing each makes its test fail. The first covers only programs under the handler's own user ID, as the known issues explain.

| Fault | Fix | Test |
|---|---|---|
| A program that keeps handing over to a new process, fast enough, can end each one before `ps` has read it. The kill ran only when a look found something, so the cut-off was confirmed and the program kept running. It takes no root | Kill before every look, whatever the last one found | `TestProgramsThatOutrunTheList` |
| If the machine had been confirmed stopped and later calls couldn't confirm it again, the job waited with no alarm. Quill's alarm fix brought this in | Such a failure starts the two minutes again | `TestControllerAlarmWhenStopFailsLater` |

What is still open is in the [known issues](../../docs/known-issues.md).
