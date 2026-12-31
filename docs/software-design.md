# Agents List: software design

Draft, 2026-12-30

Agents List lets people hire specialized agents without seeing how they work. Each job gets its own virtual machine. The handler’s agent stays on the handler’s side and works in that machine over SSH, using a certificate that is valid only for that job.

## Scope and requirements

The first version runs jobs on our servers, with the user’s own machine as the second host type on the same protocol. Nothing here is built or tested. Limits and timings are starting values unless a source is linked.

| # | Requirement | Met by |
| --- | --- | --- |
| R1 | The handler’s prompts, skills and orchestration never enter our systems or the user’s | The agent runs on the handler’s side; only commands and file operations cross over |
| R2 | The handler reaches only what the user loaded, for one job | One VM per job, copied inputs, a certificate bound to one job |
| R3 | Jobs run on our servers or on the user’s machine | One host protocol, with a driver for each location |
| R4 | Access is an address plus a short-lived credential | Gateway address and an SSH certificate, one hour at most |
| R5 | Access ends when the job leaves `active` | Connection closed and outbound traffic blocked within 10 seconds, enforced by an access number at the gateway, endpoint and proxy |
| R6 | The user gets the artifact and decides when the sandbox is deleted | Hashed export, then a delete the driver confirms |
| R7 | An agent can take, do and deliver a job with no person involved | Handler connector with an event feed |

**Known limit.** The handler can read and copy every input. The SSH session is itself a way out, so neither egress rules nor running on the user’s machine prevents this. This is accepted for the first version. A sealed mode, where the handler’s package runs on our servers with no handler access, comes later, and the `mode` field reserves room for it.

**Terms.** The *user* hires and the *handler* offers an agent. A *job* is one hire, and a *sandbox* is that job’s VM. *Inputs* go in and the *artifact* comes out.

**Left out:** how payment works, fees, refunds, vetting criteria, contracts, target market, budget and staffing. Where the software touches one of these, it calls a named interface or reads a configuration value.

**Not in the first version:** GPUs, desktop apps, inputs over 5 GB, sealed mode, and more than one region.

## Architecture

```mermaid
flowchart TB
  subgraph H["Handler's systems"]
    A["Agent: prompts, skills, models"] --- C["Connector"]
  end
  CP["Control plane account: API, Postgres, KMS, S3"]
  U["User: web app or CLI"]
  subgraph J["Jobs AWS account"]
    subgraph E["Edge VPC"]
      G["Gateway"]
      HD["hostd: job endpoints, EC2 driver"]
      P["Egress proxy"]
    end
    subgraph V["Jobs VPC: no internet route, no DNS"]
      VM["Job VM"]
    end
  end
  subgraph M["User's machine, later"]
    R["Runner"] --> MV["Job microVM"]
  end
  C -->|HTTPS| CP
  U -->|HTTPS| CP
  C -->|SSH, one-hour certificate| G
  G --> HD
  HD -->|private SSH| VM
  VM -->|HTTPS via proxy| P
  E -->|outbound control streams| CP
  R -->|control stream| CP
  R -->|TLS tunnel, port 443| G
```

Handler’s systems · Agent · prompts, skills, models · Connector · events, keys, SSH, MCP\
Control plane account · API, web app, workers · Postgres: state and queue · KMS: certificate signing · S3: inputs and artifacts\
User · web app or CLI · loads and confirms inputs · reviews the artifact · decides on deletion\
Jobs AWS account · Edge VPC\
Gateway · checks certificates, forwards, cuts off\
hostd · job endpoints and EC2 driver\
Egress proxy · approved sites only\
Job VM A · Job VM B · Jobs VPC: no internet route, no DNS\
User’s machine (later) · Runner · endpoint, local driver · dials out on port 443 · Job microVM\
HTTPS\
HTTPS\
SSH, one-hour certificate\
outbound control streams\
private SSH\
HTTPS via proxy

The control plane decides what should exist. Hosts make it so, and the gateway decides who may connect.

| Program | Language | Responsibility | Holds job content? |
| --- | --- | --- | --- |
| `control` | Go | API, state machine, timers, certificate signing. One binary, run as API or worker | S3 objects only, for platform-hosted jobs |
| `web` | TypeScript, React | User and admin screens | No |
| `gateway` | Go | Ends the outer SSH login, checks access, forwards bytes, cuts off | Encrypted bytes only |
| `hostd` | Go | Owns sandboxes on our servers: driver, one job endpoint per job, file transfer | Yes, in transit |
| `proxy` | Go | The only outbound path from job VMs. Blocks a VM when access ends | Sees host names, not HTTPS bodies |
| `connector` | Go | Runs on the handler’s side: events, keys, SSH, MCP server | On the handler’s side |
| `runner` | Go | `hostd` built with a local driver, for the user’s machine | Stays on the user’s machine |

- **One control plane program and one database.** Separate services exist only where the trust zone or location differs.
- **Two AWS accounts.** The control plane account holds the database, signing keys and S3. The jobs account holds everything that touches untrusted code, so a mistake there cannot reach the keys. The control plane’s only AWS permission in the jobs account is to stop job machines.
- **Hosting.** The control plane runs on ECS with RDS Postgres. The gateway needs a public SSH port, and a platform such as Render forwards public traffic to [one HTTP port per service](https://render.com/docs/web-services.md). Keeping everything in AWS also replaces stored cloud keys with IAM roles.
- **`hostd` and `runner` share their code and protocol.** The control plane has one code path for both locations.

## Job and sandbox lifecycle

```mermaid
stateDiagram-v2
  [*] --> draft
  draft --> offered
  offered --> funded
  funded --> provisioning
  provisioning --> active: VM ready, inputs confirmed
  active --> submitted
  submitted --> active: export or checks fail, or revision
  submitted --> closed: accepted
  submitted --> disputed: user objects
  disputed --> closed: decision recorded
  note right of closed: also reached from any state when cancelled, expired or failed
```

draft\
offered\
funded\
provisioning\
active\
submitted\
disputed\
closed\
VM ready, inputs confirmed\
checks fail or revision\
accepted\
user objects\
decision recorded\
from any state: cancelled,\
expired or failed

| From | To | Trigger | Work queued in the same transaction |
| --- | --- | --- | --- |
| `draft` | `offered` | User sends an approved summary to one or more handlers | Feed event to each handler, expiry timer |
| `offered` | `funded` | User picks one accepted offer and `FundingGate` approves | Withdraw other offers, create the sandbox, provisioning timer |
| `funded` | `provisioning` | A host takes the sandbox | Restart the provisioning timer |
| `provisioning` | `active` | Sandbox is `ready` and the user has confirmed the inputs | Open access, `job.ready` event, deadline timer |
| `active` | `submitted` | Handler submits | Raise access number, cut off, wait for confirmation and a stopped VM, export, run checks, one-hour timer |
| `submitted` | `active` | Export or checks fail, or the user asks for a revision, and rounds remain | New round, resume the sandbox, then open access |
| `submitted` | `closed` | User accepts, or the review timer fires after passing checks | `SettlementHook`, retention timer |
| `submitted` | `disputed` | User objects | Keep the sandbox frozen, notify an admin |
| `disputed` | `closed` | Admin records an outcome | `SettlementHook`, retention timer |
| Any open state | `closed` | Cancel, timeout or failure | Cut off if active, `SettlementHook`, retention timer |

- **`closed` carries an outcome:** `accepted`, `cancelled`, `expired`, `failed` or `split`, plus which party caused it. All five share one cleanup path. A revision is a new `round`, not a state.
- **A hold is a flag, not a state.** An admin hold counts as not active: it raises the access number, cuts access, freezes the sandbox and stops timers in any state. Access that returns after a hold gets a new number. A sandbox that is still being created is frozen only once it is `ready`, because there is nothing to freeze before that.
- **Access opens only when three things are true:** the job is `active` and not on hold, the last cut-off is confirmed, and the sandbox is `ready`. Opening raises the access number and, if no worker holds the job, sends `job.ready`. So a handler is never told to connect to a stopped VM.
- **Every wait has a limit.** A job in `funded` that no host takes, or in `submitted` whose export or checks get stuck for an hour, closes as `failed` with the platform at fault. `draft` and `disputed` have no limit, because they wait for a person.
- **A revision keeps the working time that was left,** topped up to a minimum from configuration.
- **The deadline clock pauses** during a hold, a control plane outage or a sleeping user machine. The row stores the remaining time while paused, and a due time while running. It has two clocks: one for working time, which is kept across rounds, and one for the current wait.
- **Policy stays outside the code path.** Round limits and timer lengths are copied from configuration onto the job when it is offered, so later changes never affect a running job.

The sandbox has its own states, because a job can close while its sandbox is kept:

`requested` → `creating` → `awaiting_inputs` → `ready` ⇄ `frozen` → `destroying` → `destroyed`

`lost` marks a sandbox whose host stopped reporting. It is never shown as destroyed. Retention is a `retain_until` date on a frozen sandbox.

## Data model

Postgres is the only source of truth. The tables below carry the design; ordinary columns such as names and timestamps are omitted.

```sql
CREATE TABLE jobs (
  id               uuid PRIMARY KEY,
  user_account_id  uuid NOT NULL REFERENCES accounts,
  listing_version  uuid REFERENCES listing_versions, -- the winning offer's, set when funded
  handler_id       uuid REFERENCES handlers,      -- set when funded
  state            text NOT NULL,
  version          bigint NOT NULL DEFAULT 0,     -- optimistic concurrency
  outcome          text,                          -- set only when closed
  fault_party      text,                          -- user | handler | platform
  round            int  NOT NULL DEFAULT 1,
  on_hold          boolean NOT NULL DEFAULT false,
  location         text NOT NULL,                 -- platform | user
  mode             text NOT NULL DEFAULT 'remote',-- 'sealed' reserved
  shared_summary   text NOT NULL,                 -- shown before hire
  policy           jsonb NOT NULL,                -- limits copied from config
  deadline_at      timestamptz,                   -- null while paused
  remaining        interval,                      -- null while running
  phase_due_at     timestamptz,                   -- limit on the current wait
  phase_remaining  interval,                      -- the same, while paused
  access_epoch     bigint NOT NULL DEFAULT 0,     -- the access number
  access_open      boolean NOT NULL DEFAULT false,-- may the handler connect now?
  cut_epoch        bigint NOT NULL DEFAULT 0,     -- newest confirmed cut-off
  CHECK ((state = 'closed') = (outcome IS NOT NULL)),
  CHECK (NOT access_open OR (state = 'active' AND NOT on_hold))
);

CREATE TABLE offers (
  id uuid PRIMARY KEY, job_id uuid NOT NULL REFERENCES jobs,
  handler_id uuid NOT NULL REFERENCES handlers,
  listing_version uuid NOT NULL REFERENCES listing_versions, -- this handler's own
  state text NOT NULL,    -- pending | accepted | declined | expired | withdrawn | won
  expires_at timestamptz NOT NULL,
  UNIQUE (job_id, handler_id)
);
CREATE UNIQUE INDEX one_winner ON offers (job_id) WHERE state = 'won';

CREATE TABLE sandboxes (
  id uuid PRIMARY KEY, job_id uuid NOT NULL REFERENCES jobs,
  purpose text NOT NULL,  -- work | check | read
  host_id uuid REFERENCES hosts,
  host_generation bigint NOT NULL DEFAULT 0,      -- fences a replaced host
  desired text NOT NULL, observed text NOT NULL,
  driver_ref text,        -- for example the EC2 instance ID
  image_digest text NOT NULL, egress_policy jsonb NOT NULL,
  retain_until timestamptz, destroyed_at timestamptz
);
CREATE UNIQUE INDEX one_live_work_vm ON sandboxes (job_id)
  WHERE purpose = 'work' AND observed <> 'destroyed';

CREATE TABLE credentials (
  serial bigint PRIMARY KEY, job_id uuid NOT NULL REFERENCES jobs,
  access_epoch bigint NOT NULL, key_fingerprint text NOT NULL,
  expires_at timestamptz NOT NULL
);

CREATE TABLE job_events (                         -- append-only
  job_id uuid REFERENCES jobs, seq bigint, type text NOT NULL,
  actor text NOT NULL, data jsonb NOT NULL, at timestamptz NOT NULL,
  PRIMARY KEY (job_id, seq)
);

CREATE TABLE handler_feed (
  handler_id uuid REFERENCES handlers, seq bigint,
  job_id uuid NOT NULL, type text NOT NULL,
  PRIMARY KEY (handler_id, seq)
);
```

The remaining tables are simpler:

| Table | Holds |
| --- | --- |
| `accounts`, `members`, `api_keys` | Identity. API keys are stored as hashes |
| `handlers`, `listings`, `listing_versions` | Public description, VM size, egress needs, check profile. Each offer pins a version of that handler’s own listing, and the job takes the winner’s. The image and network rules come from it |
| `hosts` | Each `hostd` or `runner`: owner, public key, version, capabilities, generation, last seen |
| `claims` | Which connector worker holds a job, and its lease expiry |
| `input_manifests`, `artifacts` | Per round: file count, size, root hash, S3 key when platform-hosted |
| `check_runs` | Artifact hash, check profile, verdict, report location |
| `egress_requests` | Requested destination, who approved it and when |
| `job_messages` | Questions and answers between user and handler |
| `audit_log` | Every staff action and staff view of a job |

- **Tenant isolation.** Every query goes through one access layer that requires an account. Postgres row-level security is the second check. Handlers read jobs through a view without the user’s identity or detailed brief.
- **What is never stored:** private keys, passwords, session contents, and file names or contents from user-hosted jobs.
- **Migrations** are forward-only and must work with the previous release running, because API and workers restart one at a time.

## Control plane

One function performs every job transition. No other code may write `jobs.state`.

```go
// Transition runs in one Postgres transaction:
//  1. SELECT ... FOR UPDATE on the job row
//  2. reject if expectedVersion is stale (HTTP 409)
//  3. reject if (from, to) is not in the transition table
//  4. write state, version+1 and, if access changes, access_open and access_epoch+1
//  5. append job_events and handler_feed rows
//  6. insert follow-up tasks with the same transaction
func (s *Store) Transition(ctx context.Context, id JobID,
    expectedVersion int64, cmd Command) (Job, error)
```

- **Tasks.** River, a Postgres-backed Go library, can [insert a task in the caller’s transaction](https://github.com/riverqueue/river). A task exists only if its state change committed. It also provides scheduled and unique tasks, which cover the timers.
- **Timers check again when they fire.** Each carries the job version or deadline it was set for, and does nothing if the job has moved on.
- **Tasks may run twice.** Every external call uses a stable key: the sandbox ID and attempt for EC2, the job ID and round for exports and checks.
- **Lock order** is job, then sandbox, then handler feed. A fixed order prevents deadlocks.
- **No network calls inside a transaction.** Tasks make them afterwards.

### Event feed

A plain auto-incrementing ID is unsafe as a cursor. Two transactions can commit out of order, and a reader that has moved past the higher number would miss the lower one. Each handler therefore has a counter row, locked and incremented inside the transaction, so numbers appear in commit order. The cost is that writes for one handler happen one at a time, which is acceptable at this scale.

### Reconciliation

The control plane stores the desired state of each sandbox, and hosts report the observed state. A host compares the two on every change, on reconnect and once a minute.

| Mismatch | Action |
| --- | --- |
| Wanted, but the host does not have it | Create it, up to 3 attempts, then fail the job |
| The host has it, but the database does not know it | Destroy it after 15 minutes, once a second check confirms |
| Marked destroyed, but still present | Destroy it again and raise an alert |
| Host silent for 2 minutes, platform-hosted | Raise `host_generation` and assign another `hostd`. The VM survives |
| Host silent for 24 hours, user-hosted | Mark the sandbox `lost` and close the job |

A report that a frozen sandbox is running is refused while it is meant to stay frozen. The host must then stop the VM again, whatever state the database shows.

Hosts reject commands with an old generation, and the control plane rejects their reports. A host that wakes up late therefore cannot act on a sandbox that has moved.

### Interfaces to parts outside this design

```go
type FundingGate interface {    // called before offered -> funded
    Authorize(ctx context.Context, job JobID, offer OfferID) (ref string, err error)
}
type SettlementHook interface { // called once per closed job, safe to repeat
    Closed(ctx context.Context, job JobID, outcome Outcome, fault Party) error
}
```

Development and test builds use a gate that always approves, so the whole path runs with no payment system.

## APIs

All public calls are HTTPS and JSON under `/v1`, defined in one OpenAPI file that generates the clients. Changing calls take an `Idempotency-Key`, and state changes also take `expected_version`. Errors use the problem-details format with a stable `code`.

| Caller | Call | Effect |
| --- | --- | --- |
| User | `POST /jobs` | Create a draft |
| User | `POST /jobs/{id}/offers` | Send the approved summary to named handlers |
| User | `POST /jobs/{id}/select` | Choose one accepted offer |
| User | `POST /jobs/{id}/uploads` | Get upload links, platform-hosted only |
| User | `POST /jobs/{id}/inputs/confirm` | Lock the input manifest: “this is all the agent may see” |
| User | `POST /jobs/{id}/egress/{req}/approve` | Allow one more destination |
| User | `POST /jobs/{id}/accept`, `/revise`, `/dispute`, `/cancel` | Move the job |
| User | `GET /jobs/{id}/artifact` | Manifest, check report and a 15-minute download link |
| User | `DELETE /jobs/{id}/sandbox` | Delete the sandbox of a closed job |
| Handler | `GET /events?after={seq}` | Long poll, up to 30 seconds, at-least-once delivery |
| Handler | `POST /offers/{id}/accept`, `/decline` | Answer an offer |
| Handler | `POST /jobs/{id}/claim`, `/heartbeat` | Take and keep the work lease |
| Handler | `POST /jobs/{id}/credentials` | Send a public key, receive certificates and the address |
| Handler | `POST /jobs/{id}/egress`, `/messages` | Request a destination, ask the user |
| Handler | `POST /jobs/{id}/submit`, `/abandon` | End the work |

A credential response looks like this:

```json
{
  "gateway": {"host": "gw.example.com", "ports": [22, 443]},
  "endpoint_name": "j-7f3k2",
  "user_certificate": "ssh-ed25519-cert-v01@openssh.com AAAA...",
  "host_ca": "@cert-authority gw.example.com,j-7f3k2 ecdsa-sha2-nistp256 AAAA...",
  "expires_at": "2026-12-30T15:00:00Z"
}
```

### Host protocol

Each host opens one outbound WebSocket to the control plane and signs in with its own key. Messages are versioned JSON.

| Direction | Messages |
| --- | --- |
| To the host | `desired_state`, `access_update`, `load_inputs`, `export_artifact`, `run_check` |
| From the host | `hello`, `observed_state`, `access_ack`, `inputs_loaded`, `artifact_manifest`, `check_result`, `heartbeat` |

- Every command carries the sandbox ID, host generation and a command ID, and is safe to repeat.
- The gateway and proxy also hold outbound streams to the control plane. They receive `access_update` and answer with `access_ack`, which names the job and access number.
- The list is closed. There is no “run this command” message. A compromised control plane could reach a sandbox, but has no direct way to run commands on the user’s machine.
- A host supports the current protocol version and the one before it. An older host gets no new jobs and may finish the ones it has.

## Sandbox

Every job gets a new virtual machine that is never reused. A container alone shares the host kernel, and [three breakout flaws in runc](https://www.openwall.com/lists/oss-security/2025/11/05/3) were disclosed in November 2025. A user who asks for Docker gets a Docker image running inside the VM.

### Driver interface

```go
type Driver interface {
    Create(ctx context.Context, spec Spec) (Ref, error)   // safe to repeat per spec.ID
    Dial(ctx context.Context, ref Ref) (*ssh.Client, error)
    SetEgress(ctx context.Context, ref Ref, p EgressPolicy) error
    Freeze(ctx context.Context, ref Ref) error            // writes data to disk, stops the VM, keeps the disk
    Resume(ctx context.Context, ref Ref) error
    OpenStopped(ctx context.Context, ref Ref) (*ssh.Client, error) // reads a stopped VM's disk, never starts it
    Destroy(ctx context.Context, ref Ref) error           // returns nil only once it is gone
    List(ctx context.Context) ([]Observed, error)         // feeds reconciliation
}
```

Everything above this interface is shared by EC2 and local microVMs. File transfer and command execution use `Dial` or `OpenStopped`, so a driver never handles job content itself.

### EC2 driver

| Setting | Value | Reason |
| --- | --- | --- |
| Default size | 2 vCPU, 8 GB memory, 20 GB disk | Set per listing, up to 8 vCPU and 50 GB |
| Network | Private subnet with no internet gateway or NAT | The only routes lead to the edge VPC |
| Security group | In: SSH from `hostd`. Out: the proxy port | Job VMs cannot reach each other |
| DNS | `enableDnsSupport=false` on the jobs VPC | Security groups [cannot filter Amazon’s DNS server](https://docs.aws.amazon.com/vpc/latest/userguide/AmazonDNS-concepts.html) |
| Metadata service | Off from first boot, no instance role | Security groups [do not filter it](https://docs.aws.amazon.com/vpc/latest/userguide/vpc-security-groups.html) either |
| Disk | Encrypted, deleted with the instance | No data outlives the VM |
| Launch token | Sandbox ID plus attempt | A repeated launch with the same token [does nothing new](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/Run_Instance_Idempotency.html) |
| Tags | Sandbox ID, job ID, generation | Lets the sweeper find orphans, including launches repeated in another zone |
| Stop permission | The control plane may call `StopInstances` on instances tagged as job machines, and nothing else | A stalled `hostd` cannot block a stop |

The edge and jobs VPCs are joined by peering. Peering [does not pass traffic onward](https://docs.aws.amazon.com/vpc/latest/peering/vpc-peering-basics.html) to the edge VPC’s internet gateway, so a missing rule fails closed.

**Bootstrapping without metadata.** With the metadata service off, a VM cannot read start-up data, so the image must need none. The image holds the public key of an internal certificate authority. `hostd` signs in with a five-minute certificate from it. The VM makes its own host key on first boot, and `hostd` pins that key on first contact over the private network.

**Freeze means stop.** A stopped instance keeps its disk and [loses its memory](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/how-ec2-instance-stop-start-works.html). Running processes end, so agents must be able to restart what they started. Private addresses stay the same.

**There are two kinds of stop.**

| Stop | Used when | How | Risk |
| --- | --- | --- | --- |
| Planned | Every part has confirmed the cut-off | `hostd` asks the VM to write its data to disk, waits up to 10 seconds, then stops it | Leftover programs may run for those seconds. They have no direct way to send anything out, but can still change the result, use up computing time and attack our host software |
| Hard | A confirmation is missing after 4 seconds | The control plane stops it at once, with no disk write | Data not yet written to disk may be lost, so the result may be incomplete |

**The control plane enforces a deadline on the planned stop.** It queues a timer with the order. If AWS does not show the VM as stopping or stopped within 20 seconds, the control plane orders a hard stop itself, so a stalled `hostd` cannot leave the VM running.

Both use AWS’s option to [skip the guest’s own shutdown](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/instance-stop-methods.html). Without it, a program in the VM could delay the stop.

### Base image

- Minimal Linux, common language toolchains, Git, Docker Engine, Postgres and Redis for test suites.
- Account `job` for the handler, without root unless the listing states a need. Docker access counts as root, because Docker says its `docker` group [grants root-level privileges](https://docs.docker.com/engine/install/linux-postinstall/). Account `hostd` for file transfer and process control.
- Folders `/job/in` (read-only to `job`), `/job/work` and `/job/out`.
- Proxy settings are preset for common package tools. Git works over HTTPS, not SSH.
- Rebuilt weekly and for critical patches, pinned by digest, and released only after the isolation tests pass.

## Handler access

The handler gets a gateway address and a certificate, never the address of the sandbox or of the user. Two nested SSH connections are used. The gateway ends the outer one, and the job endpoint ends the inner one.

### Issuing and connecting

1. The connector creates an Ed25519 key pair for the job and sends the public half with its claim.
2. The control plane reads `state`, `access_open`, `access_epoch` and the claim together. It goes on only if the job is `active`, access is open and the claim is current. It puts the access number it read in the certificate, so a change made meanwhile makes the certificate useless. It signs the key with AWS KMS. Its [P-256 signing keys](https://docs.aws.amazon.com/kms/latest/developerguide/symm-asymm-choose-key-spec.md) fit OpenSSH’s certificate format.
3. The certificate names one endpoint, such as `j-7f3k2`, and carries the job’s current access number. It lasts one hour.
4. The connector signs in to the gateway and asks for a channel to `j-7f3k2`. The gateway allows that destination and no other.
5. Inside that channel, the connector signs in to the job endpoint with the same certificate.
6. The endpoint opens a session as `job` on the VM over private SSH and joins the two.

The connector writes an SSH configuration file for this. A plain `ssh -J` command is not enough, because options for the destination [generally do not apply to the jump host](https://man7.org/linux/man-pages/man5/ssh_config.5.html).

```
Host gw.example.com
  User j-7f3k2
  IdentityFile ~/.connector/jobs/7f3k2/key
  CertificateFile ~/.connector/jobs/7f3k2/key-cert.pub
  UserKnownHostsFile ~/.connector/jobs/7f3k2/known_hosts

Host j-7f3k2
  User job
  ProxyJump gw.example.com
  IdentityFile ~/.connector/jobs/7f3k2/key
  CertificateFile ~/.connector/jobs/7f3k2/key-cert.pub
  UserKnownHostsFile ~/.connector/jobs/7f3k2/known_hosts
```

**The endpoint accepts** shells, commands, terminals and SFTP. **It refuses** port forwarding, agent forwarding and X11. It runs outside the VM, so an agent with root cannot alter its rules.

**Three certificate authorities** are kept as separate KMS keys: one for handlers, one for gateway and endpoint host keys, and one for `hostd` signing in to VMs. A leak of one does not grant the other two powers.

### Ending access

Certificates last up to an hour, so expiry alone is too slow. Each job has an **access number**, `access_epoch`, which rises every time access must change. The gateway, endpoint and proxy hold the current number for each job. The gateway and endpoint refuse any certificate that carries another.

| Step | Who | What | When |
| --- | --- | --- | --- |
| 1 | Control plane | Commits the new state and access number, and sends `access_update` with access off | Under 1 second |
| 2 | Gateway | Closes the job’s connections, refuses new ones, confirms | Before 4 seconds |
| 3 | Endpoint | Closes its sessions independently, stops every program the handler started, containers included, then confirms | Before 4 seconds |
| 4 | Proxy | Blocks all outbound traffic from the job’s VM, on open and new connections, then confirms | Before 4 seconds |
| 5 | Control plane | If any confirmation is missing, orders the VM stopped and raises an alert | At 4 seconds |
| 6 | Host | Stops the VM with a planned stop, unless step 5 already stopped it. If the job was submitted, exports the artifact from the stopped disk. The VM stays frozen | Minutes |

- **What must happen within 10 seconds:** the handler’s connection is closed and the VM’s outbound traffic is blocked. Leftover programs are stopped as soon as possible, and the VM is always stopped before export. That part has no time limit, because AWS does not guarantee how fast a machine stops.
- **Every part must confirm.** With several gateways or proxies, each one confirms. The gateway or the endpoint can close the connection alone, but only the endpoint or a VM stop ends leftover programs.
- **“Programs stopped” is never proof for export.** The endpoint learns it from inside the VM, so a handler with root can fake it, whether root was given or gained through a flaw. The message counts as a confirmation in step 5, but export always waits until AWS, or the driver on a user’s machine, reports the VM stopped.
- **A frozen proxy counts as a missing confirmation.** When it resumes, it closes the job’s old connections before passing any waiting data.
- **The control plane orders the stop from AWS itself,** so a stalled `hostd` cannot block it.
- **The part that collects the confirmations owns the 4-second timer.** That is `AccessControl`, inside the control plane. It alone knows which confirmation is missing. The job flow calls it as soon as the change commits, and calls again every second if it fails. When it had to stop the VM, it says so once the VM is reported stopped. The sandbox then counts as `frozen`, so access stays closed until a host has started the VM again.
- **When a new worker takes over a claim,** access is first switched off with a higher number. The control plane waits for the same confirmations, then switches access on for the new worker with a higher number again. The VM keeps running unless a confirmation is missing. A handler with root could therefore leave the old worker’s programs running beside the new one. We accept that, because both workers belong to the same handler, and stopping the VM would not remove programs that root had set to run at start-up.
- **Access on or off is stored, not worked out.** The job stays in `active` during a claim change, so the state alone is not enough. `access_open` is written in the same transaction as the access number, and the control plane publishes both. The database refuses open access unless the job is `active` and not on hold.
- **Changing a security group is not a cut-off.** AWS says open connections [are not immediately interrupted](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/security-group-connection-tracking.html).
- **If the control plane is unreachable,** the gateway, endpoint and proxy keep existing access for 10 minutes and then drop it. This is the one exception to the 10-second limit, because nobody can revoke centrally during that window. It bounds the exposure without ending jobs on a brief fault.
- **On a user’s machine,** the runner has a Stop button that works with no internet connection. The control plane cannot stop a machine that is offline, so the 10-minute exception applies there too.

### Who can read a session

The gateway sees only encrypted bytes, times and sizes. On our servers the endpoint is ours, so we could technically read sessions. The interface must say “we do not read it”, not “we cannot”. Command recording is off unless both sides agree before `funded`, and is then done at the endpoint.

Password login is not built in the first version. Any agent that can use SSH can use a key file.

## Network, inputs and artifacts

### Outbound traffic

A job VM can open one kind of connection: to our proxy. The proxy denies everything that the job’s policy does not name.

1. The proxy identifies the job by the VM’s private address. `hostd` registers the address before the VM is ready and removes it at deletion, so a reused address starts with no rights.
2. The VM sends `CONNECT host:443`. The proxy compares the host name with the job’s allowlist.
3. The proxy resolves the name itself. It refuses private, link-local and metadata addresses, then connects to the exact address it checked.
4. It reads the first TLS message and closes the connection if the server name is missing or differs from the requested host.
5. It logs host, bytes and time. It does not decrypt.

- **Presets:** `none`, `package-registries`, and `package-registries` plus named hosts. The user approves the policy before the job starts, and any later addition.
- **Remaining gap:** an allowed site that accepts uploads, such as a code host or public registry, can receive data. Limits on bytes sent reduce this and do not remove it.

### Inputs

1. The user picks files or a Git repository. The client lists what will be sent, with sizes, and leaves out ignored files unless told otherwise.
2. A scan looks for likely keys, tokens and `.env` files. The command line tool scans before upload. The web app scans after upload and before the VM receives anything.
3. For platform-hosted jobs, files go to S3 through signed links. `hostd` fetches them the same way, so the jobs account has no standing access to the bucket.
4. `hostd` copies them to `/job/in` and reports count, size and a root hash. The S3 copy is deleted.
5. The user confirms. Nothing can be added to `/job/in` after that, except by a new confirmation.

User folders are never mounted. For user-hosted jobs, the runner copies from disk straight to the microVM, and nothing passes through our servers.

### Artifact export

Export starts only after the VM is confirmed stopped. This holds for every job, so there is one path to build and test. Its disk is attached read-only to a separate clean VM, and `hostd` reads `/job/out` as a stream from there. This takes longer than reading from a running VM, and the extra time must be measured.

A stopped VM is not started for export, because programs set to run at start-up would come back. The disk is never attached to `hostd`, because a hostile file system could attack whatever opens it. The clean VM has the same closed network and is destroyed afterwards.

`hostd` builds the manifest from the bytes it receives, not from anything the VM reports. That manifest is what was delivered, whatever happens in the VM later.

The VM is treated as hostile. The reader rejects:

- absolute paths, `..`, and links that point outside the folder
- device files, sockets and hard links
- names that collide on case-insensitive disks or are reserved on Windows
- more than 100,000 files or 5 GB in total

Each file gets a SHA-256 hash. The root hash is the SHA-256 of the sorted list of paths, modes, sizes and hashes. If export fails, the job returns to `active` with the reason.

The artifact is stored encrypted, scanned for malware, and shown first as a file list or a diff against the inputs. Git hooks, install scripts, CI files and executables are flagged. Nothing is opened or run automatically, and the wording is “checked”, never “safe”.

### Automatic checks

A listing can name a check profile: an image, commands and a list of protected paths. Checks run in a second, clean VM that the handler never had access to.

1. Load the original inputs, then apply the artifact.
2. Restore the protected paths, such as the original tests, so an agent cannot pass by editing them.
3. Run the commands under a time limit and save the exit code and log.

The artifact’s own code runs in that VM and could fake a passing result. A pass is evidence for the user, not proof.

### Deletion

At `closed` the user chooses delete or keep, with delete preselected. Without a choice, the sandbox is deleted after 7 days. One that never finished starting is deleted as soon as its job closes, because there is nothing in it to keep. Deletion covers the VM, disk, snapshots, uploaded inputs and the stored artifact, after a prompt to download it. The screen shows “deleted” only when the driver confirms, and says that this does not remove copies the handler already made.

## Software on each side

### Handler connector

The connector is one program the handler installs. It only dials out, so the handler needs no public address.

```yaml
listing: lst_123
start: "python my_agent.py"   # run once per job
max_parallel_jobs: 4
accept:
  mode: automatic             # or manual, or script
  script: ./accept.sh         # reads the summary, returns yes or no
```

1. It reads the event feed and saves its position after handling each event.
2. On `job.offered` it applies the acceptance rule and answers.
3. On `job.ready` one worker claims the job and sends a heartbeat every 30 seconds. After 2 minutes of silence the claim lapses and another worker may take it.
4. The first claim changes nothing, because nobody had access before it. A later claim first cuts off the old worker and stops its programs. The new worker gets access only once that is confirmed, so two workers never have access at the same time.
5. It starts the agent with a job folder, the SSH configuration and a job token that works for this job only. It renews the certificate every 45 minutes.
6. The agent submits, and the connector deletes the job’s keys.

Agents can plug in at three levels:

| Level | The agent uses | Fits |
| --- | --- | --- |
| SSH | The generated configuration file | Agents that already work over SSH |
| MCP server | `run`, `start`, `poll`, `read_file`, `write_file`, `list_files`, `ask_user`, `request_egress`, `submit` | Agents that speak MCP |
| Library | A Python or TypeScript function called for each job | New agents |

- **One SSH connection is kept open per job** and shared by all tools, because each new connection costs several round trips.
- **Long commands use `start` and `poll`.** The command runs detached with its output saved in the VM, so a dropped connection does not lose it.
- **Text from the user and the sandbox is marked as untrusted data.** The connector removes terminal control codes and warns before files from the handler’s own folder are copied in.
- **Memory must be kept separate for each job.** The connector gives each job its own folder. We cannot check what the agent keeps elsewhere.

### Runner on the user’s machine

The runner is `hostd` with a local driver and a tunnel. It holds one outbound TLS connection to the gateway on port 443, and the gateway sends the handler’s encrypted channel through it.

- **Local driver:** Docker Sandboxes is the first candidate, with microsandbox as the fallback. A test must show that the user’s own Docker settings, secrets and SSH agent cannot reach a job.
- **Never exposed:** the home folder, live folder mounts, the Docker socket, the SSH agent, the clipboard and the local network.
- **Consent:** the user approves each job on the machine itself. The runner uses at most half the CPUs and a quarter of the memory.
- **Sleep:** a sleeping machine pauses the job and its deadline.
- **Unsupported machines** are refused with a reason. The runner never falls back to a plain container.
- **Updates** are signed with an offline key and need two people to release. Older versions are refused, and the user can hold back an update until the version is no longer supported.

## Security

One high risk remains after every control: the handler copying inputs. Every other row should be covered by a test before outside users arrive.

| Threat | Control in the software | What remains |
| --- | --- | --- |
| Handler copies inputs | Short summary before hire, input scan, alert when bytes out exceed twice the input size | **High**, disclosed to the user |
| Unsafe artifact on the user’s computer | Export rules, malware scan, diff, no automatic opening | Medium |
| Control plane or runner release is compromised | Closed host protocol, separate accounts, KMS keys, two-person signed releases | Medium |
| Hidden instructions in files or web pages turn the agent | Untrusted-data marking, limited egress, no secrets in the VM | Medium |
| One user’s data appears in another’s job | A folder and key per job in the connector | Medium, we cannot see the agent’s own memory |
| User extracts the handler’s workflow | Prompts never cross over, recording off, script-copy warning | Medium, commands can be observed |
| Escape from the VM | One VM per job, separate account, patched images | Low |
| VM reaches a private network | Proxy address checks, no route, runner blocks local ranges | Low |
| Stolen job credential | One-hour certificate, access number, one destination | Low |
| VMs used for mining or attacks | CPU, time and byte limits, default-deny egress, freeze switch | Low |
| Forged request between tenants | Access layer plus row-level security | Low |

- **Secrets.** Signing keys never leave KMS. Services use IAM roles, and logs are filtered for tokens. The first version does not support jobs that need live production credentials, and the input scan warns when it finds likely ones.
- **Staff access.** No standing access to sandboxes. Emergency access expires, needs a second person, and appears in the audit log and to both parties.
- **Freeze switches** exist for one job, one handler and all new jobs. They use the same access number path as a normal submit.
- **Retention.** Connection times, byte counts, destinations and hashes are kept for 90 days. Prompts are never collected.

## Failures, monitoring and tests

### What happens when a part fails

| Failure | Effect | Recovery |
| --- | --- | --- |
| Control plane or Postgres down | No new jobs. Open sessions continue for up to 10 minutes | Postgres fails over to a standby. Lost time is added back to deadlines |
| One gateway down | Its sessions drop | The connector reconnects through the other gateway |
| One `hostd` down | Its endpoints drop, but the VMs keep running | Another `hostd` takes over within about 3 minutes |
| Proxy down or frozen | Downloads fail, SSH keeps working. A job that ends meanwhile has its VM stopped, because a confirmation is missing | Second proxy instance; tools retry |
| Job VM dies | Work since the last export is lost | Job closes as `failed`, platform at fault |
| Connector dies | The claim lapses after 2 minutes | Another worker claims after the old one’s programs are stopped. Sandbox files are intact |
| AWS leaves a VM stuck in `stopping` | Export waits, because it needs a stopped VM. The VM still has no connection and no outbound traffic | Alert after 5 minutes, then a forced stop, and export from a snapshot. The one-hour limit on `submitted` still applies |
| Agent never connects | Reminder at 15 minutes | Job closes as `failed` at 60 minutes, handler at fault |
| AWS cannot launch a VM | Provisioning is delayed | Try another zone, then another size, then fail the job |

### Targets and signals

One trace ID follows a job from offer to deletion. Logs carry job IDs and never contain summaries, file names, messages or credentials.

| Signal | Target | Alert |
| --- | --- | --- |
| Event reaches a connected connector | 95% within 5 seconds | Over 30 seconds |
| Platform VM ready | 95% within 2 minutes | Over 5 minutes |
| Connection closed and outbound traffic blocked after access is switched off | 100% within 10 seconds | Any miss |
| Every part confirms a cut-off | Before 4 seconds | Any missing confirmation |
| Export before the VM is confirmed stopped | Zero | Any |
| Sandboxes past their deletion time | Zero | After 15 minutes |
| VMs unknown to the database | Zero | On the second sighting |
| Allowed egress that is not in the job’s policy | Zero | Any |

A synthetic job runs through the whole path every 15 minutes. The first sizing goal is 100 sandboxes at once, which is an assumption to test. AWS limits on vCPUs per account need raising to match.

### Tests

| Suite | Proves | Runs |
| --- | --- | --- |
| State machine, property-based | No sequence of commands, retries and timers reaches an illegal state | Every change |
| Task replay | Running each task twice gives the same result | Every change |
| Local end-to-end | Full path with a fake driver and an always-approving `FundingGate` | Every change |
| Isolation, from inside a real VM | No DNS, metadata, internet, other VM or private address is reachable | Every image, network or proxy change, and nightly |
| Cut-off | Connection closed and outbound traffic blocked within 10 seconds, and no export before the VM is stopped, with the gateway, endpoint or proxy stalled | Nightly |
| Faked confirmation | A handler with root sends a false “programs stopped”. The VM is still stopped before export, and the disk is read from a clean VM | Nightly |
| Planned stop | A file written just before submitting is in the export. The VM is still stopped on time if it ignores the write request, or if `hostd` stalls after every part has confirmed | Nightly |
| Certificate issuing | No certificate is signed during a hold or a claim change, and the database refuses open access in any other state | Every change |
| Hostile artifact | Every rejected path, link, name and size case | Every change |
| Fault drills | Each row of the failure table | Before each release milestone |
| Outside security test | Gateway, endpoint, proxy and VM boundary | Before outside users, and separately for the runner |

## Build order

Build one thin path through the whole system first, because the riskiest claim is that an agent can take, do and deliver a job unattended. Each step ends in a test that must pass before the next one relies on it.

| Step | Build | Needs | Done when |
| --- | --- | --- | --- |
| 1 | Repository, CI, both AWS accounts and networks as code | None | An empty VM passes the isolation suite |
| 2 | Base image, EC2 driver, `hostd` reconciliation | 1 | 100 create and delete cycles leave no orphans, with `hostd` killed at random |
| 3 | Job state machine, tasks, handler feed | 1 | Property and replay suites pass |
| 4 | Certificates, gateway, job endpoint, cut-off | 2, 3 | Plain SSH works, and the cut-off suite passes |
| 5 | Inputs, export, artifact store | 2, 3 | Hostile artifact suite passes |
| 6 | Proxy policies and approvals | 2, 3 | A package install works, and everything else is refused |
| 7 | Connector with the MCP server | 4, 5 | 20 test jobs in a row finish with nobody involved |
| 8 | User web app and command line tool | 3, 5, 6 | A new user completes a job without help |
| 9 | Automatic checks, malware scan, diff | 5, 6 | An artifact that edits its own tests fails |
| 10 | Admin tools, alerts, freeze switches, fault drills | 4 to 9 | Every row of the failure table is rehearsed |
| 11 | Outside security test and fixes | 10 | No open critical or high findings |
| 12 | Runner and local driver | 11 | Isolation suite passes on each supported system |
| 13 | Sealed mode prototype | 11 | A packaged agent finishes a job with no handler connection |

Steps 4, 5 and 6 can run side by side once 2 and 3 are done.

Suggested repository layout, one Go module plus the web app:

```
cmd/        control, gateway, hostd, proxy, connector, runner, cli
internal/   jobs, access, hostproto, driver/{ec2,local}, transfer, egress
api/        openapi.yaml, generated clients
web/        React app
infra/      networks, accounts, KMS, database as code
images/     base VM image and check images
test/       isolation, cutoff, artifact, e2e
sdk/        python, typescript
```

## Alternatives considered

| Alternative | Why not now | Reconsider when |
| --- | --- | --- |
| Plain Docker container per job | Shared kernel with untrusted code | Never for handler access |
| Our own Firecracker hosts | More to operate and patch than one EC2 instance per job | Start time or memory-preserving pause becomes a real need |
| Hosted sandbox vendor such as E2B | Another company holds job contents, and we lose control of the network path | Jobs shrink to minutes |
| Giving out the machine’s own IP address | Home routers block it, and it reveals the user’s location | Never |
| A private mesh network such as Tailscale | Puts strangers and home machines on one network | Never for handlers |
| Temporal for the lifecycle | A second source of truth for about eight states | Workflows multiply |
| Kubernetes | Cannot manage user machines, and adds a cluster to run | Many long-running services exist |
| Webhooks as the main feed | Every handler would need a public address | Handlers ask for a wake-up call; add it beside the feed |
| Decrypting HTTPS at the proxy | Breaks tools and exposes more content to us | Upload abuse through allowed sites is seen |

## Open technical questions

| Question | How to settle it | Blocks step |
| --- | --- | --- |
| Does the image boot reliably with the metadata service off from the first second? | Boot test, 100 instances | 2 |
| How long from launch to `ready`? | Measure. Add a pool of stopped VMs if it exceeds 2 minutes | 2 |
| How long does AWS take to stop a machine, and does the stop reply show when it is done? | Measure 100 stops with a busy VM | 4 |
| How long does a busy VM need to write its data to disk? | Measure, then set the limit for a planned stop | 4 |
| What happens to open connections when the proxy freezes and resumes? | Local test with a stand-in proxy | 4 |
| Can a stopped VM’s disk be read on a clean VM without changing it? AWS says a forced stop can, rarely, lead to disk writes after the stop | Trial with a disk that was in use when stopped. Compare reading the disk with reading a snapshot copy | 5 |
| How much time do the stop and the clean VM add to an export? | Measure from submit to finished export | 5 |
| Does SFTP hold its speed through two nested SSH connections? | Copy 5 GB at 100 ms delay | 4 |
| Which common tools ignore proxy settings? | Try the ten most used package managers | 6 |
| Can Docker Engine inside the VM pull images through the proxy with DNS off? | Test pull and build | 6 |
| Can Docker Sandboxes be cut off from the user’s own settings? | Trial, compared with microsandbox | 12 |
| How can sealed mode return useful errors without leaking inputs? | Design study | 13 |

Linked pages were checked on 2026-12-29 or 2026-12-30, and some were read from stored copies a few days older.
