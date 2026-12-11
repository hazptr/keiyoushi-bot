# Anti-spam

Package `internal/antispam`. Replaces Honeypot. Two independent checks run on every new message in
`GUILD_ID`: the **honeypot channel** and the **cross-channel duplicate detector**. Decision logic is in
`decide.go` (pure, unit-tested); Discord and database side effects are in `antispam.go`.

Anti-spam is the first step of the message chain ([architecture.md](architecture.md#the-module-host)).
A message it acts on (live mode) is dropped from the chain, so later steps never answer or count spam;
in shadow mode it always passes the message on. Its `/status` row shows the mode.

## Who is checked

Anti-spam looks only at message creates (not edits). It skips a message entirely, with neither check,
when the author is:

- a bot, a webhook, or Discord's system user, or the message is a system message (joins, boosts, pins…);
- the server owner (from the guild cache);
- **staff**: holds a role in `STAFF_ROLE_IDS`, or their server-wide permissions (from the cached roles,
  ignoring channel overwrites) include any of Administrator, Manage Server, Ban Members, Kick Members,
  Moderate Members, Manage Messages.

A message in the honeypot channel goes only to the honeypot check, never to the duplicate detector.

## Honeypot channel

Set `HONEYPOT_CHANNEL_ID` to a channel no real member has a reason to post in. Any checked message there
triggers `HONEYPOT_ACTION`:

| Step | Live | Shadow |
|---|---|---|
| 1 | Ban the author, deleting `HONEYPOT_DELETE_MESSAGES` of their history. Audit-log reason: `Honeypot: posted in the honeypot channel`. | nothing |
| 2 | `softban` only: lift the ban straight away (reason `Honeypot softban: lift ban`). | nothing |
| 3 | If both succeeded: open a case (action `ban`/`softban`, source `antispam`, moderator = the bot, `extra.honeypot_message_id`). | nothing |
| 4 | Record the hit in `honeypot_hits` (content, attachments, action, shadow flag, error text, case ID). | same, with `shadow = true` |
| 5 | Post an alert to the mod log channel. | same, marked `[shadow]` |

The alert shows the author (mention, username, ID), the channel, the message text in a code block (up
to 3500 characters) and an *Attachments* field with each file name and URL.

| Outcome | Alert title | Colour |
|---|---|---|
| Live, success | `Honeypot: banned` / `Honeypot: softbanned` | red |
| Live, ban or unban failed | `Honeypot: ban FAILED` / `Honeypot: softban FAILED`, with an *Error* field | red |
| Shadow | `[shadow] Honeypot: would ban` / `… would softban` | grey |

## Cross-channel duplicates

Every checked message outside the honeypot is reduced to a set of **keys**:

- **Text**: the content normalised (Unicode NFKC, lower case, invisible format characters such as
  zero-width spaces and direction marks removed, runs of whitespace collapsed to one space, trimmed).
  Counted only if at least `DUPLICATE_MIN_TEXT_LENGTH` characters long.
- **Attachments**, one key each, always counted. Images are fingerprinted by size, dimensions and
  Discord's thumbhash placeholder (so a re-upload under another name matches); other files by size,
  content type and lower-cased file name. Files are never downloaded.

The detector keeps, per user and in memory, the keys of their posts from the last `DUPLICATE_WINDOW`
(by message timestamp, inclusive at the edge; events arriving out of order are handled). When any one
key has been posted in `DUPLICATE_CHANNELS` or more distinct channels within the window, the run
**triggers** and the user's tracked history is cleared, so the same copies don't trigger again. Copies
posted after a trigger start a new run.

On a trigger:

| Step | Live | Shadow |
|---|---|---|
| 1 | Time the author out for `DUPLICATE_TIMEOUT`. Reason: `Anti-spam: same message in N channels within W`. | nothing |
| 2 | If the timeout succeeded: open a `timeout` case (source `antispam`, `expires_at` set). | nothing |
| 3 | Delete every tracked copy carrying the key (including repeats in the same channel), whether or not the timeout worked. | nothing |
| 4 | Post an alert to the mod log channel, pinging `ANTISPAM_ALERT_ROLE_ID` if set. | same, marked `[shadow]`, no ping |

The alert shows the author, the triggering message's text (up to 3000 characters), the channels, the
number of copies, the timeout length and, if any step failed, an *Errors* field listing each failure.
Live title `Anti-spam: cross-channel duplicates, timed out` (orange); shadow title
`[shadow] Anti-spam: would time out and delete copies` (grey). The live title is the same when the
timeout failed; the *Errors* field says so.

Duplicate runs are not stored in the database apart from the case. The detector's memory is lost on
restart.

## Shadow mode

`SHADOW_MODE=true` (the default, also when unset) makes anti-spam take **no action on Discord**: no ban,
unban, timeout or delete, no case, no role ping. Everything else still happens: detection, the
`honeypot_hits` row (with `shadow = true`), the process log line and the grey `[shadow]` alert. Use it to
compare the bot against the old one before going live. Event logging ([logging.md](logging.md)) is not
affected by shadow mode.

## Configuration

`HONEYPOT_CHANNEL_ID`, `HONEYPOT_ACTION`, `HONEYPOT_DELETE_MESSAGES`, `DUPLICATE_CHANNELS`,
`DUPLICATE_WINDOW`, `DUPLICATE_MIN_TEXT_LENGTH`, `DUPLICATE_TIMEOUT`, `ANTISPAM_ALERT_ROLE_ID`,
`STAFF_ROLE_IDS`, `SHADOW_MODE`; alerts go to `LOG_CHANNEL_MOD` (or `LOG_CHANNEL_ID`). Details and
limits: [configuration.md](configuration.md).

## Required permissions

| Permission | For |
|---|---|
| Ban Members | honeypot ban and softban |
| Moderate Members | duplicate-spam timeout |
| Manage Messages | deleting duplicate copies |
| View Channel in the honeypot channel and every watched channel | receiving the messages |
| View Channel, Send Messages, Embed Links in the mod log channel | alerts |
| Mention Everyone, or a mentionable alert role | the alert ping; without either, Discord sends the alert without pinging |

Gateway intents: Guild Messages, Message Content (privileged), Guild Members (privileged, for the member
cache used by the staff check). Role hierarchy: Discord refuses to ban or time out anyone whose highest
role is at or above the bot's.

## Failure behaviour

- Messages are handled per author in arrival order, one at a time, with a one-minute budget for all of a
  message's Discord and database calls (from when its turn comes).
- A failed ban/unban is recorded in the hit (`error`), logged at error level and shown in the alert; no
  case is opened. A failed timeout or delete is listed in the alert's *Errors* field and the process log.
  Nothing is retried.
- A failed case insert or `honeypot_hits` insert is logged at error level; the action and the alert still
  go ahead. All failures of one message are logged together, once.
- Alerts are queued for the mod log channel and posted in order (see
  [logging.md](logging.md#posting)). With no mod log channel configured, actions still happen and only the
  process log records them. A failed alert post is logged at error level.
- Several honeypot messages from one user in quick succession are handled one after another but
  independently (one ban attempt, case, hit and alert each).
