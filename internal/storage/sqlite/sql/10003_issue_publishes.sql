CREATE TABLE issue_publishes (
    issue_id     TEXT PRIMARY KEY,
    parked_at    TEXT NOT NULL,
    merge_commit TEXT NOT NULL,
    pushed_at    TEXT NOT NULL,
    failures     INTEGER NOT NULL,
    reason       TEXT NOT NULL,
    stopped      INTEGER NOT NULL
);
