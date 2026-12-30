CREATE TABLE magic_link_tokens (
    id          UUID PRIMARY KEY,
    email       CITEXT NOT NULL,
    token_hash  TEXT NOT NULL UNIQUE,
    redirect_to TEXT NOT NULL DEFAULT '',
    expires_at  TIMESTAMPTZ NOT NULL,
    used_at     TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_magic_link_tokens_email_created ON magic_link_tokens (email, created_at DESC);
CREATE INDEX idx_magic_link_tokens_expires ON magic_link_tokens (expires_at) WHERE used_at IS NULL;
