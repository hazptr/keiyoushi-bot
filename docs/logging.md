# Event logging

Package `internal/modlog`. It keeps its own message cache in Postgres and
posts embeds to per-category log channels. Embed builders are in `embeds.go` (pure, unit-tested); event
handling is in `modlog.go`.

Only events from `GUILD_ID` are handled. Log posts never ping anyone (allowed mentions are empty).

Message events (create, edit, delete, bulk delete) are handled per channel in gateway order, one at a
time, so a message's edit or delete always finds what its create cached; member events per user. Its
`/status` row shows the estimated number of cached messages (Postgres's planner estimate, refreshed by
autovacuum; "not counted yet" on a fresh table) and is Down when the cache can't be read.

## Categories

| Category | Channel variable | Logged |
|---|---|---|
| Messages | `LOG_CHANNEL_MESSAGES` | edits, deletes, bulk deletes |
| Members | `LOG_CHANNEL_MEMBERS` | joins, leaves |
| Member updates | `LOG_CHANNEL_MEMBER_UPDATES` | nickname, role and server avatar changes |
| Mod | `LOG_CHANNEL_MOD` | bans, unbans, kicks, timeouts, timeout removals (and [anti-spam](antispam.md) alerts) |

An empty variable falls back to `LOG_CHANNEL_ID`; a category with neither is off. The variables seed
the `shared` group's `log_*` settings on the first start; after that the database holds them.

## Message cache

Discord sends no content with a delete event, and only the new content with an edit, so the bot stores
every message it sees in `message_cache`:

- Every new message in the guild is cached, bots' messages included, except in log channels and
  channels in `LOG_IGNORED_CHANNEL_IDS`, whose messages are never logged. Stored: IDs, author username,
  bot flag (bots and webhooks), content, attachment metadata (ID, name, URL, proxy URL, size, type),
  created and edited times.
- A forwarded message has no text or files of its own: its cached content and attachments are those of
  the message it forwards, what the channel showed. Embeds (link previews, bots' embeds) are not stored.
- An edit overwrites content, attachments, edited time and author username.
- A delete or bulk delete removes the rows it reads.
- At start and then every hour (the `purge` job), rows created more than `MESSAGE_CACHE_TTL` (default 7
  days, must be above 0) ago are deleted.

Only messages sent while the bot was running are in the cache. Attachment URLs are Discord CDN links and
expire after a while; the files themselves are not kept.

## Messages

Edits and deletes are not logged in a log channel or a channel in `LOG_IGNORED_CHANNEL_IDS`, nor for
messages by a bot (this one included) or a webhook; for deletes the author is known only when the
message is cached, so an uncached one is logged. Bulk deletes follow the same channel rules and list
every author.

**Edit** (yellow, `Message edited`): author, channel, jump link, *Before* and *After* (each a code block
up to 1024 characters), message ID in the footer. Skipped when the cached text equals the new text
(link previews unfurling, pins). When the message isn't cached, *Before* reads `(not cached)`, and the
update is logged only if Discord's edit time is within a minute of the event: pins and late link
previews resend a message with its old edit time.

**Delete** (red, `Message deleted`): author, channel, when it was sent, the text (up to about 3900
characters) and an *Attachments* field (name, link, size). If the message isn't cached: only the channel
and the send time (from the message ID), marked `not cached`.

**Bulk delete** (red, `Messages bulk deleted`): one post per bulk delete (Discord's purge, a ban with
message deletion), not one per message. It gives the number deleted and how many were cached, an
*Authors* field (mentions with counts, most first) and, when any were cached, a transcript file
`bulk-delete-<channel id>.txt`: one line per message, `[YYYY-MM-DD HH:MM:SS] username (id): text` in UTC
and oldest first, with indented `attachment: name url` lines. `internal/gwext` replaces disgo's
handler for this event, which would otherwise report each message as a separate delete.

## Members

**Join** (green, `Member joined`): user, avatar, account creation date. Accounts younger than 7 days turn
the embed orange with a *New account* field. Bots get a *Bot* field.

**Leave** (grey, `Member left`): user, avatar, and from the member cache, when they joined and their roles.
Kicks and bans also produce a leave.

## Member updates

Compared with the cached member before the update; nothing is logged if the member wasn't cached. One
embed (blue) per kind of change, sent together:

- `Nickname changed`: before and after (`(none)` for no nickname).
- `Roles changed`: *Added* and/or *Removed* role mentions.
- `Server avatar changed`: the new avatar as thumbnail, or *After* `(removed)`.

## Mod actions

Read from audit log entries (`GUILD_AUDIT_LOG_ENTRY_CREATE`), so they include who did it and why,
whether done through Discord or another bot:

| Audit entry | Logged as |
|---|---|
| Member ban add | `Member banned` (red) |
| Member ban remove | `Member unbanned` (green) |
| Member kick | `Member kicked` (orange) |
| Member update setting a timeout end later than the entry | `Member timed out` (orange), with *Until* |
| Member update clearing the timeout or setting it in the past | `Timeout removed` (green) |

Each shows the member (from the member cache, or fetched from Discord when a ban or kick has already
removed them from it, with 5 s for the fetch; only the ID if that fails), the moderator and the reason
(`(no reason)` if none).
Other audit entries are ignored. Entries for actions the bot took itself are skipped: the module that
acted posts its case and alert as one message ([architecture.md](architecture.md#cases-and-the-audit-log)). These
posts don't create cases yet.

## Shadow mode

Shadow mode does not apply to logging: it logs the same either way. Anti-spam's own bans and timeouts
appear only as its alert, since the bot's own audit entries are skipped.

## Posting

Posts go through `internal/logpost`, which every feature shares. A handler queues its post and moves on;
each log channel has its own sender, so a slow or rate-limited channel holds up neither the handlers nor
the other channels.

- Each channel's posts go out in the order they were queued. A feature may also queue an edit of a
  message it posted earlier (a case's post after a reason edit); it waits in the same queue, behind
  the posts queued before it, never shares a message, and builds its content when it is sent, so of
  several edits of one message the last sent shows the latest state. An edit of a message that has been
deleted is handed back to the feature (which forgets the message) and is not counted as a failure. Up to 1000 wait per channel; beyond that
  new posts are dropped, counted, and warned about in the process log (at most once a minute).
- Consecutive posts that are embeds only are combined: up to 10 embeds and 6000 characters of embed
  text per message (Discord's limits). Under load several log entries therefore share one message. A
  post with content, a file or a ping, and one with more than 10 embeds, goes out on its own (split
  into messages of 10 embeds).
- Each message has 30 seconds, including any wait for Discord's rate limit.
- At shutdown the bot first lets the modules finish (up to 10 s), then sends what is still queued (up
  to 5 s); what is left after that is discarded and the number logged. While it drains, a channel's
  sender still takes the follow-ups its own posts queue (a case post's catch-up edit), within the same
  5 s.
- A post offered by a handler whose context was cancelled (the bot shutting down) is dropped; one whose
  handler only ran out of time is still sent, so an action that timed out still gets its alert.
- A failure or panic while sending (including in a post's callback) is logged with the channel and
  counted; the sender goes on with the next post.
- Its `/status` row (`logpost`) shows the posts queued and dropped and the messages sent and failed (a
  post can need several messages, and coalesced posts share one; an edit counts as one of each). It is Degraded, with the reason,
  while posts are being dropped, and after a failed message until the next one goes out.

## Configuration

`LOG_CHANNEL_ID`, `LOG_CHANNEL_MESSAGES`, `LOG_CHANNEL_MEMBERS`, `LOG_CHANNEL_MEMBER_UPDATES`,
`LOG_CHANNEL_MOD`, `LOG_IGNORED_CHANNEL_IDS`, `MESSAGE_CACHE_TTL`: seeds of the `shared` and `modlog`
settings groups, read on the first start only. See [configuration.md](configuration.md).

## Required permissions and intents

| Needed | For |
|---|---|
| View Channel in watched channels | receiving messages for the cache |
| View Channel, Send Messages, Embed Links, Attach Files in log channels | posts and bulk-delete transcripts |
| View Audit Log | mod action entries |
| Message Content intent (privileged) | message text in the cache |
| Server Members intent (privileged) | joins, leaves, member updates, and the member cache they diff against |
| Guild Moderation intent | audit log entries |

## Failure behaviour

- Each event has a 30-second budget from when its turn comes. Events of one channel (messages) or one
  user (members) are handled in order; different channels and users are handled concurrently.
- A cache read failure is logged at error level and the event is logged as if the message weren't cached.
  A cache write failure is logged; the log post still goes out.
- A failed member fetch for a mod action is logged at error level; the post still goes out.
- A failed post is logged at error level (with the channel) and not retried. All failures of one event
  are logged together, once.
- A failed purge is logged, except during shutdown; the next run tries again.
