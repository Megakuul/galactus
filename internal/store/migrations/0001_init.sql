-- Times are INTEGER Unix nanoseconds in UTC (NULL for the zero time) so that
-- they sort numerically and round-trip exactly. Nested structs are JSON TEXT.

CREATE TABLE projects (
    id             TEXT PRIMARY KEY,
    slug           TEXT NOT NULL UNIQUE,
    name           TEXT NOT NULL,
    github_repo    TEXT NOT NULL,
    default_branch TEXT NOT NULL,
    default_agent  TEXT NOT NULL,
    account_id     TEXT NOT NULL,
    created_at     INTEGER,
    archived       INTEGER NOT NULL
);
CREATE INDEX projects_created ON projects (created_at, id);

CREATE TABLE accounts (
    id         TEXT PRIMARY KEY,
    provider   TEXT NOT NULL,
    label      TEXT NOT NULL,
    config_dir TEXT NOT NULL,
    disabled   INTEGER NOT NULL,
    usage      TEXT NOT NULL
);

CREATE TABLE sessions (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL,
    account_id   TEXT NOT NULL,
    agent        TEXT NOT NULL,
    title        TEXT NOT NULL,
    state        TEXT NOT NULL,
    branch       TEXT NOT NULL,
    agent_ref    TEXT NOT NULL,
    handoff_from TEXT NOT NULL,
    created_at   INTEGER,
    updated_at   INTEGER
);
CREATE INDEX sessions_project_created ON sessions (project_id, created_at, id);
CREATE INDEX sessions_created ON sessions (created_at, id);

-- Events cascade with their session. Sessions are upserted with
-- ON CONFLICT DO UPDATE, never REPLACE, so an update does not delete them.
CREATE TABLE events (
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    seq        INTEGER NOT NULL,
    time       INTEGER,
    kind       TEXT NOT NULL,
    data       BLOB,
    PRIMARY KEY (session_id, seq)
);

CREATE TABLE nodes (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    online       INTEGER NOT NULL,
    last_seen    INTEGER,
    capabilities TEXT NOT NULL,
    limits       TEXT NOT NULL,
    load         TEXT NOT NULL,
    enrolled_at  INTEGER
);
CREATE INDEX nodes_name ON nodes (name, id);

CREATE TABLE jobs (
    id         TEXT PRIMARY KEY,
    node_id    TEXT NOT NULL,
    project_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    argv       TEXT NOT NULL,
    state      TEXT NOT NULL,
    exit       TEXT,
    created_at INTEGER,
    ended_at   INTEGER
);
CREATE INDEX jobs_session_created ON jobs (session_id, created_at, id);
CREATE INDEX jobs_created ON jobs (created_at, id);

CREATE TABLE questions (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL,
    session_id  TEXT NOT NULL,
    text        TEXT NOT NULL,
    options     TEXT NOT NULL,
    answer      TEXT NOT NULL,
    answered    INTEGER NOT NULL,
    asked_at    INTEGER,
    answered_at INTEGER
);
CREATE INDEX questions_project_open ON questions (project_id, answered, asked_at, id);
CREATE INDEX questions_open ON questions (answered, asked_at, id);
CREATE INDEX questions_asked ON questions (asked_at, id);

CREATE TABLE ideas (
    id         TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    text       TEXT NOT NULL,
    source     TEXT NOT NULL,
    created_at INTEGER,
    session_id TEXT NOT NULL
);
CREATE INDEX ideas_project_created ON ideas (project_id, created_at, id);
CREATE INDEX ideas_created ON ideas (created_at, id);

CREATE TABLE kv (
    ns    TEXT NOT NULL,
    key   TEXT NOT NULL,
    value BLOB NOT NULL,
    PRIMARY KEY (ns, key)
) WITHOUT ROWID;
