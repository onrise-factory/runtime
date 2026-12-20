CREATE TABLE runs (
    id         TEXT PRIMARY KEY,
    factory    TEXT NOT NULL,
    state      TEXT NOT NULL,
    created_at TEXT NOT NULL,
    version    INTEGER NOT NULL
);

CREATE TABLE attempts (
    id          TEXT PRIMARY KEY,
    run_id      TEXT NOT NULL REFERENCES runs(id),
    base_commit TEXT NOT NULL,
    started_at  TEXT NOT NULL
);
CREATE INDEX attempts_run_id ON attempts(run_id);

CREATE TABLE check_attempts (
    run_id     TEXT NOT NULL REFERENCES runs(id),
    name       TEXT NOT NULL,
    attempt    TEXT NOT NULL,
    passed     INTEGER NOT NULL,
    started_at TEXT NOT NULL,
    ended_at   TEXT NOT NULL,
    PRIMARY KEY (name, attempt)
);
