# Anti-spam

Package `internal/antispam`. Two independent checks run on every new message in
`GUILD_ID`: the **honeypot channel** and the **cross-channel duplicate detector**. Decision logic is in
`decide.go` (pure, unit-tested); Discord and database side effects are in `antispam.go`.

Anti-spam is the first step of the message chain ([architecture.md](architecture.md#the-module-host)).
A message it acts on (live mode) is dropped from the chain, so later steps never answer or count spam;
in shadow mode it always passes the message on. Its `/status` row shows `Shadow mode: on` or `off`.

## Who is checked

Anti-spam looks only at message creates (not edits). A message counts as its author's, with two
exceptions:

- **User-installed apps**: a message an app posts under the authority of a member who installed it on
  their own account (not the server) counts as that member's, even when someone else clicked the button
  that made the app post it. The checks and actions apply to the installing member; the app's message is
  what gets deleted, and alerts add a *Via app* field. The member's roles come from the member cache (as
  they are when the message is handled), or from Discord when the cache lacks them; if that fetch fails
  too, the message is not checked and a warning is logged, since anti-spam can't tell whether they are
  staff. Apps installed on the server stay exempt like any bot.

  An app reply that is deferred (posted empty while the app is "thinking", its text added by an edit)
  carries no text when it is created, so the duplicate detector doesn't see that text; the honeypot,
  which doesn't need the text, still catches it.
- **Forwarded messages**: the text and files of the forwarded message count as the message's own, for
  both checks, the `honeypot_hits` row and the alert.

It skips a message entirely, with neither check, when the sender is:

- a bot, a webhook, or Discord's system user, or the message is a system message (joins, boosts, pins…);
- **staff**, by the bot's one staff rule ([configuration.md](configuration.md#staff)): the server
  owner (from the guild cache), a member whose server-wide permissions (from the cached roles)
  include Administrator, or one with a role in `shared.staff_roles`. Moderator permissions alone
  (Manage Server, Ban, Kick or Moderate Members, Manage Messages) don't make a member staff, so
  anti-spam acts on a moderator without a staff role like on anyone else;
- **exempt**: holds a role in anti-spam's `exempt_roles` (`ANTISPAM_EXEMPT_ROLE_IDS`): members
  who aren't staff but are never checked, such as trusted regulars.

If the guild or one of the sender's roles isn't in the cache, anti-spam can't apply the staff rule:
the message is not checked and a warning is logged (`sender's roles not cached, not checked`), as
for a user-installed app whose member can't be fetched. Bots, webhooks and system messages are
skipped before that.

A message in the honeypot channel goes only to the honeypot check, never to the duplicate detector.

## Honeypot channel

Set `HONEYPOT_CHANNEL_ID` to a channel no real member has a reason to post in. Any checked message there,
or in a thread or forum post under it, triggers `HONEYPOT_ACTION`. Threads are recognised from the
channel cache, which Discord fills as threads are created, unarchived or listed on connect: a message in
an archived thread the bot hasn't seen since it connected counts as the thread's own channel, not the
honeypot, unless the thread was unarchived before the message arrived.

| Step | Live | Shadow |
|---|---|---|
| 1 | Ban the author, deleting `HONEYPOT_DELETE_MESSAGES` of their history. Audit-log reason: `Honeypot: message in honeypot channel`. | nothing |
| 2 | `softban` only: lift the ban straight away (reason `Honeypot: softban, ban lifted`). | nothing |
| 2a | Message posted through a user-installed app: delete it (same reason), since the ban's deleted history covers only the member's own messages. | nothing |
| 3 | If the ban succeeded: open a case (action `ban`/`softban`, source `antispam`, moderator = the bot, `extra.honeypot_message_id`). If a softban's unban failed, the member stays banned and the case says `ban`. | nothing |
| 4 | Record the hit in `honeypot_hits` (content, attachments, action, shadow flag, error text, case ID). The action is `ban` when a softban's unban failed, as in the case. | same, with `shadow = true` |
| 5 | Post an alert to the mod log channel. With a case open, the alert is the case's post: one message with the case embed first ([cases.md](cases.md#mod-log-posts)). | same, titled `… skipped (shadow mode)` |

The alert shows the sender (mention, username with Markdown escaped, ID), the channel, the message text in a code block (up
to 3500 characters, 2400 when the alert carries a case, so the message stays within Discord's 6000
characters even after a reason edit) and an *Attachments* field with each file name and URL.

| Outcome | Alert title | Colour |
|---|---|---|
| Live, success | `Honeypot: banned` / `Honeypot: softbanned` | red |
| Live, ban failed (nothing done) | `Honeypot: ban failed` / `Honeypot: softban failed`, with an *Error* field | red |
| Live, softban's unban failed (member still banned) | `Honeypot: banned, unban failed`, with an *Error* field `lift ban: …` | red |
| Shadow | `Honeypot: ban skipped (shadow mode)` / `Honeypot: softban skipped (shadow mode)` | grey |

A failed delete of an app's message adds a `delete <id>: …` line to the *Error* field without changing
the title.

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
**triggers** and the user's tracked history is cleared, so the same copies don't trigger again.

For ten minutes after a trigger (on the bot's clock), any further message from the user carrying the
key that triggered is a **late copy**, usually one already on its way when the timeout landed: it is
deleted (reason as for the run) and nothing else happens (no timeout, case or alert; in shadow mode only
the process log notes it). Other messages are checked as usual, and after the ten minutes copies start
a new run.

On a trigger:

| Step | Live | Shadow |
|---|---|---|
| 1 | Time the author out for `DUPLICATE_TIMEOUT`. Reason: `Duplicate spam: same message in N channels within W`. | nothing |
| 2 | If the timeout succeeded: open a `timeout` case (source `antispam`, `expires_at` set). | nothing |
| 3 | Delete every tracked copy carrying the key (including repeats in the same channel), whether or not the timeout worked. | nothing |
| 4 | Post an alert to the mod log channel, pinging `ANTISPAM_ALERT_ROLE_ID` if set. With a case open, the alert is the case's post, as for the honeypot. | same, titled `… skipped (shadow mode)`, no ping |

The alert shows the sender (name escaped), the triggering message's text (up to 3000 characters, 2400 with a case), the
channels, the number of copies, the timeout length and, if any step failed, an *Errors* field listing
each failure. Live title `Duplicate spam: timed out` (orange), or `Duplicate spam: timeout failed` when the
timeout failed; shadow title `Duplicate spam: timeout and deletes skipped (shadow mode)` (grey).

The ping only notifies if Discord lets the bot mention the role: the role must be mentionable (Server
Settings → Roles → *Allow anyone to @mention this role*), or the bot needs Mention Everyone. Otherwise
the alert is posted without a notification.

Duplicate runs are not stored in the database apart from the case. The detector's memory is lost on
restart.

## Shadow mode

The `shadow` setting (on by default; seeded from `SHADOW_MODE` on the first start) makes anti-spam take **no action on Discord**: no ban,
unban, timeout or delete, no case, no role ping. Everything else still happens: detection, the
`honeypot_hits` row (with `shadow = true`), the process log line and the grey `… skipped (shadow mode)` alert. Repeats
are handled as in live mode (one alert per burst, late copies only logged), so the alerts match what
live mode would do. Going live: [setup.md](setup.md#going-live). Event logging ([logging.md](logging.md)) is not
affected by shadow mode.

## Configuration

`HONEYPOT_CHANNEL_ID`, `HONEYPOT_ACTION`, `HONEYPOT_DELETE_MESSAGES`, `DUPLICATE_CHANNELS`,
`DUPLICATE_WINDOW`, `DUPLICATE_MIN_TEXT_LENGTH`, `DUPLICATE_TIMEOUT`, `ANTISPAM_ALERT_ROLE_ID`,
`ANTISPAM_EXEMPT_ROLE_IDS`, `STAFF_ROLE_IDS`, `SHADOW_MODE`; alerts go to `LOG_CHANNEL_MOD` (or `LOG_CHANNEL_ID`). These variables
seed the `antispam` and `shared` settings groups on the first start; after that the database holds
them. Details and limits: [configuration.md](configuration.md).

## Required permissions

| Permission | For |
|---|---|
| Ban Members | honeypot ban and softban |
| Moderate Members | duplicate-spam timeout |
| Manage Messages | deleting duplicate copies, honeypot repeats and app messages in the honeypot |
| View Channel in the honeypot channel and every watched channel | receiving the messages |
| View Channel, Send Messages, Embed Links in the mod log channel | alerts |
| Mention Everyone, or a mentionable alert role | the alert ping; without either, Discord sends the alert without pinging |

Gateway intents: Guild Messages, Message Content (privileged), Guild Members (privileged, for the member
cache used by the staff check). Role hierarchy: Discord refuses to ban or time out anyone whose highest
role is at or above the bot's.

## Failure behaviour

- Messages are handled per author in arrival order, one at a time, with a one-minute budget for all of a
  message's Discord and database calls (from when its turn comes).
- A failed ban is recorded in the hit (`error`), logged at error level and shown in the alert; no case is
  opened. A softban whose unban fails leaves the member banned: the case records a ban, the hit and the
  alert say the unban failed, and it is logged at error level. The ban has to be lifted by hand; nothing
  is retried.
- A failed timeout or delete (late copies included) is logged at error level and, for a run, listed in
  the alert's *Errors* field. Nothing is retried.
- A failed case insert or `honeypot_hits` insert is logged at error level; the action and the alert still
  go ahead (the alert on its own, with no case). All failures of one message are logged together, once.
  Recording the post on the case, and later edits of it, are the `cases` service's
  ([cases.md](cases.md#failure-behaviour)).
- Alerts are queued for the mod log channel and posted in order (see
  [logging.md](logging.md#posting)). With no mod log channel configured, actions still happen and only the
  process log records them. A failed alert post is logged at error level.
- A burst of honeypot messages from one user gets one ban attempt, case, hit and alert: for ten minutes
  after acting (or trying to) on a user, their further honeypot messages get no new action, case, hit or
  alert. In live mode each is deleted, since a softban, a failed ban or an app's message would leave it
  up; one the ban already removed counts as deleted, and any other failed delete is logged at error
  level. In shadow mode they are only logged. The ten minutes run on the bot's clock and are lost on
  restart, like the detector's memory.
