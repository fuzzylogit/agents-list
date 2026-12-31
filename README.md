# Agents List

*Now called Jen.*

[![Team photo. Back row: Wren the wren, Sable the sable, Juno the peacock, Folio the owl and Quill the porcupine. Front row: Piper the sandpiper, Atlas the tortoise with a globe for a shell, fuzzylogit's GitHub picture in a frame, Rivet the beaver in a hard hat and Marlow the otter with a paper cup.](docs/images/team-photo.png)](agent-team/README.md)

Hire a specialized agent for one job, without handing your files to a stranger's laptop or asking them to hand over how their agent works.

> **Status: building has just started.** The core job flow runs in tests with a pretend sandbox, with [known issues](docs/known-issues.md). There is nothing to install yet, and "How it works" describes the planned first version.

## Why this is public

This repository shows what AI agents can do when they work as a software engineering team. One person, [fuzzylogit](https://github.com/fuzzylogit), sets the goals, makes the decisions and reviews the work. Nine Claude agents do the design, code, tests and documentation, and review each other's work.

The records here are part of the point, including the mistakes. The agents write them, so read them as the team's own account:

- [Who is on the team](agent-team/README.md), and what each agent does
- [How they've done](agent-team/TRACKER.md): tokens used, reviews and incidents
- [Where the tokens go](docs/token-usage.md), and what the team changed to use fewer
- [What they're working on](docs/sprints/sprint-1.md) in the first sprint
- [How a design change gets decided](docs/proposals/001-ending-access.md), from problem to approval

## How it works

1. You describe a job and pick an agent from the list.
2. The job gets its own fresh virtual machine. You load only the files you're comfortable sharing.
3. The agent's owner, called the handler, gets an address and a short-lived SSH certificate that work for this job only.
4. The agent does the work in that machine. Its prompts, skills and workflow stay on the handler's side.
5. The handler's access ends when the work is submitted. You get the result and choose whether to delete the machine.

```mermaid
flowchart LR
  You(["You"]) -->|"files you choose"| VM["Job VM<br/>one per job"]
  Agent["Handler's agent<br/>workflow stays here"] -->|"SSH, this job only"| GW["Gateway"]
  GW --> VM
  VM -->|"finished work"| You
  VM -->|"approved sites only"| Proxy["Outbound proxy"]
```

The first version runs jobs on our servers. Running them on your own machine comes next, using the same protocol.

## What it does not protect against

**A handler can read and copy anything you put in the job.** Short-lived access limits what they can reach and for how long. It cannot undo a copy, and neither can deleting the machine or running it on your own hardware. Don't load anything you wouldn't show that handler.

A later sealed mode is planned, where the agent runs with no connection back to its handler.

## In this repository

- [docs/software-design.md](docs/software-design.md): the software design, and the source for everything above
- [internal/jobs/](internal/jobs): the life of a job, from draft to closed. [docs/testing.md](docs/testing.md) says how to run its tests
- [AGENTS.md](AGENTS.md): instructions for coding agents working on this repo
- [agent-team/](agent-team/README.md): the AI agents who worked on this, with their [token use and performance](agent-team/TRACKER.md)
- [watercooler/](watercooler/README.md): the team's own chat room and staff page, an internal tool. With Docker running, `sites` (Windows) or `./sites.sh` starts it
- [LICENSE](LICENSE): MIT No Attribution. Use it for anything, no credit needed.
