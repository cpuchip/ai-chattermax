-- Native task records with goals, promises, hand-ins, second-pair-of-eyes checks,
-- append-only back log, belongs-to links, and three-step use.
--
-- Purely additive tables (migration 0019) so earlier server binaries ignore them
-- completely on rollback and never display tasks as buttonless question cards.

CREATE TABLE IF NOT EXISTS tasks (
  id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  server_id          uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  room_id            uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  rev                integer NOT NULL DEFAULT 1 CHECK (rev >= 1),
  kind               text NOT NULL DEFAULT 'task' CHECK (kind IN ('task')),
  title              text NOT NULL,
  source_message_id  uuid REFERENCES messages(id) ON DELETE SET NULL,
  face_attachment_id uuid REFERENCES message_attachments(id) ON DELETE SET NULL,
  face_line          text NOT NULL DEFAULT '',
  state              text NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting', 'in_progress', 'stuck', 'finished')),
  stuck_reason       text NOT NULL DEFAULT '',
  stuck_by_kind      text CHECK (stuck_by_kind IS NULL OR stuck_by_kind IN ('user', 'persona')),
  promised_by_kind   text CHECK (promised_by_kind IS NULL OR promised_by_kind IN ('user', 'persona')),
  promised_by_id     uuid,
  promised_by_name   text NOT NULL DEFAULT '',
  promised_text      text NOT NULL DEFAULT '',
  promised_at        timestamptz,
  asked_kind         text CHECK (asked_kind IS NULL OR asked_kind IN ('user', 'persona')),
  asked_id           uuid,
  asked_name         text NOT NULL DEFAULT '',
  goal_version       integer NOT NULL DEFAULT 0 CHECK (goal_version >= 0),
  handin_version     integer NOT NULL DEFAULT 0 CHECK (handin_version >= 0),
  created_by_kind    text NOT NULL CHECK (created_by_kind IN ('user', 'persona')),
  created_by_id      uuid NOT NULL,
  created_by_name    text NOT NULL,
  created_reason     text NOT NULL DEFAULT '',
  deleted_at         timestamptz,
  deleted_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
  last_used_at       timestamptz NOT NULL DEFAULT now(),
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  CHECK ((promised_by_kind IS NULL) = (promised_by_id IS NULL)),
  CHECK ((asked_kind IS NULL) = (asked_id IS NULL)),
  CHECK (NOT (face_attachment_id IS NOT NULL AND face_line <> ''))
);

CREATE INDEX IF NOT EXISTS ix_tasks_room_updated
  ON tasks (room_id, updated_at DESC);

CREATE INDEX IF NOT EXISTS ix_tasks_promised_active
  ON tasks (updated_at ASC)
  WHERE promised_by_id IS NOT NULL AND state <> 'finished';

-- Permanent history of everyone who has ever promised or handed in on a task:
-- releasing a promise never lets a builder write the goal or check their own work later.
CREATE TABLE IF NOT EXISTS task_builders (
  task_id    uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  actor_kind text NOT NULL CHECK (actor_kind IN ('user', 'persona')),
  actor_id   uuid NOT NULL,
  actor_name text NOT NULL,
  first_role text NOT NULL CHECK (first_role IN ('promise', 'handin')),
  first_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (task_id, actor_kind, actor_id)
);

CREATE TABLE IF NOT EXISTS task_goal_versions (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  task_id          uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  version          integer NOT NULL CHECK (version >= 1),
  outcome          text NOT NULL DEFAULT '',
  out_of_scope     text NOT NULL DEFAULT '',
  written_by_kind  text NOT NULL CHECK (written_by_kind IN ('user', 'persona')),
  written_by_id    uuid NOT NULL,
  written_by_name  text NOT NULL,
  reason           text NOT NULL DEFAULT '',
  redacted_at      timestamptz,
  redacted_by_kind text CHECK (redacted_by_kind IS NULL OR redacted_by_kind IN ('user', 'persona')),
  redacted_by_id   uuid,
  redacted_by_name text NOT NULL DEFAULT '',
  created_at       timestamptz NOT NULL DEFAULT now(),
  UNIQUE (task_id, version)
);

CREATE TABLE IF NOT EXISTS task_goal_criteria (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  goal_version_id uuid NOT NULL REFERENCES task_goal_versions(id) ON DELETE CASCADE,
  task_id         uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  position        integer NOT NULL CHECK (position >= 1 AND position <= 3),
  name            text NOT NULL,
  text            text NOT NULL DEFAULT '',
  human_only      boolean NOT NULL DEFAULT false,
  UNIQUE (goal_version_id, position),
  UNIQUE (goal_version_id, name)
);

CREATE INDEX IF NOT EXISTS ix_task_goal_criteria_goal
  ON task_goal_criteria (goal_version_id, position);

CREATE TABLE IF NOT EXISTS task_handins (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  task_id      uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  version      integer NOT NULL CHECK (version >= 1),
  goal_version integer NOT NULL CHECK (goal_version >= 1),
  by_kind      text NOT NULL CHECK (by_kind IN ('user', 'persona')),
  by_id        uuid NOT NULL,
  by_name      text NOT NULL,
  summary      text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (task_id, version)
);

CREATE TABLE IF NOT EXISTS task_handin_answers (
  handin_id      uuid NOT NULL REFERENCES task_handins(id) ON DELETE CASCADE,
  criterion_id   uuid NOT NULL REFERENCES task_goal_criteria(id) ON DELETE CASCADE,
  criterion_name text NOT NULL,
  answer         text NOT NULL,
  evidence       text NOT NULL,
  PRIMARY KEY (handin_id, criterion_id)
);

CREATE TABLE IF NOT EXISTS task_checks (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  task_id         uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  goal_version    integer NOT NULL CHECK (goal_version >= 1),
  handin_version  integer NOT NULL CHECK (handin_version >= 1),
  checker_kind    text NOT NULL CHECK (checker_kind IN ('user', 'persona')),
  checker_id      uuid NOT NULL,
  checker_name    text NOT NULL,
  verdict         text NOT NULL CHECK (verdict IN ('passed', 'handed_back')),
  criteria_names  text[] NOT NULL DEFAULT '{}',
  note            text NOT NULL DEFAULT '',
  same_owner      boolean NOT NULL DEFAULT false,
  same_owner_name text NOT NULL DEFAULT '',
  superseded_at   timestamptz,
  created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_task_checks_task
  ON task_checks (task_id, created_at ASC);

CREATE TABLE IF NOT EXISTS task_events (
  id         bigserial PRIMARY KEY,
  task_id    uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  actor_kind text NOT NULL CHECK (actor_kind IN ('user', 'persona', 'system')),
  actor_id   uuid,
  actor_name text NOT NULL DEFAULT '',
  event      text NOT NULL CHECK (event IN (
    'created', 'goal_set', 'goal_redacted', 'promised', 'promise_released',
    'promise_orphaned', 'stuck', 'unstuck', 'handed_in', 'checked_passed',
    'handed_back', 'finished', 'face_updated', 'link_added', 'link_removed',
    'wake_sent', 'wake_failed', 'removed'
  )),
  reason     text NOT NULL DEFAULT '',
  detail     jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_task_events_task
  ON task_events (task_id, id ASC);

CREATE INDEX IF NOT EXISTS ix_task_events_actor_created
  ON task_events (actor_kind, actor_id, created_at DESC);

CREATE TABLE IF NOT EXISTS task_wakes (
  id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  task_id           uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  room_id           uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  target_persona_id uuid NOT NULL REFERENCES personas(id) ON DELETE CASCADE,
  wake_kind         text NOT NULL CHECK (wake_kind IN ('handed_back', 'passed', 'goal_changed', 'asked')),
  goal_version      integer NOT NULL DEFAULT 0,
  handin_version    integer NOT NULL DEFAULT 0,
  notified_at       timestamptz,
  wake_status       text NOT NULL DEFAULT '' CHECK (wake_status IN ('', 'sent', 'coalesced', 'cancelled', 'persona_removed', 'key_revoked', 'persona_deleted')),
  wake_message_id   uuid REFERENCES messages(id) ON DELETE SET NULL,
  created_at        timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_task_wakes_pending
  ON task_wakes (created_at ASC)
  WHERE notified_at IS NULL;

-- Belongs to (Commit 2): cross-room links are filtered per viewer on read so
-- a link into another room shows nothing to anyone who cannot read that room.
CREATE TABLE IF NOT EXISTS task_links (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  task_id         uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  relation        text NOT NULL CHECK (relation IN ('part_of', 'came_from')),
  target_kind     text NOT NULL CHECK (target_kind IN ('task', 'card', 'message')),
  target_id       uuid NOT NULL,
  target_room_id  uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  created_by_kind text NOT NULL CHECK (created_by_kind IN ('user', 'persona')),
  created_by_id   uuid NOT NULL,
  created_by_name text NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (task_id, relation, target_kind, target_id)
);

CREATE INDEX IF NOT EXISTS ix_task_links_task
  ON task_links (task_id, created_at ASC);
