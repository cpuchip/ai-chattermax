SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS idempotency_keys (
    actor_kind    text NOT NULL,
    actor_id      uuid NOT NULL,
    op_kind       text NOT NULL,
    idem_key      text NOT NULL,
    request_hash  text NOT NULL,
    status_code   int NOT NULL,
    resource_ids  text[] NOT NULL DEFAULT '{}',
    created_at    timestamptz NOT NULL DEFAULT now(),
    expires_at    timestamptz NOT NULL DEFAULT (now() + interval '24 hours'),
    PRIMARY KEY (actor_kind, actor_id, op_kind, idem_key)
);

CREATE INDEX IF NOT EXISTS idempotency_keys_expires_idx
    ON idempotency_keys (expires_at);
