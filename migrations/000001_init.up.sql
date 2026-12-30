CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS citext;

CREATE TABLE users (
    id                UUID PRIMARY KEY,
    email             CITEXT NOT NULL UNIQUE,
    name              TEXT NOT NULL DEFAULT '',
    avatar_url        TEXT NOT NULL DEFAULT '',
    google_sub        TEXT UNIQUE,
    email_verified_at TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE workspaces (
    id                     UUID PRIMARY KEY,
    name                   TEXT NOT NULL,
    slug                   CITEXT NOT NULL UNIQUE,
    custom_domain          CITEXT UNIQUE,
    custom_domain_verified BOOLEAN NOT NULL DEFAULT FALSE,
    brand_color            TEXT NOT NULL DEFAULT '#C2410C',
    logo_url               TEXT NOT NULL DEFAULT '',
    plan                   TEXT NOT NULL DEFAULT 'free' CHECK (plan IN ('free', 'pro', 'growth')),
    locale_default         TEXT NOT NULL DEFAULT 'en' CHECK (locale_default IN ('en', 'id')),
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE workspace_members (
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role         TEXT NOT NULL CHECK (role IN ('owner', 'admin')),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, user_id)
);

CREATE TABLE boards (
    id           UUID PRIMARY KEY,
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    slug         TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    is_public    BOOLEAN NOT NULL DEFAULT TRUE,
    position     INT NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, slug)
);

CREATE TABLE posts (
    id             UUID PRIMARY KEY,
    workspace_id   UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    board_id       UUID NOT NULL REFERENCES boards(id) ON DELETE CASCADE,
    author_id      UUID NOT NULL REFERENCES users(id),
    title          TEXT NOT NULL,
    slug           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'open'
                   CHECK (status IN ('open', 'under_review', 'planned', 'in_progress', 'shipped', 'closed')),
    github_url     TEXT NOT NULL DEFAULT '',
    is_hidden      BOOLEAN NOT NULL DEFAULT FALSE,
    vote_count     INT NOT NULL DEFAULT 0,
    comment_count  INT NOT NULL DEFAULT 0,
    merged_into_id UUID REFERENCES posts(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, slug)
);

CREATE INDEX idx_posts_board_status_votes
    ON posts (workspace_id, board_id, status, vote_count DESC)
    WHERE is_hidden = FALSE AND merged_into_id IS NULL;
CREATE INDEX idx_posts_title_trgm ON posts USING GIN (title gin_trgm_ops);

CREATE TABLE post_attachments (
    id           UUID PRIMARY KEY,
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    post_id      UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    r2_key       TEXT NOT NULL,
    public_url   TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size_bytes   INT NOT NULL CHECK (size_bytes > 0 AND size_bytes <= 5242880),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE votes (
    post_id      UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (post_id, user_id)
);

CREATE TABLE comments (
    id           UUID PRIMARY KEY,
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    post_id      UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    author_id    UUID NOT NULL REFERENCES users(id),
    body         TEXT NOT NULL,
    is_internal  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_comments_post_created ON comments (post_id, created_at ASC);

CREATE TABLE changelogs (
    id              UUID PRIMARY KEY,
    workspace_id    UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    title           TEXT NOT NULL,
    slug            TEXT NOT NULL,
    content_md      TEXT NOT NULL,
    cover_image_url TEXT NOT NULL DEFAULT '',
    labels          TEXT[] NOT NULL DEFAULT '{}',
    published_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, slug)
);

CREATE TABLE changelog_posts (
    changelog_id UUID NOT NULL REFERENCES changelogs(id) ON DELETE CASCADE,
    post_id      UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    PRIMARY KEY (changelog_id, post_id)
);

CREATE TABLE email_unsubscribes (
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, user_id)
);

CREATE TABLE subscriptions (
    id                   UUID PRIMARY KEY,
    workspace_id         UUID NOT NULL UNIQUE REFERENCES workspaces(id) ON DELETE CASCADE,
    provider             TEXT NOT NULL CHECK (provider IN ('paddle', 'midtrans')),
    provider_customer_id TEXT NOT NULL,
    provider_sub_id      TEXT NOT NULL UNIQUE,
    plan                 TEXT NOT NULL CHECK (plan IN ('pro', 'growth')),
    status               TEXT NOT NULL CHECK (status IN ('active', 'past_due', 'canceled', 'expired')),
    current_period_end   TIMESTAMPTZ NOT NULL,
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE webhook_events (
    id           UUID PRIMARY KEY,
    provider     TEXT NOT NULL CHECK (provider IN ('paddle', 'midtrans')),
    event_id     TEXT NOT NULL,
    event_type   TEXT NOT NULL,
    payload      JSONB NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (provider, event_id)
);

CREATE TABLE background_jobs (
    id         BIGSERIAL PRIMARY KEY,
    job_type   TEXT NOT NULL,
    payload    JSONB NOT NULL,
    status     TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'done', 'failed')),
    attempts   INT NOT NULL DEFAULT 0,
    run_after  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_jobs_pending ON background_jobs (run_after) WHERE status = 'pending';
