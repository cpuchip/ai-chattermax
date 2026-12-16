-- Google OIDC sign-in binding and single-use 1-hour server invites.
-- Idempotent (IF NOT EXISTS) so the boot-time migration runner is safe to re-run.

ALTER TABLE users ADD COLUMN IF NOT EXISTS google_sub text;
ALTER TABLE users ADD COLUMN IF NOT EXISTS google_linked_at timestamptz;
CREATE UNIQUE INDEX IF NOT EXISTS users_google_sub_uidx ON users(google_sub);

CREATE TABLE IF NOT EXISTS invites (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash text UNIQUE NOT NULL,
    server_id  uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    created_by uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    used_by    uuid REFERENCES users(id) ON DELETE SET NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS invites_server_open_idx ON invites(server_id, created_at DESC)
    WHERE used_at IS NULL AND revoked_at IS NULL;
