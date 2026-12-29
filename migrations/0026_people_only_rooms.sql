-- Only-people-write room switch, per-grant write mode (write | react | read)
-- and respond-policy overrides with admin-lock attribution, plus the
-- server-enforced passive respond policy.
-- Additive and reversible (older binaries ignore the new columns).
-- Reversible:
--   DROP TABLE IF EXISTS persona_room_grant_locks;
--   ALTER TABLE attach_requests DROP COLUMN IF EXISTS room_grants;
--   ALTER TABLE persona_room_grants
--     DROP COLUMN IF EXISTS respond_policy_at,
--     DROP COLUMN IF EXISTS respond_policy_by_admin,
--     DROP COLUMN IF EXISTS respond_policy_by_name,
--     DROP COLUMN IF EXISTS respond_policy_by_user_id,
--     DROP COLUMN IF EXISTS respond_policy,
--     DROP COLUMN IF EXISTS write_mode_at,
--     DROP COLUMN IF EXISTS write_mode_by_admin,
--     DROP COLUMN IF EXISTS write_mode_by_name,
--     DROP COLUMN IF EXISTS write_mode_by_user_id,
--     DROP COLUMN IF EXISTS write_mode;
--   ALTER TABLE personas DROP CONSTRAINT IF EXISTS personas_respond_policy_chk;
--   ALTER TABLE personas ADD CONSTRAINT personas_respond_policy_chk
--     CHECK (respond_policy IN ('all', 'mentioned', 'judgment'));
--   ALTER TABLE rooms DROP CONSTRAINT IF EXISTS rooms_people_only_not_working_chk;
--   ALTER TABLE rooms DROP COLUMN IF EXISTS people_only;
-- Note: deleting and re-creating an agent produces a new persona ID without
-- carrying over any prior persona_room_grant_locks entry.

ALTER TABLE rooms
  ADD COLUMN IF NOT EXISTS people_only boolean NOT NULL DEFAULT false;

DO $$ BEGIN
  ALTER TABLE rooms ADD CONSTRAINT rooms_people_only_not_working_chk
    CHECK (NOT (people_only AND room_kind = 'working'));
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

ALTER TABLE personas DROP CONSTRAINT IF EXISTS personas_respond_policy_chk;
ALTER TABLE personas ADD CONSTRAINT personas_respond_policy_chk
  CHECK (respond_policy IN ('all', 'mentioned', 'judgment', 'passive'));

ALTER TABLE persona_room_grants
  ADD COLUMN IF NOT EXISTS write_mode text NOT NULL DEFAULT 'write',
  ADD COLUMN IF NOT EXISTS write_mode_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS write_mode_by_name text,
  ADD COLUMN IF NOT EXISTS write_mode_by_admin boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS write_mode_at timestamptz,
  ADD COLUMN IF NOT EXISTS respond_policy text,
  ADD COLUMN IF NOT EXISTS respond_policy_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS respond_policy_by_name text,
  ADD COLUMN IF NOT EXISTS respond_policy_by_admin boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS respond_policy_at timestamptz;

DO $$ BEGIN
  ALTER TABLE persona_room_grants ADD CONSTRAINT persona_room_grants_write_mode_chk
    CHECK (write_mode IN ('write', 'react', 'read'));
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

DO $$ BEGIN
  ALTER TABLE persona_room_grants ADD CONSTRAINT persona_room_grants_respond_policy_chk
    CHECK (respond_policy IS NULL OR respond_policy IN ('all', 'mentioned', 'judgment', 'passive'));
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

ALTER TABLE attach_requests
  ADD COLUMN IF NOT EXISTS room_grants jsonb NOT NULL DEFAULT '{}'::jsonb;

-- Admin narrowings belong to the (persona, room) pair rather than one visit
-- row, so removing and re-adding the agent cannot bypass an admin limit.
-- Deleting the agent cascades and clears its lock rows.
CREATE TABLE IF NOT EXISTS persona_room_grant_locks (
  persona_id uuid NOT NULL REFERENCES personas(id) ON DELETE CASCADE,
  room_id uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  write_mode text CHECK (write_mode IS NULL OR write_mode IN ('react', 'read')),
  write_mode_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
  write_mode_by_name text,
  write_mode_at timestamptz,
  respond_policy text CHECK (respond_policy IS NULL OR respond_policy IN ('all', 'mentioned', 'judgment', 'passive')),
  respond_policy_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
  respond_policy_by_name text,
  respond_policy_at timestamptz,
  PRIMARY KEY (persona_id, room_id)
);

-- Allow cards answered while the owning agent is passive to settle quietly
-- without firing a delayed wake when the room later returns to normal.
ALTER TABLE cards DROP CONSTRAINT IF EXISTS cards_wake_status_check;
ALTER TABLE cards ADD CONSTRAINT cards_wake_status_check
  CHECK (wake_status IN ('', 'sent', 'quiet_passive', 'persona_removed', 'key_revoked', 'persona_deleted'));
