-- Only-people-write room switch, per-grant write mode (write | react | read)
-- and respond-policy overrides with admin-lock attribution, plus the
-- server-enforced passive respond policy.
-- Additive and reversible (older binaries ignore the new columns).
-- Reversible:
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
