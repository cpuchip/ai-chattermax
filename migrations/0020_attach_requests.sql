-- T624 Part 2: one-button agent connect (short code + number match + keyboard confirm).
-- Strictly additive: Release 12 ignores these tables cleanly on rollback.

CREATE TABLE IF NOT EXISTS attach_requests (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    short_code_hash    text NOT NULL UNIQUE,
    poll_secret_hash   text NOT NULL UNIQUE,
    agent_kind         text NOT NULL CHECK (agent_kind IN ('claude', 'agy')),
    device_name        text NOT NULL DEFAULT '',
    requester_ip       text NOT NULL DEFAULT '',
    verify_number      smallint NOT NULL CHECK (verify_number BETWEEN 10 AND 99),
    choices            smallint[] NOT NULL,
    status             text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'claimed', 'burned', 'cancelled')),
    opened_by_user_id  uuid REFERENCES users(id) ON DELETE SET NULL,
    approver_user_id   uuid REFERENCES users(id) ON DELETE SET NULL,
    server_id          uuid REFERENCES servers(id) ON DELETE CASCADE,
    persona_name       text NOT NULL DEFAULT '',
    persona_slug       text NOT NULL DEFAULT '',
    room_ids           uuid[] NOT NULL DEFAULT '{}',
    created_persona_id uuid REFERENCES personas(id) ON DELETE SET NULL,
    expires_at         timestamptz NOT NULL,
    approved_at        timestamptz,
    claimed_at         timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS attach_requests_pending_ip_idx
    ON attach_requests (requester_ip, expires_at) WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS attach_requests_expires_idx
    ON attach_requests (expires_at);

CREATE INDEX IF NOT EXISTS attach_requests_approver_idx
    ON attach_requests (approver_user_id, created_at DESC) WHERE approver_user_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS attach_wrong_taps (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    request_id uuid REFERENCES attach_requests(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS attach_wrong_taps_user_recent_idx
    ON attach_wrong_taps (user_id, created_at DESC);
