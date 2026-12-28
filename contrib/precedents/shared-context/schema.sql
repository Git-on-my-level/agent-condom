-- Standing rulings ledger schema for a shared-context circle.
-- After running this once, disable allow_agent_ddl on the circle so agents
-- cannot alter constraints or views, and grant worker agents read-only access
-- (or publish v_binding_rulings as a read-only projection to other circles).

CREATE TABLE rulings (
  id text PRIMARY KEY CHECK (length(id) BETWEEN 3 AND 128),
  project text NOT NULL CHECK (length(project) BETWEEN 1 AND 128),
  topic text NOT NULL DEFAULT '' CHECK (length(topic) <= 128),
  decided_at timestamptz NOT NULL,
  decider text NOT NULL CHECK (length(decider) BETWEEN 1 AND 200),
  kind text NOT NULL CHECK (kind IN ('typed', 'picked', 'imported')),
  words text NOT NULL CHECK (length(words) BETWEEN 1 AND 16000),
  question text NOT NULL CHECK (length(question) BETWEEN 1 AND 16000),
  options_json jsonb NOT NULL DEFAULT '[]'::jsonb,
  source_kind text NOT NULL CHECK (source_kind IN ('anx_desk', 'acdm', 'transcript', 'manual', 'import')),
  source_ref text NOT NULL CHECK (length(source_ref) BETWEEN 1 AND 512),
  assurance smallint NOT NULL DEFAULT 2 CHECK (assurance BETWEEN 1 AND 3),
  recorded_by text DEFAULT current_setting('app.token_id', true),
  reading text NOT NULL DEFAULT '' CHECK (length(reading) <= 8000),
  aliases jsonb NOT NULL DEFAULT '[]'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX rulings_project_decided_idx ON rulings (project, decided_at DESC);
CREATE INDEX rulings_topic_idx ON rulings (project, topic) WHERE topic <> '';
CREATE INDEX rulings_search_idx ON rulings USING GIN (
  to_tsvector('english', coalesce(topic, '') || ' ' || question || ' ' || words || ' ' || reading)
);

-- Append-only lifecycle events. Never UPDATE or DELETE rows in rulings;
-- record status changes here so _commits proves ruling bodies never changed.
CREATE TABLE ruling_events (
  event_id text PRIMARY KEY CHECK (length(event_id) BETWEEN 3 AND 128),
  ruling_id text NOT NULL REFERENCES rulings(id),
  status text NOT NULL CHECK (status IN ('in_force', 'conditional', 'superseded', 'withdrawn', 'held', 'earlier_version')),
  superseded_by text REFERENCES rulings(id),
  condition_text text NOT NULL DEFAULT '' CHECK (length(condition_text) <= 2000),
  reason text NOT NULL DEFAULT '' CHECK (length(reason) <= 2000),
  at timestamptz NOT NULL DEFAULT now(),
  actor text DEFAULT current_setting('app.token_id', true),
  CHECK (superseded_by IS NULL OR superseded_by <> ruling_id),
  CHECK (status <> 'conditional' OR length(trim(condition_text)) > 0)
);

CREATE INDEX ruling_events_latest_idx ON ruling_events (ruling_id, at DESC, event_id DESC);

-- Verbatim clauses that survive when a ruling is partially superseded.
CREATE TABLE partial_supersessions (
  id text PRIMARY KEY CHECK (length(id) BETWEEN 3 AND 128),
  source_ruling_id text NOT NULL REFERENCES rulings(id),
  replacement_ruling_id text NOT NULL REFERENCES rulings(id),
  surviving_excerpt text NOT NULL CHECK (length(surviving_excerpt) BETWEEN 1 AND 2000),
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK (source_ruling_id <> replacement_ruling_id)
);

CREATE INDEX partial_supersessions_replacement_idx ON partial_supersessions (replacement_ruling_id);

-- Non-binding leans, open questions, and unconfirmed bootstrap drafts.
-- Separate table so queries against v_binding_rulings can never confuse a lean
-- with a binding ruling.
CREATE TABLE proposals (
  id text PRIMARY KEY CHECK (length(id) BETWEEN 3 AND 128),
  project text NOT NULL CHECK (length(project) BETWEEN 1 AND 128),
  kind text NOT NULL CHECK (kind IN ('lean', 'bootstrap_draft', 'agent_proposed')),
  words text NOT NULL DEFAULT '' CHECK (length(words) <= 16000),
  question text NOT NULL DEFAULT '' CHECK (length(question) <= 16000),
  options_json jsonb NOT NULL DEFAULT '[]'::jsonb,
  source_ref text NOT NULL DEFAULT '' CHECK (length(source_ref) <= 512),
  decider text NOT NULL DEFAULT '' CHECK (length(decider) <= 200),
  note text NOT NULL DEFAULT '' CHECK (length(note) <= 4000),
  promoted_to_ruling_id text REFERENCES rulings(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  recorded_by text DEFAULT current_setting('app.token_id', true)
);

CREATE VIEW v_ruling_current_status AS
SELECT DISTINCT ON (ruling_id)
  ruling_id,
  status,
  superseded_by,
  condition_text,
  reason,
  at AS status_at
FROM ruling_events
ORDER BY ruling_id, at DESC, event_id DESC;

CREATE VIEW v_binding_rulings AS
SELECT
  r.id,
  r.project,
  r.topic,
  r.decided_at,
  r.decider,
  r.kind,
  r.words,
  r.question,
  r.options_json,
  r.source_kind,
  r.source_ref,
  r.assurance,
  r.reading,
  r.aliases,
  s.status,
  s.condition_text,
  s.status_at,
  coalesce(p.surviving_excerpts, '[]'::jsonb) AS surviving_excerpts
FROM rulings r
JOIN v_ruling_current_status s ON s.ruling_id = r.id
LEFT JOIN (
  SELECT
    replacement_ruling_id,
    jsonb_agg(surviving_excerpt ORDER BY created_at, id) AS surviving_excerpts
  FROM partial_supersessions
  GROUP BY replacement_ruling_id
) p ON p.replacement_ruling_id = r.id
WHERE s.status IN ('in_force', 'conditional');
