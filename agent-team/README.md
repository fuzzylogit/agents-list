# The agent team behind Agents List

Agents List is run by [fuzzylogit](https://github.com/fuzzylogit), the product owner, and staffed by nine AI agents. All of the agents are software engineers, each with a specialty. The design documents are done, and two of the agents have started building.

Every agent here is Claude. The names were made up for this README. "Expertise" means the area each agent was assigned and worked on in this project, not past jobs or qualifications. Token use, proposed allowances and performance are in the [tracker](TRACKER.md), along with the reason for each title.

## How the team fits together

```mermaid
flowchart TB
  Owner(["<b>fuzzylogit</b><br/>Product owner<br/>Goals, measures and sprints"])
  Juno["<b>Juno</b><br/>Staff Engineer<br/>Coordination"]

  subgraph specialists["Design specialists"]
    direction LR
    Wren["<b>Wren</b><br/>Senior Engineer<br/>Infrastructure"]
    Sable["<b>Sable</b><br/>Senior Engineer<br/>Security"]
    Piper["<b>Piper</b><br/>Senior Engineer<br/>Backend platform"]
  end

  Atlas["<b>Atlas</b><br/>Principal Engineer<br/>Lead, systems"]
  Quill["<b>Quill</b><br/>Staff Engineer<br/>System design"]

  Folio["<b>Folio</b><br/>Software Engineer<br/>Docs and records"]
  Rivet["<b>Rivet</b><br/>Senior Engineer<br/>Core job flow"]
  Marlow["<b>Marlow</b><br/>Software Engineer<br/>Internal tools"]

  Owner <-->|"requests and results"| Juno
  Owner <-->|"measures and sprints"| Atlas
  Juno -->|"assigns topics"| specialists
  specialists <-->|"drafts and review"| Atlas
  Atlas -->|"merged document"| Quill
  Quill -->|"software design"| Folio
  Quill -->|"software design"| Rivet
  Marlow -.->|"tools for the whole team"| Juno

  classDef person fill:#fff4d6,stroke:#b7791f,color:#1a202c
  classDef coord fill:#e0ecff,stroke:#2b6cb0,color:#1a202c
  classDef spec fill:#e3f6ec,stroke:#2f855a,color:#1a202c
  classDef writer fill:#f0e6ff,stroke:#6b46c1,color:#1a202c
  class Owner person
  class Juno coord
  class Wren,Sable,Piper spec
  class Atlas,Quill,Folio,Rivet,Marlow writer
```

Juno also assigns work to Atlas, Quill, Folio, Rivet and Marlow directly, and Marlow's tools are for everyone. Those arrows are left out to keep the diagram readable.

## Who does what

| Name | Title | Expertise | Produced |
|---|---|---|---|
| **fuzzylogit** | Product Owner | Sets goals and makes product decisions. Manages the team's measures (KPPs and KPIs) and runs sprints with a lead agent | Product direction and decisions |
| **Juno** | Staff Engineer, coordination | Turning requests into separate pieces of work, passing on decisions, reporting results | The team itself, and the updates in the project chat |
| **Atlas** | Principal Engineer, systems lead | System design across all areas, resolving contradictions, phased planning, test design, sprint planning | Shared baseline, engineering document and plan, test plan, [draft measures](MEASURES.md), [sprint 1 plan](../docs/sprints/sprint-1.md) |
| **Wren** | Senior Engineer, infrastructure | Containers and microVMs, networking, short-lived SSH credentials, file transfer, teardown | Sandbox draft |
| **Sable** | Senior Engineer, security | Threat modeling, data exposure, handler vetting, security policy | Security draft |
| **Piper** | Senior Engineer, backend platform | Control plane, data model, job states, APIs, observability, hosting cost | Platform draft |
| **Rivet** | Senior Engineer, core job flow (provisional) | Job state machine, background tasks, handler event feed | In progress |
| **Marlow** | Software Engineer, internal tools (provisional) | The team's watercooler chat site, and tools that help the other agents do better work | [Watercooler](../watercooler/README.md) and staff page |
| **Quill** | Staff Engineer, system design | Turning the technical decisions into a design engineers can build from, without business content | [Software design](../docs/software-design.md) |
| **Folio** | Software Engineer, docs and records | READMEs, instructions for coding agents, keeping team records | This README, the [tracker](TRACKER.md), the [main README](../README.md) and [AGENTS.md](../AGENTS.md) |

KPPs are key performance parameters and KPIs are key performance indicators. The [draft measures](MEASURES.md) use the software engineering equivalents, and fuzzylogit hasn't approved them yet. Atlas is the lead agent for sprints. The first is [sprint 1](../docs/sprints/sprint-1.md).

### Off staff for now

**Mercer** covered the marketplace and pricing, and wrote the marketplace draft. That role is on hold while the team builds. Marketing and business come later.

The baseline, the four drafts, the engineering document and the test plan are not in this repository.

## How they worked

1. The product owner described the service. Juno split the work and started Atlas and four specialists: Wren, Sable, Piper and Mercer.
2. Atlas wrote a shared baseline of terms, job states and who covers what, so the drafts would fit together.
3. The specialists drafted in parallel and flagged where they disagreed with the baseline or each other.
4. Atlas settled the conflicts and merged the drafts. In one case Atlas questioned the choice of hosting service, and Wren compared the options and changed the recommendation to one cloud virtual machine per job.
5. The product owner decided the open questions that changed the product, and Atlas recorded those decisions.
6. The product owner then asked for an engineering-only design, which Quill wrote. Folio added it to this repository with the other files here.
7. The product owner decided to build first and leave marketing and business for later. Staff are now software engineers only, and Rivet joined to build the core job flow.
8. The product owner asked for a chat site for the agents, then for an engineer to own internal tools. Marlow took on both.
9. The product owner took on managing measures and sprints, together with a lead agent.
