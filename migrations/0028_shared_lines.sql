-- Linked boards (step 1, outward only): per-server, per-team shared lines,
-- dedicated single-purpose ingest keys, and 7-day trial state. Additive only so
-- older server binaries continue to start and read unaffected tables cleanly.

CREATE TABLE IF NOT EXISTS shared_line_keys (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id     uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    team_name     text NOT NULL,
    key_hash      text NOT NULL UNIQUE,
    key_prefix    text NOT NULL,
    created_by    uuid NOT NULL REFERENCES users(id),
    created_at    timestamptz NOT NULL DEFAULT now(),
    revoked_at    timestamptz,
    last_sync_at  timestamptz,
    trial_blocked boolean NOT NULL DEFAULT false
);

CREATE INDEX IF NOT EXISTS idx_shared_line_keys_server
    ON shared_line_keys (server_id)
    WHERE revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS shared_lines (
    id                     uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id              uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    key_id                 uuid NOT NULL REFERENCES shared_line_keys(id) ON DELETE CASCADE,
    ref                    text NOT NULL,
    title                  text NOT NULL,
    with_who               text NOT NULL CHECK (with_who IN ('us', 'them', 'both')),
    state                  text NOT NULL CHECK (state IN ('planned', 'working', 'waiting', 'done', 'no_longer_shared')),
    waits                  text NOT NULL CHECK (waits IN ('nobody', 'a_person', 'the_other_team', 'a_computer')),
    question               jsonb,
    notes                  jsonb NOT NULL DEFAULT '[]'::jsonb,
    no_longer_shared_since timestamptz,
    updated_at             timestamptz NOT NULL DEFAULT now(),
    UNIQUE (key_id, ref)
);

CREATE INDEX IF NOT EXISTS idx_shared_lines_server
    ON shared_lines (server_id);

CREATE TABLE IF NOT EXISTS shared_line_trials (
    server_id  uuid PRIMARY KEY REFERENCES servers(id) ON DELETE CASCADE,
    started_at timestamptz NOT NULL,
    kept_at    timestamptz,
    ended_at   timestamptz
);

CREATE TABLE IF NOT EXISTS shared_line_trial_votes (
    server_id uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    user_id   uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    choice    text NOT NULL CHECK (choice IN ('keep', 'let_go')),
    voted_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (server_id, user_id)
);

CREATE TABLE IF NOT EXISTS shared_line_retired (
    key_id        uuid NOT NULL REFERENCES shared_line_keys(id) ON DELETE CASCADE,
    ref           text NOT NULL,
    first_seen_at timestamptz NOT NULL,
    PRIMARY KEY (key_id, ref)
);
