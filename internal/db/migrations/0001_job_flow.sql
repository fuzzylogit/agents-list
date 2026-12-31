-- Identity and listings: only the columns the job flow needs so far.
CREATE TABLE accounts (
  id         uuid PRIMARY KEY,
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE handlers (
  id         uuid PRIMARY KEY,
  account_id uuid NOT NULL REFERENCES accounts,
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE listings (
  id         uuid PRIMARY KEY,
  handler_id uuid NOT NULL REFERENCES handlers,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- Never updated. Each offer pins one version, and the job takes the winner's.
CREATE TABLE listing_versions (
  id            uuid PRIMARY KEY,
  listing_id    uuid NOT NULL REFERENCES listings,
  description   text NOT NULL,
  image_digest  text NOT NULL,
  egress_policy jsonb NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE hosts (
  id               uuid PRIMARY KEY,
  location         text NOT NULL CHECK (location IN ('platform', 'user')),
  owner_account_id uuid REFERENCES accounts,
  created_at       timestamptz NOT NULL DEFAULT now(),
  -- A machine in somebody's home belongs to them. Ours belong to nobody.
  CHECK ((location = 'user') = (owner_account_id IS NOT NULL))
);

CREATE TABLE jobs (
  id              uuid PRIMARY KEY,
  user_account_id uuid NOT NULL REFERENCES accounts,
  handler_id      uuid REFERENCES handlers,         -- set when funded, like
  listing_version uuid REFERENCES listing_versions, -- the winning offer's
  state           text NOT NULL CHECK (state IN
    ('draft', 'offered', 'funded', 'provisioning', 'active', 'submitted', 'disputed', 'closed')),
  version         bigint NOT NULL DEFAULT 0,
  outcome         text CHECK (outcome IN ('accepted', 'cancelled', 'expired', 'failed', 'split')),
  fault_party     text CHECK (fault_party IN ('user', 'handler', 'platform')),
  round           int NOT NULL DEFAULT 1,
  on_hold         boolean NOT NULL DEFAULT false,
  location        text NOT NULL CHECK (location IN ('platform', 'user')),
  mode            text NOT NULL DEFAULT 'remote' CHECK (mode = 'remote'), -- 'sealed' is reserved
  shared_summary  text NOT NULL,
  funding_ref     text,
  policy          jsonb NOT NULL,
  deadline_at     timestamptz, -- the work clock: due while running,
  remaining       interval,    -- time left while paused
  phase_due_at    timestamptz, -- the limit on the current wait, same two forms
  phase_remaining interval,
  access_open     boolean NOT NULL DEFAULT false,
  access_epoch    bigint NOT NULL DEFAULT 0,
  cut_epoch       bigint NOT NULL DEFAULT 0, -- newest epoch whose cut-off was confirmed
  settled_at      timestamptz,
  created_at      timestamptz NOT NULL DEFAULT now(),
  CHECK ((state = 'closed') = (outcome IS NOT NULL)),
  CHECK (deadline_at IS NULL OR remaining IS NULL),
  CHECK (phase_due_at IS NULL OR phase_remaining IS NULL),
  CHECK (cut_epoch <= access_epoch),
  CHECK ((handler_id IS NULL) = (listing_version IS NULL)),
  CHECK (NOT access_open OR (state = 'active' AND NOT on_hold))
);

-- The gateway reads these every few seconds.
CREATE INDEX jobs_with_access ON jobs (id) WHERE access_open OR cut_epoch < access_epoch;

CREATE TABLE offers (
  id         uuid PRIMARY KEY,
  job_id     uuid NOT NULL REFERENCES jobs,
  handler_id uuid NOT NULL REFERENCES handlers,
  listing_version uuid NOT NULL REFERENCES listing_versions, -- this handler's own
  state      text NOT NULL CHECK (state IN
    ('pending', 'accepted', 'declined', 'expired', 'withdrawn', 'won')),
  expires_at timestamptz NOT NULL,
  UNIQUE (job_id, handler_id)
);
CREATE UNIQUE INDEX one_winner ON offers (job_id) WHERE state = 'won';

CREATE TABLE sandboxes (
  id              uuid PRIMARY KEY,
  job_id          uuid NOT NULL REFERENCES jobs,
  purpose         text NOT NULL DEFAULT 'work' CHECK (purpose IN ('work', 'check', 'read')),
  host_id         uuid REFERENCES hosts,
  host_generation bigint NOT NULL DEFAULT 0,
  desired         text NOT NULL CHECK (desired IN ('ready', 'frozen', 'destroyed')),
  observed        text NOT NULL CHECK (observed IN
    ('requested', 'creating', 'awaiting_inputs', 'ready', 'frozen', 'destroying', 'destroyed', 'lost')),
  attempt         int NOT NULL DEFAULT 1,
  driver_ref      text NOT NULL DEFAULT '',
  image_digest    text NOT NULL,
  egress_policy   jsonb NOT NULL,
  retain_until    timestamptz,
  destroyed_at    timestamptz,
  CHECK ((observed = 'destroyed') = (destroyed_at IS NOT NULL))
);
CREATE UNIQUE INDEX one_live_work_vm ON sandboxes (job_id)
  WHERE purpose = 'work' AND observed <> 'destroyed';
CREATE INDEX sandboxes_waiting ON sandboxes (id) WHERE host_id IS NULL AND observed = 'requested';
CREATE INDEX sandboxes_by_host ON sandboxes (host_id) WHERE observed <> 'destroyed';

CREATE TABLE claims (
  job_id     uuid PRIMARY KEY REFERENCES jobs,
  worker     text NOT NULL,
  expires_at timestamptz NOT NULL
);

CREATE TABLE input_manifests (
  job_id       uuid PRIMARY KEY REFERENCES jobs,
  file_count   bigint NOT NULL,
  size_bytes   bigint NOT NULL,
  root_hash    text NOT NULL,
  confirmed_at timestamptz
);

CREATE TABLE artifacts (
  job_id     uuid NOT NULL REFERENCES jobs,
  round      int NOT NULL,
  file_count bigint NOT NULL,
  size_bytes bigint NOT NULL,
  root_hash  text NOT NULL,
  PRIMARY KEY (job_id, round)
);

CREATE TABLE check_runs (
  job_id uuid NOT NULL,
  round  int NOT NULL,
  passed boolean NOT NULL,
  PRIMARY KEY (job_id, round),
  FOREIGN KEY (job_id, round) REFERENCES artifacts
);

-- One row for each job version, so seq is the version it produced.
CREATE TABLE job_events (
  job_id uuid NOT NULL REFERENCES jobs,
  seq    bigint NOT NULL,
  type   text NOT NULL,
  actor  text NOT NULL,
  data   jsonb NOT NULL,
  at     timestamptz NOT NULL,
  PRIMARY KEY (job_id, seq)
);

CREATE FUNCTION refuse_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END $$;
CREATE TRIGGER job_events_append_only BEFORE UPDATE OR DELETE ON job_events
  FOR EACH ROW EXECUTE FUNCTION refuse_change();

-- The counter row is locked while a feed row is written, so numbers become
-- visible in order and a reader never skips one.
CREATE TABLE feed_counters (
  handler_id uuid PRIMARY KEY REFERENCES handlers,
  last_seq   bigint NOT NULL
);
CREATE TABLE handler_feed (
  handler_id uuid NOT NULL REFERENCES handlers,
  seq        bigint NOT NULL,
  job_id     uuid NOT NULL REFERENCES jobs,
  type       text NOT NULL,
  PRIMARY KEY (handler_id, seq)
);

-- What a handler may read about a job. It leaves out who the user is, and
-- shows progress only to the handler that was hired.
CREATE VIEW handler_jobs AS
SELECT o.handler_id, o.job_id, o.id AS offer_id, o.state AS offer_state, o.expires_at,
       j.shared_summary,
       CASE WHEN o.state = 'won' THEN j.state END AS job_state,
       CASE WHEN o.state = 'won' THEN j.round END AS round,
       CASE WHEN o.state = 'won' THEN j.access_open END AS access_open,
       CASE WHEN o.state = 'won' THEN j.deadline_at END AS deadline_at,
       CASE WHEN o.state = 'won' THEN j.outcome END AS outcome
FROM offers o JOIN jobs j ON j.id = o.job_id;
