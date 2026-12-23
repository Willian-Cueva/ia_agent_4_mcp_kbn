CREATE TABLE issue_sessions (
    issue_id    TEXT PRIMARY KEY,
    session_id  TEXT NOT NULL,
    agent_kind  TEXT NOT NULL,
    template_id TEXT NOT NULL,
    updated_at  TEXT NOT NULL
)
