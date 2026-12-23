CREATE TABLE issue_questions (
    issue_id   TEXT PRIMARY KEY,
    parked_at  TEXT NOT NULL,
    expert_id  TEXT NOT NULL,
    comment_id TEXT NOT NULL
);
