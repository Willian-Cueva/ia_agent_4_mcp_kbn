# Trello adapter notes

What to know before you change `internal/tracker/trello`: the design decisions behind it, the places Trello's model does not line up with ours, and the traps that cost someone a day.

Last updated: 2026-12-24

## Shape of the package

One package registers the `trello` tracker kind. The orchestrator and `cmd/sortie` reach it through `internal/registry` and never call into this package directly. There is no Trello client library in the dependency set and there should not be one; the zero-runtime-dependency model is the reason. Transport and error classification come from `internal/httpkit`, state-source, comment normalization, label-write drivers, and batch state reads from `internal/issuekit`, and tracker-operation metrics from `internal/trackermetrics`.

The REST surface is the whole contract. Every read is composed from the board, lists, cards, labels, members, and card-actions routes; comments are actions, not a dedicated resource.

## Configuration

- `project` is the board id or the short link in the board URL. A full board URL (`https://trello.com/b/<shortLink>/...`) is accepted and reduced to its short link. Anything else — whitespace, slashes, query or fragment characters — is a construction error naming `tracker.project`.
- `api_key` is `<key>:<token>`. Both halves must be non-empty. The credential is sent only in the `Authorization` header, in the form `OAuth oauth_consumer_key="<key>", oauth_token="<token>"`; it never appears in a URL, query parameter, or request body. Config errors name the field and never print the credential — including the endpoint check below.
- `endpoint` defaults to `https://api.trello.com/1`. An endpoint carrying userinfo is rejected at construction, and an endpoint with a query or fragment is rejected by the shared endpoint parser. Neither message repeats the endpoint. This matters because the adapter suffixes API paths onto the endpoint: a token smuggled into the endpoint would ride in request URLs and in diagnostics.
- The offline validate hook mirrors the constructor — api_key format, endpoint shape, and query_filter grammar — so the offline verdict cannot drift from the construction verdict.

## query_filter

`tracker.query_filter` is a URL query fragment. Exactly three keys are accepted; anything else is a config error at construction, never ignored — a filter that is silently dropped would dispatch other people's work.

- `assignee=me` keeps only cards assigned to the credential's account. The account is resolved via `GET /1/members/me` and cached once it succeeds; a failure is not remembered. A reply without an id is a failure, because an empty id would drop the filter. If it cannot be resolved, the candidate read fails and returns no issue.
- `assignee=<username>` keeps only cards assigned to that board member username (matched ignoring letter case). An unknown username fails the read with a payload error rather than filtering to nothing.
- `label=<name>` is repeatable; a card must carry every named label, compared ignoring letter case.
- `exclude_label=<name>` is repeatable; a card that carries any of them is left out.

The filter applies to candidate reads only. State reads, by-states reads, fetch-by-id, and label writes ignore it.

## Where Trello's model does not match ours

**State is a list name.** An issue's state is the name of the list its card sits in, matched ignoring letter case. An archived card (`closed=true`), or a card in an archived list, is never a candidate; the lists route returns only open lists unless asked, so the adapter sends `filter=all`. A card archived while in a terminal list keeps that state; archived anywhere else, or moved to another board, it reads no state, so running work on it stops. A state outside the workflow's lists is left alone — the card stays where it is and is simply not dispatched.

**Two open lists can share a name.** Trello allows it and nothing prevents it. Candidate reads tolerate it (both lists' cards are candidates when the name is active). A transition to such a name fails with a clear payload error naming the state, because moving the card to one of them would be a guess. Rename one list and the transition works.

**No blocking relation.** Trello cards have no "blocked by" concept, so the adapter registers `BlockersUnsupported`: every candidate carries an empty, authoritative `BlockedBy` and never an unresolved marking. Do not invent a relation from card links or checklists.

**No progress category.** Lists carry no type or category, so `FetchBoardStates` reports the name of every open list once, in board order, with an empty category. `OwnIssuesFilter` is `assignee=me`.

**Identity.** `ID` is the card's stable id; `Identifier` is its short link, and both resolve through the card route and the state-batch reads. A card with no short link reports its id as the identifier so the normalized-fields clause never sees an empty handle.

**Creation time.** A card has no creation field; its id starts with it, as eight hex digits of Unix seconds.

**Labels are board objects with ids and colors.** A card's labels carry names, nullable colors, and board-scoped ids. A color-only label has an empty name; it never surfaces in `Issue.Labels`, which names labels. Two board labels may share a name, distinguished by id and color. Adding a label resolves the name against the board catalog and attaches by id — the first catalog match in board order. The catalog route returns 50 labels unless asked for more, so the adapter asks for the maximum of 1000. A name with no catalog match is created on the board with a default color, then attached; a label write that silently no-ops because the name does not exist is the failure this avoids. Removal deletes every label the card carries that names the argument, ignoring case, by id; a card carrying none receives no write request.

**Comments are actions.** A comment is an action of type `commentCard`: `data.text` is the body, `date` is the creation time, and `memberCreator` carries the author. Actions read newest first and are capped per read, so the adapter pages with the `before` cursor and re-sorts oldest first, dropping duplicates a page-boundary shift can produce. The author identity is the member's stable id — comparable with `TrackerUser.ID` — and the display author is the full name. Trello reports no account kind for a comment author, so `AuthorKind` is always the unknown value.

**Mentions are `@username`.** A Trello comment notifies a person only through the `@username` form. `FindUser` matches a board member by full name or username, ignoring case; two members with the same full name are ambiguous (use the username), and a member id no board member carries cannot be mentioned. `CommentMentioning` prefixes `@<username>` to the text and sends one create request. The username is remembered from the member read that resolved the user. A comment read back reports the members whose `@username` it contains; a name not seen before costs one read of the board's members, and a name no member carries is skipped.

## Writes

Writes happen only through `TransitionIssue`, `CommentIssue`, `CommentMentioning`, `AddLabel`, and `RemoveLabel`. A transition moves the card with one `PUT /1/cards/{id}` carrying the target `idList`; a card already in the target list sends no write. An archived card, a card in an archived list, or a card moved to another board cannot transition.

`CommentIssue` sends exactly one create request and returns the created action's id from that response — no read-back, no search. A create response without an id is a payload error. A failed write returns its classified error directly and is never retried inside the call, so a comment can never be posted twice by this adapter.

## Rate limits and errors

Trello answers a revoked or malformed token with a plain-text 401 body (`invalid token`), not JSON. The error classifier therefore never copies a response body into an error message: messages carry only the method, path, and status, plus — for a 429 only — the fixed limit-kind string (`API_TOKEN_LIMIT_EXCEEDED` or `API_KEY_LIMIT_EXCEEDED`) from the JSON body, which names the exhausted budget without carrying a credential. Status mapping mirrors the other adapters: 400 payload, 401/403 auth, 404 not found, 429 API (retryable), 5xx transport.

Documented budgets: 300 requests per 10 seconds per API key, 100 per 10 seconds per token, and a much stricter budget on `/1/members` itself (nested routes such as `/1/members/me` do not count against it). The adapter stays well inside these by resolving the credential account once, batching state reads five-at-a-time through the shared reader's concurrency bound, and never asking the board-cards route for inline actions (a large board then hits the documented `API_TOO_MANY_CARDS_REQUESTED` response-size limit); card actions are fetched per card instead.

## Pagination

Board cards and card actions page with an ISO-8601 `before` cursor over creation time (a card or action id is also accepted and its creation time derived). The default card order is the board's, which does not agree with that cursor and would skip or repeat cards, so the adapter sends `sort=-id`, newest first. It pages board cards at the route's 1000-result cap and card actions at 100 per read. A page that returns fewer than the requested limit ends the walk; a full page advances the cursor to the last item's id.

## What is unverified

The following are implemented from the official REST reference and the service guides, and are marked unverified until the env-gated suite runs against a real board:

- The exact `fields` list behavior of the board-cards route on very large boards (whether `filter=open` plus the 1000 cap composes as documented).
- Whether attaching an already-attached label id is a success on every board (the adapter confirms by read either way, so a silent no-op reply still surfaces as the shared payload error rather than a false success).
- The `before`-cursor direction on the board-cards route for cards created in the same second (the walk still terminates on a short page; ordering of same-second cards follows Trello's own order).
- Comment `memberCreator` expansion on cards whose author has left the board (the `idMemberCreator` fallback covers a missing expanded member).

## Where to get the facts

Do not take route shapes, parameter lists, or status codes from this document; it deliberately does not carry them. In order of authority:

1. **The Trello REST API reference** at developer.atlassian.com/cloud/trello/rest — every route, field list, and parameter the adapter uses.
2. **The REST guides** — API introduction, nested resources, object definitions, rate limits, and authorization — for pagination, limits, and the Authorization header form.
3. **A live probe against a real board**, carrying the same credential shape the adapter carries. Several documented behaviors (the board-cards filter composition above) are only settled by observing them.

When a question is "what values can this field take", introspect the board and fold anything unrecognized into the safe verdict, not to an enumeration.
