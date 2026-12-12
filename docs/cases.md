# Cases

Packages `internal/cases` (the store and the mod-log posts, a shared service) and `internal/mod` (the
`/case` and `/history` commands). A case records one moderation action on a member: what was done, by
whom, why, and when it ends. Anti-spam opens one for each ban, softban and timeout it carries out; the
mod commands will open theirs the same way.

## What a case holds

| Field | Meaning |
|---|---|
| Number | Sequential per guild, from 1. Never reused: a case is never deleted. |
| Action | `warn`, `note`, `timeout`, `untimeout`, `kick`, `ban`, `tempban`, `unban`, `softban`. Shown as `warning`, `note`, `timeout`, `timeout removed`, `kick`, `ban`, `temporary ban`, `unban`, `softban`. |
| Member, moderator | User IDs. For anti-spam's cases the moderator is the bot. |
| Reason | Free text; none is allowed. |
| Source | `bot` (a command), `antispam`, or `audit` (an action taken outside the bot, read from the audit log; not opened yet). |
| Opened, expires | When it was opened; when a timeout or temporary ban ends. |
| Active | False once the action was undone or ran out (set by later slices). |
| Mod-log post | The channel and message of its post, once sent. |
| Reason edit | Who last changed the reason, and when. |

## Numbering

Each guild has a counter row (`case_counters`). Opening a case increments it and inserts the case in
one statement, so:

- concurrent cases get distinct, consecutive numbers: the counter row stays locked until the
  transaction that took a number ends, and the next one waits for it;
- a case that is rejected, or whose transaction rolls back, gives its number back: the next case takes
  it, so the numbers have no gaps.

A feature can open a case inside its own transaction (a temporary ban will commit its case and its
scheduled unban together); the service never begins one.

## Mod-log posts

Every new case is posted to the mod log channel (`shared.log_mod`) as an embed:

- title `Case <number>: <action>`, coloured by action (red for bans, orange for kicks and timeouts,
  yellow for warnings, green for lifting one, grey for notes);
- *Member* and *Moderator* (mention and ID); *Source* for anti-spam and audit-log cases; *Expires* (date
  and relative time) when set; *Active: No* once undone;
- *Reason* (Markdown escaped, up to 1024 characters, `None` without one), and *Reason edited* with who
  and when after an edit;
- the time it was opened.

The feature that opened the case posts it with `Post(ctx, caseID, post)`, where `post` is the feature's
own alert (or nothing). The case's embed goes first and the alert's embeds follow, in one message: the
case post is the alert, so each action shows once in the mod log, the case saying what was done and the
alert what was detected. The alert's embeds are stored on the case (`log_extra`), so a reason edit and
`/case` show them too.

`Post` reads the case again on the database pool, outside the caller's transaction, so posting before
the commit can't happen: a case that isn't committed (rolled back, or not yet visible) is not posted,
its alert goes out alone and a warning is logged. With the mod log off (`log_mod` unset) nothing is
posted and the case has no post. The post goes through the shared log queue
([logging.md](logging.md#posting)) and never shares a message with other posts. Once it is sent, its
channel, message and alert embeds are stored on the case.

Editing a reason edits the case's post in the channel it was posted to, even if the mod log has moved
since, keeping the alert's embeds. The edit is built from the case as it is when the edit is sent, so
the post always ends up showing the latest reason. A reason edited while the post is still queued is
caught when the post is sent: recording the post returns the case as it is then, and the post is edited
if it differs. That catch-up edit is sent even when the bot is shutting down, as long as the log queue's
shutdown budget lasts.

## Commands

Both are guild commands that everyone in the server sees; only staff (the server owner, members with
Administrator, members with a role in `shared.staff_roles`) get an answer, anyone else gets `Not
staff.`. Answers are ephemeral: only the member who ran the command sees them.

| Command | Answer |
|---|---|
| `/case <number>` | The case's post as it stands in the mod log (the case embed, then the alert's embeds if any), or `Case <number>: not found.` |
| `/history <member>` | The member's cases, newest first, ten per page: title `History: <n> cases`, the member, then a line per case (`Case 42: warning`, the date, the reason up to 100 characters), and `Page <p> of <total>`. With more than one page, *Previous* and *Next* buttons turn the page (disabled at either end). |

Reasons in the history are shown on one line: runs of spaces and line breaks become one space before the
reason is cut to 100 characters.

The page buttons check the staff rule again: the ephemeral page stays on the screen of a member who has
since lost the staff role, and its buttons would otherwise keep working for them. A page past the last
(only a crafted ID, since cases are never removed) shows the last page.

## Configuration

Cases use the shared settings only: `shared.log_mod` for the posts and `shared.staff_roles` for the
commands ([configuration.md](configuration.md)). The `mod` module is down while the shared group is
invalid.

## Required permissions

In the mod log channel: View Channel, Send Messages and Embed Links, as for every log. Editing its own
posts needs nothing more.

## Failure behaviour

- A failed case insert is the opening feature's error (anti-spam logs it and carries on with its alert).
- A post or edit that fails is logged at error level by the log queue and counted in its `/status` row;
  it is not retried. A post that never went out leaves the case without a post, so later reason edits
  edit nothing.
- A post whose message can't be recorded on the case is logged at error level; the post stays, and
  later reason edits don't reach it.
- An edit of a post deleted by hand gets Discord's *Unknown Message*: the case forgets its post (channel,
  message and alert embeds), a warning is logged, and it doesn't count as a failure in `/status`.
  Later reason edits edit nothing.
- A case whose post was queued but never sent (dropped from a full queue, or left at shutdown) has no
  post.
- If `Post` can't read the case, it logs an error and posts the alert alone; the case has no post.
- The commands answer within Discord's three seconds with no deferral: `/case` reads the case once,
  `/history` counts the member's cases and then reads one page. A failed read, or a member the cache
  can't apply the staff rule to, gets the bot's generic error reply.

## Shadow mode

Cases record actions that happened, so shadow mode never opens one: anti-spam in shadow mode opens no
case, and its alert goes out on its own (as does the alert of an action that failed). The commands
only read and ignore it.
