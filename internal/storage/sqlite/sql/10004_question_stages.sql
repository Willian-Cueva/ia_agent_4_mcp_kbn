-- Every question recorded before stages existed went to the expert.
ALTER TABLE issue_questions ADD COLUMN stage TEXT NOT NULL DEFAULT 'expert';
ALTER TABLE issue_questions ADD COLUMN question TEXT NOT NULL DEFAULT '';

CREATE TABLE issue_answers (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    issue_id    TEXT NOT NULL,
    body        TEXT NOT NULL,
    answered_at TEXT NOT NULL
);
CREATE INDEX idx_issue_answers_issue ON issue_answers (issue_id, id);
