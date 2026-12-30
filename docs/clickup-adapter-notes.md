# ClickUp adapter notes

The ClickUp adapter maps one List's tasks to Sortie issues. A task's
List status name is the issue state, task tags are labels, and a
"waiting on" dependency is a blocker. The adapter registers kind
`clickup` and implements the tracker, board-reader, user-mentioner,
and project-linker contracts.

## Configuration

Under `tracker` in the workflow configuration:

| Key | Required | Meaning |
| --- | --- | --- |
| `project` | yes | The numeric ClickUp List id. |
| `api_key` | yes | The personal API token. Sent unchanged in the `Authorization` header (no `Bearer` prefix). |
| `endpoint` | no | API base URL. Defaults to `https://api.clickup.com/api`; request paths append `/v2/...`. |
| `query_filter` | no | URL query fragment. See below. |
| `active_states`, `terminal_states`, `handoff_state`, `in_progress_state` | no | Standard Sortie state sets; matching is case-insensitive. |
| `user_agent` | no | `User-Agent` header value. Defaults to `sortie/dev`. |

One setting goes in a top-level `clickup` block, not under `tracker`:
`clickup.workspace_id`, the Workspace (team) id. It is optional. Custom
task ids need it when the token sees several workspaces, and the web
address of the List is built only when it is set.

Config errors name the offending field and never print the token.

### Query filter

`query_filter` is a URL query fragment over exactly three keys and
applies to candidate reads only (by-state and by-id reads stay
unfiltered):

- `assignee=me` — resolves the credential's account through
  `GET /v2/user` and filters by it. The request carries `assignees[]`,
  and the adapter checks each task's assignees again, so a parameter
  the API ignored would never yield other people's work. If the account cannot be
  resolved, the candidate read fails and returns no issue.
- `assignee=<numeric user id>` — filters by that user id.
- `label=<name>` — repeatable; a task must carry every named label
  (case-insensitive) to be a candidate.
- `exclude_label=<name>` — repeatable; a task that carries any of them
  is never a candidate.

Any other key, a bare pair without `=`, an empty segment, a fragment
(`#`), or a non-numeric non-`me` assignee value is a config error at
construction, never silently ignored.

## Endpoints used

| Purpose | Endpoint |
| --- | --- |
| List tasks | `GET /v2/list/{list_id}/task` |
| One task | `GET /v2/task/{task_id}` (`custom_task_ids=true&team_id=...` for custom ids) |
| List statuses | `GET /v2/list/{list_id}` |
| Update status | `PUT /v2/task/{task_id}` with `{"status": "<name>"}` |
| Read comments | `GET /v2/task/{task_id}/comment` |
| Read a comment's thread | `GET /v2/comment/{comment_id}/reply` |
| Create comment | `POST /v2/task/{task_id}/comment` |
| Add label | `POST /v2/task/{task_id}/tag/{tag_name}` |
| Remove label | `DELETE /v2/task/{task_id}/tag/{tag_name}` |
| Resolve `me` | `GET /v2/user` |
| List members | `GET /v2/list/{list_id}/member` |
| Workspaces / roster | `GET /v2/team` |

All requests go through the shared HTTP client with the token in
`Authorization`. Error mapping: 401/403 → auth, 404 → not found,
400 → payload, 429 → API (the `X-RateLimit-Reset` value is included
in the message), 5xx → transport, any other status → API. Of an error
body only `ECODE` reaches the message; the rest could repeat the token.

## Mapping

### Issues

- `ID` is the stable alphanumeric task `id`.
- `Identifier` is `custom_id` when set, otherwise the task `id`.
  `DisplayID` stays empty.
- `State` is `status.status`, taken verbatim; matching against
  configured states is case-insensitive.
- `Title` is `name`; `Description` is `description`; `URL` passes
  through the task `url` field.
- `Labels` are the tag names, lowercased and always complete (non-nil)
  on every issue.
- `Priority` parses the priority `id` (`"1"` urgent …
  `"4"` low) as an integer.
- `Parent` carries the `parent` task id when present; `Assignee`
  carries the first assignee's display name.
- `CreatedAt`/`UpdatedAt` convert the API's milliseconds-since-epoch
  strings to RFC3339 with millisecond precision.
- Candidate reads always request `include_closed=true`,
  `include_timl=true` (tasks whose home List is elsewhere), and
  `subtasks=true`, then filter locally, so archived tasks are never
  candidates and the filter semantics are exact.
- Candidates keep the List's order; the orchestrator sorts them for
  dispatch.

### Blockers

The adapter registers `BlockersFromCandidates`. ClickUp puts the same
`dependencies` entry on both tasks of a relation: `task_id` waits on
`depends_on`. Only entries whose `task_id` is the task itself become
`BlockedBy`; reading the entry in both directions would make the two
tasks wait on each other forever. A blocker already read during the
List scan contributes its state and custom id; any other blocker is
read by id. A blocker that cannot be read keeps an empty `State`, which
the dispatch gate reads as not finished, never as finished.

### Comments

- Reads page newest-first (25 per page by default). The next page
  needs `start=<last comment date>&start_id=<last comment id>`
  together. The adapter walks that cursor, skips the repeated cursor
  comment, and returns comments oldest-first, deduplicated by id.
- A list read leaves out the replies in a comment's thread and reports
  only `reply_count`. The adapter reads the thread of each comment
  that has replies, because people answer a question there.
- Body comes from `comment_text`, falling back to the joined
  `comment[].text` segments.
- `AuthorID` is the numeric user id as text, so it compares exactly
  with `TrackerUser.ID`; `AuthorKind` is person when a user id is
  present, unknown otherwise.
- `Mentions` are the user ids of the `tag` segments in `comment`.
- Dates are milliseconds-since-epoch and are converted to RFC3339 so
  they parse exactly.
- `CommentIssue` sends exactly one create request
  (`comment_text` + `notify_all=false`) and returns the `id` from the
  create response; there is no read-back. A create response without
  an `id` is a payload error.
- `CommentMentioning` sends one create with the legacy rich-array
  `comment` body: a tag segment `{"type":"tag","user":{"id":N}}`
  followed by the text segment. The user id must be numeric.

### Labels

Tags are added with `POST` and removed with `DELETE` on the task's
tag path. Removal removes every tag naming the label ignoring case.
Both writes go through the shared label drivers, which confirm via a
follow-up task read because the tag endpoints return no label set.
A blank label is a payload error before any request; removing an
absent label is a no-op success.

### Transitions

`TransitionIssue` first reads the List statuses (`GET /v2/list/...`).
An unknown target is a payload error and no write is sent; a known
target (matched case-insensitively, sent in its canonical spelling)
is one `PUT /v2/task/{id}` with `{"status": "<name>"}`.

### Board states

`FetchBoardStates` reads the List statuses, deduplicated by name in
list order, and maps the documented status `type`:

| Type | Category |
| --- | --- |
| `open`, `unstarted` | waiting |
| `custom`, `active` | started |
| `done`, `closed` | done |
| anything else | (empty) |

`OwnIssuesFilter()` returns `assignee=me`.

### Users

`FindUser` matches display name or email exactly, ignoring case.
Members come from the List's explicit members
(`GET /v2/list/{id}/member`) unioned with the workspace roster
(`GET /v2/team`), deduplicated by id, because the list endpoint
reports only people with explicit List access. Zero matches is
not-found; several matches is a payload error asking for an email.

### Identifier lookup

There is no batch endpoint, so each state read is one task read per id
(404 is omitted, other errors fail the call). An identifier with a dash,
such as `PROJ-7`, is a custom id and is read with
`custom_task_ids=true&team_id=...`; any other is a native id. The
workspace id comes from `clickup.workspace_id`, or from `GET /v2/team`
when the token sees exactly one workspace. A failed lookup is not
remembered.

## Limits and unverified points

- Rate limits are per token by workspace plan (100/minute on
  Free/Unlimited/Business, 1,000 on Business Plus, 10,000 on
  Enterprise). The adapter does not retry; a 429 surfaces as an API
  error carrying the reset timestamp from `X-RateLimit-Reset`.
- List reads page 100 tasks at a time (`page` is 0-based,
  `last_page` ends the walk); comment reads page 25 at a time.
- The list schema documents `assignees`/`tags` loosely (string items
  in one place, objects elsewhere); the adapter decodes the object
  shapes. A payload with the string shapes fails the read, so nothing
  is dispatched. Only a real List settles which one is sent.
- The `custom` status `type` semantics are inferred (a
  user-defined in-progress-style status) and grouped with `active`.
- The create-comment reference documents only `comment_text`; the
  rich `comment` array and its mention segment come from the comment
  formatting guide.
- `GET /v2/team` returns every workspace the token can see. Without
  `clickup.workspace_id` the member search covers all of them.
- ClickUp answers 401, not 404, for some ids the token cannot reach,
  so such an id fails a state read as an authentication error.
- No live verification was performed. An env-gated integration test
  (`SORTIE_CLICKUP_TEST=1`) covers board states and candidates
  against a real List and skips cleanly otherwise.

## Sources

- https://developer.clickup.com/llms.txt (index)
- https://developer.clickup.com/reference/gettasks.md
- https://developer.clickup.com/reference/gettask.md
- https://developer.clickup.com/reference/gettaskcomments.md
- https://developer.clickup.com/reference/getthreadedcomments.md
- https://developer.clickup.com/reference/createtaskcomment.md
- https://developer.clickup.com/reference/adddependency.md
- https://developer.clickup.com/docs/comment-formatting.md
- https://developer.clickup.com/docs/common_errors.md
