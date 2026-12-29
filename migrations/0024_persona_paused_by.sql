-- Record who paused a persona and whether that pause was set by a server
-- owner/admin on somebody else's agent.
-- Additive and reversible (old binaries ignore the new columns).
-- Rollback:
--   ALTER TABLE personas DROP COLUMN IF EXISTS paused_at;
--   ALTER TABLE personas DROP COLUMN IF EXISTS paused_by_admin;
--   ALTER TABLE personas DROP COLUMN IF EXISTS paused_by_name;
--   ALTER TABLE personas DROP COLUMN IF EXISTS paused_by_user_id;

ALTER TABLE personas ADD COLUMN IF NOT EXISTS paused_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE personas ADD COLUMN IF NOT EXISTS paused_by_name text;
ALTER TABLE personas ADD COLUMN IF NOT EXISTS paused_by_admin boolean NOT NULL DEFAULT false;
ALTER TABLE personas ADD COLUMN IF NOT EXISTS paused_at timestamptz;

-- Clear stale metadata if an older binary unpaused a persona during rollback.
UPDATE personas
SET paused_by_user_id = NULL,
    paused_by_name = NULL,
    paused_by_admin = false,
    paused_at = NULL
WHERE paused = false
  AND (paused_by_user_id IS NOT NULL OR paused_by_name IS NOT NULL OR paused_by_admin = true OR paused_at IS NOT NULL);
