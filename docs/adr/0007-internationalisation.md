# 0007. Internationalisation

- Status: Proposed
- Date: 2026-12-12
- Deciders: the maintainer

## Context

The maintainer (2026-12-12): "we should support i18n as well". kei-kun is self-hosted by any server
(repository `CLAUDE.md`, Generic by design), and many of those servers don't speak English. Today every
user-facing string is an English literal in Go, written to the Wording rule.

Where the text is today:

| Surface | Code | Who reads it |
|---|---|---|
| Interaction replies | `host/interactions.go` (`Error. Logged.`, `Expired.`), `status` (`Not staff.`), `mod` on `cases-core` (`Case %d: not found.`) | the member who ran the command, mostly ephemeral |
| `/status` embed | `status.Embed`, `rowText`: headings, state words, host counters; modules' `core.Health` field names and details | staff, ephemeral |
| Mod-log embeds | `modlog/embeds.go`: titles, field names, `Under 7 days old`, sizes (`%.1f MB`) | everyone who can read the log channel |
| Anti-spam alerts and reasons | `antispam.go`: alert titles (`Honeypot: banned`), fields, Discord audit-log reasons and case reasons | staff, the server's audit log, the cases table |
| Case embeds and mod commands | `cases/messages.go`, `mod/messages.go` on `cases-core`: named constants and typed format functions, titles built by concatenation (`Case %d: %s`) | log channel, replies |
| Slash commands | `core.Command.Create` (`Name`, `Description`, options, choices) | everyone in the guild, in Discord's command picker |
| Settings | labels, help, sections, choice labels, group titles, `core.FieldError` messages | the dashboard (D2) and the CLI |
| Dashboard | `web/` (`d1a-web`), the `webapi` error envelope (`d1a-server`) | staff in a browser |
| Operator logs, `kei-kun settings`, `kei-kun healthcheck`, docs | slog messages, `settingscli`, `docs/` | whoever runs the deployment |

Work in flight this ADR fixes the final shape of:

- **`settings-polish`** (under review): `core.FieldError` is `{Field, ID, Args}` built with
  `core.NewFieldError`; one English catalog, `internal/core/messages.go`, holds 21 generic rule IDs
  (`above_zero`, `between`, `above_zero_when`, the decode messages) as printf formats with positional
  `%s`. Arguments are typed: `core.Ref` (`KeyRef`, another setting; `ValueRef`, values of one),
  `core.Quoted` (input text), `time.Duration`, numbers, and `string` only for `MsgText`. `Error()` is
  the English CLI and log form with keys; `settings.FormMessage(fields, err)` the dashboard's with
  labels; `Render(catalog, ref)` takes another catalog. Labels, help, sections and choice labels are
  still English strings. It adopts named arguments before merging (§3).
- **`d1a-server`** (under review): the `webapi` error envelope; it adopts §6's shape now.
- **`cases-core`** (under review): member-facing strings already sit in one file per package.

Facts this relies on:

- **Discord** (disgo v0.20.0): every interaction except a ping carries the user's client locale
  (`Interaction.Locale()`). Outside an interaction a bot can't learn a user's locale. Commands, options
  and choices take `NameLocalizations` and `DescriptionLocalizations` over Discord's 32 locale codes
  (`en-US`, `en-GB`, `es-ES`, `es-419`, `pt-BR`, `zh-CN`, `zh-TW`, `sv-SE`, `no`, `de`, `fr`, …);
  interaction data always carries the default (English) names. Timestamp markup (`<t:…:R>`) and an
  embed's `timestamp` are rendered by each viewer's client in their own language and time zone.
- **Limits** a translation can overflow: embed title and field name 256, field value 1024, footer
  2048, embed total 6000, message 2000, choice name and description 100, audit-log reason 512.
- **`golang.org/x/text` v0.44.0** is already a dependency (`unicode/norm` in anti-spam). Its tables
  are **CLDR 32**: plural rules (`feature/plural`), language tags, number formatting (`number`,
  `message.Printer`). It has no list, unit, duration or date formatting and no ICU MessageFormat.
  CLDR 38 and later give French, Spanish, Portuguese and Italian a `many` plural category (large
  round numbers); CLDR 32 doesn't, so `x/text` never selects it.
- The dashboard is React + TypeScript built by Vite (ADR 0006); its server is the bot's binary.
- The code standard: no globals, no `init`, constructor injection, consumer-side interfaces; `core`
  holds the contract and no other logic.

Out of scope: translating the docs, user content (tags, auto responses, reasons a moderator types),
and choosing the first real locale.

## Options

**A. What is translated.**
1. *What members and staff read in Discord or the dashboard; English for operators* (logs, CLI,
   docs).
2. *Everything, operator surfaces included*: logs lose grep-ability and the CLI its stable output for
   scripts, for readers who run a server and read English docs anyway.
3. *Member-facing replies only*: staff on a non-English server keep English logs and an English
   dashboard, where they spend most time.

**B. Server locale.** (1) *A setting, `shared.locale`*, default `en`. (2) *Discord's guild preferred
locale*: only Community servers can change it, so most report `en-US`. (3) *An environment variable*:
a restart to change, outside the dashboard (ADR 0004).

**C. Who sees which locale in Discord.** (1) *Visibility decides*: what only the invoking member sees
follows the interaction's locale; what others see uses the server locale. (2) *Server locale
everywhere*: ignores what Discord tells us about the reader. (3) *Remember each member's last
interaction locale*: stores data about members, stale by the time it's used.

**D. Who renders server-originated text for the dashboard** (field errors, labels, help, statuses).
1. *The server, in the viewer's locale*: the API takes the locale and returns rendered text plus a
   stable code. One renderer (Go) for every server message; the web ships only its own UI catalogs.
2. *The browser, from IDs and typed arguments*: the web bundle carries every Go namespace, the wire
   carries typed arguments, settings references are resolved in the SPA, and two ICU implementations
   must render identically (a parity test, CLDR versions that differ).

**E. Message format.** (1) *ICU MessageFormat 1*: what JS libraries and translation platforms speak;
`plural` and `select` keep grammar inside one message. (2) *printf formats* (`x/text/message`,
today's `settings-polish` catalog): positional, no `select`, plurals declared in Go code. (3)
*Unicode MessageFormat 2*: the successor; young implementations.

**F. Go library.**
1. *`golang.org/x/text/message` + `catalog`*: printf-style messages, selects built in Go code, an
   experimental extraction tool (`gotext`) with its own JSON; no ICU, so the web's UI catalogs would
   be a second format for translators.
2. *`nicksnyder/go-i18n` v2* (v2.7.0): mature; `text/template` placeholders (`{{.Count}}`), plurals
   as per-form keys, no `select`; not ICU.
3. *`kaptinlin/messageformat-go/mf1`* (v0.8.7, first release 2026-06): a full ICU MessageFormat 1
   port. Pre-1.0 and six months old; brings `agentable/go-intl` and `cockroachdb/apd` with their own
   CLDR data beside `x/text`'s, so plural and number behaviour would follow two data sets; renders a
   missing argument as empty unless configured; its surface (number and date skeletons, styles) is
   far beyond what we use, all of it ours to audit. Its MF2 sibling `messageformat-go` is the same
   project.
4. *`gotnospirit/messageformat`*: ICU MessageFormat 1, unmaintained for years.
5. *A small in-house renderer over an ICU MessageFormat 1 subset*, with `x/text` for plural rules and
   numbers: a few hundred lines we own, one CLDR data set, exactly the rules §4 states.

**G. React library.**
1. *FormatJS (`react-intl`)*: the reference ICU implementation in JS; explicit IDs; precompiled
   messages keep the parser out of the bundle. Measured (react-intl 12.2.3, esbuild, minified, React
   external): 15.0 KB gzipped with the parser, 7.8 KB with precompiled messages.
2. *Lingui*: smallest runtime, a subset of ICU; its macros need a compile-time transform (Babel or
   SWC) in the Vite pipeline, and its IDs are derived from the English text.
3. *react-i18next*: i18next's own format (`{{x}}`, `_one`/`_other` keys); ICU only through a plugin and
   `intl-messageformat` on top of i18next, larger than FormatJS alone.

**H. Catalog location.** (1) *Next to each package*: translators face files scattered over the tree.
(2) *One file per locale*: a merge-conflict magnet across parallel branches, ownership lost. (3) *One
directory, one file per namespace per locale*, each namespace owned by one package. (4) *One central
catalog in `core`*, as `settings-polish` starts: right for the generic rule messages every group
shares, wrong for module text (`core` would hold every feature's words).

**I. Do nothing.** Every non-English server reads an English bot; literals and concatenations keep
accreting and get harder to move.

## Decision

A1, B1, C1, D1, E1 (a subset), F5, G1, H3 with H4 for the shared rule messages. The maintainer's
answers of 2026-12-12 are folded in: `react-intl` approved, `shared.locale` defaults to `en`, slash
commands localise descriptions and choice names only. The details below are what the code is checked
against.

### 1. Surfaces

| Translated | Stays English |
|---|---|
| Interaction replies, modals, autocomplete choices, component labels | Operator log messages and attributes |
| Embeds: `/status`, mod-log posts, alerts, case embeds | `kei-kun settings` and `kei-kun healthcheck` output |
| Discord audit-log reasons and the reasons the bot writes into cases | Docs, ADRs, code comments |
| Slash command, option and choice *descriptions*, choice *names* | Command and option *names* |
| The dashboard: its own UI and every server message it shows | Setting keys, group names, module names, codes, IDs |
| Settings: group titles, labels, help, sections, choice labels, field errors | Value syntax (`1d12h`, lists, IDs), health details quoting a Go error |

- **User content is never translated**: tag and auto-response text, moderators' reasons, names,
  message content. It enters messages as arguments, escaped as today (`discordfmt`).
- **Stored text keeps its language**: a reason the bot writes into a case or Discord's audit log is
  rendered once, in the server locale at the time. Changing `shared.locale` doesn't rewrite history.
- **Health**: `/status`'s headings, state words and counters are messages; `core.Health` field names
  become `core.Msg` (the `i18n-bot` slice); a `Detail` quoting an error stays as the error reads.

### 2. Locales and selection

- **Tags**: BCP 47 (`en`, `de`, `pt-BR`). `en` is the source and always complete. `en-XA` is the
  pseudo-locale (§10), never offered.
- **The manifest** `locales/locales.json` lists the shipped locales with their endonyms (`{"tag":
  "de", "name": "Deutsch"}`). Shipping a locale is adding it there (the maintainer's call).
- **Server locale**: `shared.locale`, an `Enum` over the manifest, endonyms as choice labels (shown
  as they are in every locale), default `en`, read per use.
- **Discord, by visibility** (C1):
  - *only the invoking member sees it* (ephemeral replies and follow-ups, modals, autocomplete
    choices, the host's error replies, and a DM sent because of the recipient's own interaction): the
    interaction's locale;
  - *anyone else sees it* (non-ephemeral replies, channel posts, mod-log and alert posts, other DMs,
    audit-log and case reasons): the server locale. A bot can't learn a user's locale outside an
    interaction.
- **Matching** is a hand-written table in `internal/i18n` from each of Discord's 32 locale codes to a
  catalog tag (`en-US`, `en-GB` → `en`; `es-ES`, `es-419` → `es`; `pt-BR` → `pt-BR`; `no` → `nb`;
  `zh-CN` → `zh-Hans`; `zh-TW` → `zh-Hant`; `sv-SE` → `sv`; …), used when that tag is shipped. A tag
  that isn't (a browser's `de-AT`, or a table entry not shipped) falls back to its base language
  (`de-AT` → `de`) if shipped. No fuzzy matcher: the table is tested and reviewable.
- **Dashboard**: the SPA picks its locale from the viewer's choice in `localStorage`, else the first
  of `navigator.languages` that matches, else the server locale (from `GET /api/me`, with the
  manifest), else `en`. It sends that one tag as `Accept-Language` on every API call; the server
  matches it the same way and renders every server message in it (§6).
- **Fallback is per message and mixes languages on purpose**: the chosen locale, then the server
  locale, then English. A partly translated locale is usable from its first message; the rest shows
  in the next language of the chain.

### 3. Messages in Go

- **Packages.**
  - `internal/msgfmt` (leaf; imports `x/text` only): the ICU subset parser and renderer (§4), CLDR
    plurals and numbers. The one renderer, for English and every other locale.
  - `core` keeps the data types and calls `msgfmt` for the English forms (`Error()`, `Msg.English`):
    the one piece of logic `core` gains, so errors render without a catalog or state.
  - `internal/i18n` (shared layer; imports `core`, `msgfmt`, `locales`): loads the catalogs at start,
    holds the locale table, builds printers.
  - `locales` (repository root): the files and `//go:embed`.

```go
package core

// Msg is user-facing text: a message ID, its arguments
// and its English pattern. Built by generated accessors,
// or Literal.
type Msg struct {
	ID      MsgID  // "<namespace>.<key>"; "" for Literal
	Args    []Arg
	Pattern string // the English source pattern
}

// English renders Pattern in en: the CLI's, the logs'
// and every fallback's text.
func (m Msg) English() string

// Arg is one named argument. Value is a string (shown
// as it is: user content, a mention, Discord timestamp
// markup, an ID), an integer or float (a number, per
// locale), a time.Duration, a Ref, a Quoted, or a Msg
// (rendered in the same locale).
type Arg struct {
	Name  string
	Value any
}

func Literal(s string) Msg // the same text in every locale
```

- **`core.FieldError`** is `{Field, ID, Args []Arg}`: `settings-polish`'s shape with named arguments,
  which it adopts before merging. Its 21 IDs become `core.<id>` in `locales/en/core.json` with named
  placeholders (`must be between {low} and {high}`, `must be above 0 when {setting} is {values}`);
  its argument kinds carry over. `Error()` renders the English pattern with each `Ref` as its key or
  values.
- **`Render` becomes the printer's**: `(*i18n.Printer).FieldError(e, ref func(core.Ref) string)`,
  the same contract with a locale's catalog in place of `settings-polish`'s `catalog` function and the
  fallback chain in place of "English when missing". `settings.FormMessage` takes the printer and
  renders `Ref`s as labels and choice labels in the printer's locale. `ArgText`'s per-kind rules move
  into `msgfmt`, per locale (numbers with the locale's digits, durations and `Quoted` through
  `common`, §7).
- **Printers.**

```go
package i18n

func Load(fsys fs.FS) (*Catalog, error) // main; error exits 1

func (c *Catalog) Printer(tag language.Tag) *Printer // chain of §2
func (p *Printer) Text(m core.Msg) string
func (p *Printer) FieldError(e core.FieldError, ref func(core.Ref) string) string

// Locales picks the locale, so modules don't.
func NewLocales(c *Catalog, shared core.Source[core.Shared]) *Locales
func (l *Locales) ForInteraction(i discord.Interaction) *Printer
func (l *Locales) ForServer() *Printer                 // shared.locale, read per call
func (l *Locales) ForRequest(r *http.Request) *Printer // Accept-Language

// Descriptions maps each Discord locale whose catalog
// has the message itself, for command localisation.
func (c *Catalog) Descriptions(m core.Msg) map[discord.Locale]string
```

  Modules get `*Locales` through `New` and declare the interface they use.
- **Accessors.** `cmd/i18ngen` (run with `go run`, part of `make generate` and `generate-check`)
  writes `messages_gen.go` into each namespace's owner package: one function per message, its doc
  comment the English text, its parameters the placeholders, its body the `Msg` with the English
  pattern. Unexported in a feature namespace (no feature uses another's messages), exported in the
  shared `core` and `common`.

```go
// msgDupTitle: "Duplicate spam: {copies, plural, one {# copy} other {# copies}}"
func msgDupTitle(copies int) core.Msg
```

  Placeholder types come from the metadata (§5): `String` → `string`, `int` → `int`, `num` →
  `float64`, `Duration` → `time.Duration`, `Ref` → `core.Ref`, `Quoted` → `core.Quoted`, `Msg` →
  `core.Msg`. A missing message or a wrong argument doesn't compile.
- **Which messages get accessors**: every message code calls by name (replies, embeds, reasons,
  rule messages, `common`, `webapi`'s). **Settings messages don't**: the DSL derives their IDs from
  the group and key (§5) and `CheckSpec` checks each exists in English; a `settings` test over
  `main`'s spec list checks the reverse (no settings message without its field).
- **The CLI and logs** use the English forms (`Msg.English()`, `FieldError.Error()`) and never load a
  catalog.

### 4. Message format: an ICU MessageFormat 1 subset

Supported, the same rules in `msgfmt` and in FormatJS with `ignoreTag`:

- placeholders `{name}`; `{n, number}`;
- `{n, plural, =0 {…} one {…} other {…}}` with `#`; `other` required;
- `{x, select, a {…} other {…}}`; `other` required;
- **no tags**: `<` and `>` are literal text, so Discord markup (`<t:123:R>`, `<@1>`, `<#2>`,
  `<https://example.com>`) is plain text in a message. FormatJS gets `ignoreTag: true` at run time
  (`IntlProvider`) and at compile time (`formatjs compile --ignore-tag`); a test in each catches a
  message with `<…>` being parsed as a tag;
- **apostrophes** as ICU's default mode: `''` is one apostrophe; `'` starts quoted text only before
  `{` or `}` (and before `#` inside a plural), up to the next single `'`; any other `'` is literal, so
  `don't` needs no escaping.

Not supported until a message needs one (each an amendment): `selectordinal`, `offset`, number and
date skeletons and styles, tags, MessageFormat 2. Dates and times are never formatted inside a
message (§7).

**Grammar stays inside one message**: `Case %d: %s` with an action label becomes one message with a
`select` over the action. `Label: value` lines are fine; sentences built from parts are not.

**Plurals follow `x/text`** (CLDR 32) in Go and the browser's `Intl.PluralRules` (a newer CLDR) on
the web; for a few languages they differ. The checks (§9) follow `x/text`, and also accept `many` in
French, Spanish, Portuguese and Italian, which `x/text` never selects (it renders `other`) and the web
may.

### 5. Catalog files

```
locales/
  locales.json          manifest: shipped tags and endonyms
  embed.go              package locales: //go:embed */*.json locales.json
  en/                   the source, hand-edited
    common.json         owner internal/i18n: yes/no, units, duration parts, quotes
    core.json           owner internal/core: the generic rule messages
    webapi.json         owner internal/webapi: envelope codes
    host.json, status.json, antispam.json, modlog.json, settings.json, shared.json, …
    web-shell.json      owner web/src/app
  de/
    antispam.json       messages only
```

- **One translator-facing format: JSON with ARB-shaped metadata.** Each file is a JSON object of
  `"key": "ICU message"` pairs; the English file adds `"@key"` metadata and `"@@x-owner"`. It is
  shaped like ARB so ARB-aware tools read it, but it isn't strict ARB: keys contain dots, placeholder
  types are ours, and there are `x-` attributes.

```json
{
  "@@locale": "en",
  "@@x-owner": "internal/antispam",
  "dup_title": "Duplicate spam: {copies, plural, one {# copy} other {# copies}}",
  "@dup_title": {
    "description": "Alert embed title: one member posted the same message in several channels.",
    "placeholders": { "copies": { "type": "int" } },
    "x-max": 256,
    "example": { "copies": 3 }
  }
}
```

- **IDs**: `<namespace>.<key>`. The namespace is the file name (`[a-z0-9-]+`), usually the owning
  module's `Name()`; the key is one or more `[a-z][a-z0-9_]*` parts joined by dots. IDs name the slot,
  not the text.
- **Settings IDs** are derived by the DSL, under `settings.` in the group's namespace (a module's
  group is named after it; `shared` is owned by `internal/settings`): `<group>.settings.title`,
  `<group>.settings.section.<name>`, `<group>.settings.<key>.label`, `.help`,
  `<group>.settings.<key>.<value>` for a choice. `Opts.Label` and `Opts.Help` go; `Section` names a
  section key. The `settings.` prefix is what tells `i18ngen` these have no accessor. `Shadow` and
  `ExemptRoles` use `settings.settings.shadow.label` and the like, once.
- **Metadata** (English only): `description` required; `placeholders` declares each placeholder and
  its type; `x-max` the Discord or form limit of the slot; `x-discord: "description"` marks a command,
  option or choice description, `x-discord: "choice"` a choice name; `example` gives arguments for
  the limits check (§9), required on a message with both placeholders and `x-max`.
- **The web reads only `web-*` namespaces.** `i18ngen` turns them into FormatJS `simple` JSON
  (`web/src/i18n/gen/<tag>.json`, flat `"id": "message"`) and the build precompiles those with
  `formatjs compile --ast --ignore-tag`.

### 6. The dashboard

- **The server renders every server-originated message** in the viewer's locale: field errors,
  settings titles, labels, help, sections and choice labels, statuses, health rows, `webapi` errors.
  `ForRequest` reads `Accept-Language` (the SPA sends one tag; any other client gets its own header
  matched, or the server locale, or English). Responses are `Cache-Control: no-store` already (ADR
  0006 §11), so no `Vary` handling is needed.
- **The envelope** (`d1a-server` adopts it now):

```json
{"error": {"code": "validation", "message": "<localised>",
  "fields": [{"field": "dup_window", "code": "core.above_zero", "message": "<localised>"}]}}
```

  `code` is the stable code (ADR 0006's `conflict`, `validation`, `csrf`, …, whose message is
  `webapi.<code>`; for a field, the full message ID); `message` is rendered in the viewer's locale.
  `requestId` stays for internal errors. **No arguments on the wire**: the SPA shows `message` and
  branches on `code`; a client that wants English sends `Accept-Language: en`.
- **Settings descriptions** (D2's `GET /groups`) carry rendered `title`, `label`, `help`, `section`
  and choice labels beside the stable keys and values; a field error's `Ref`s are rendered as labels
  by the server (`FormMessage`).
- **The SPA's own text** (shell, sign-in outcomes, buttons, section UI) is in `web-*` namespaces,
  rendered by `react-intl`, the one new runtime dependency (approved), with `ignoreTag`.
  `@formatjs/cli` is a dev dependency. `i18ngen` writes `web/src/i18n/gen/messages.ts`: the
  `MessageId` union of the `web-*` IDs and each message's argument type, so `useT()` (a wrapper over
  `formatMessage`) is checked by `tsc`.
- **Data stays data**: timestamps in API responses are RFC 3339 and numbers are numbers; the SPA
  formats them with `Intl` (`FormattedDate`, `FormattedRelativeTime`, `FormattedNumber`) in its locale.
- **Changing the locale** in the SPA refetches (React Query keys include the locale).
- The Dockerfile's `web` stage gets `web/src/i18n/gen/` from the checkout (generated, committed); it
  doesn't read `locales/`.

### 7. Formatting numbers, durations, times

- **Times in Discord are Discord's**: `<t:…:R>`, `<t:…:f>`, embed `timestamp`, rendered by each
  reader's client in their language and time zone. The bot never writes a date as text in a Discord
  message; `discordfmt.Relative`/`Full` produce the markup, passed as `String` arguments.
- **Numbers**: `{n, number}` and plural `#` use the locale's digits and grouping (`x/text`). IDs, case
  numbers and versions are `String` arguments, never grouped (`Case 1042`).
- **Durations** (alert fields, `/status` ping, settings values in prose): `msgfmt` renders a
  `Duration` argument through `common` messages (`{n, plural, one {# day} other {# days}}`, a narrow
  `{n, number} d` for fields), the two largest units. The *input* syntax (`1d12h`, `FormatDuration`)
  is a value, not prose, and isn't localised.
- **Sizes** (`2.4 MB`): `common` messages over `{n, number}`.
- **`Quoted`**: `common.quoted` (`"{text}"` in English; `«{text}»` where a language wants it).

### 8. Slash commands

- Command and option **names are never localised**: they stay the router's paths and the data keys,
  and what docs and staff quote.
- **Descriptions** of commands and options and choice **names** are localised:
  `Catalog.Descriptions` builds each localisation map at registration from every Discord locale whose
  catalog (by the §2 table) has the message itself; others see English. Registration doesn't read
  `shared.locale`.

### 9. Checks

`make i18n-check`, Go only, part of `cmd/i18ngen`; in CI's lint job and the pre-commit hook when
`locales/`, an owner's code or generated files are staged:

- **English is the source**: every key has a `description`; every placeholder is declared and every
  declared one used; the owner exists; every message parses.
- **Other locales**: extra keys are errors; missing keys are coverage, reported per locale and
  namespace; every message parses; placeholders have the same names and kinds (plain, `number`,
  `plural`, `select`) as English; a `select` keeps English's cases; a `plural` has `other` and only
  categories `x/text` gives that locale (plus `many` for `fr`, `es`, `pt`, `it`, §4).
- **Markup parity**: the Discord markup in a translation (`<@…>`, `<#…>`, `<@&…>`, `@everyone`,
  `@here`, `<t:…>`, code spans, links) equals English's, so a translation can't add a ping or a link.
- **Limits**, on what can be known statically: argument-free messages, `x-discord` messages (also
  against Discord's rules) and messages with an `example`, rendered in every locale against `x-max`.
  Run-time truncation (`discordfmt.Truncate`, the embed-size checks) stays the real guard.
- **Unused messages**: `i18ngen` scans the owner's non-generated Go for each accessor's name, and the
  owner's TS for each `web-*` ID; one unreferenced is an error. Settings messages are covered by the
  `settings` test of §3.
- **Generated code current** (`generate-check`).
- **Parser**: `msgfmt` has a fuzz test (parse never panics; whatever parses renders and round-trips
  through its printer).

### 10. Pseudo-locale

- **`en-XA`** is built from English in memory, never shipped: letters accented (`Ŝĥåðöŵ ɱöðé`),
  each message wrapped in `⟦…⟧`, ICU syntax kept. Its `Printer` wraps every rendered argument in
  sentinels (`U+E000 … U+E001`).
- **Go tests** render each module's output (replies, embeds, posts, reasons, `/status`) in `en-XA` and
  fail on English left over: a run of three or more ASCII letters outside sentinel spans and outside
  the stays-English categories (Discord markup, keys, IDs, codes, value syntax) is a literal that
  bypassed the catalog.
- **Web**: Vitest renders the shell and each section in `en-XA` with the same check; layout is checked
  by hand in `en-XA` (a dev-only menu entry).

### 11. Wording and authoring

- **Tone and scope are separate.** The Wording rule (repository `CLAUDE.md`) governs every English
  text: replies, embeds, the dashboard, and operator logs and CLI output too. Translation covers only
  the surfaces in §1; logs, the CLI and docs are English only.
- `CLAUDE.md` gains, beside Wording: *User-facing text other than logs, CLI output and docs is a
  catalog message, never a literal in code.*
- **IDs are stable**: a rewording that keeps the meaning keeps the ID; a change of meaning takes a
  new ID, so translations fall back to English until redone.
- `docs/translating.md` (new): copy `locales/en/<ns>.json` to `locales/<tag>/<ns>.json`, translate
  the values, drop the metadata, run `make i18n-check` (no Node), send the change. Same register as
  English: terse, the language's own conventions for sentences and labels, the `description` as the
  guide to the slot.
- **The first release ships English only**; `en-XA` proves the machinery. A locale ships when a
  translator brings one.

### 12. Deferred, each to its own amendment

- the migration that resets `shared.locale` when a locale leaves the manifest;
- lazy per-locale chunks for the web catalogs (all `web-*` locales are in the bundle until then);
- `Intl.Collator` sorting of names in the dashboard;
- a `Time` argument with an `x-format` (relative, full, date) rendered per surface;
- length padding in `en-XA` (an expansion check beyond §9's limits);
- a translation platform (Weblate or Crowdin) and its workflow;
- right-to-left layout (`dir`, logical CSS properties);
- a parent-locale chain beyond §2's base-language step (`pt-BR` → `pt` per message).

## Consequences

- Every user-facing string goes through a catalog; code shows an accessor whose doc comment holds the
  English. Tests still compare English.
- New: `locales`, `internal/msgfmt`, `internal/i18n`, `cmd/i18ngen`, `core.Msg`/`Arg`/`Literal`,
  `shared.locale`, `react-intl` (7.8 KB gzipped precompiled) and `@formatjs/cli`. No new Go module.
- `core` gains one call into `msgfmt` (English rendering); `architecture.md` records it.
- Go is the only renderer of server text, so there is one CLDR data set (`x/text`'s) for it; the web
  renders only its own UI with the browser's `Intl`.
- The ICU subset parser is our code; its fuzz test and the format rules of §4 keep it honest.
- On acceptance: `architecture.md`, `configuration.md` (`shared.locale`), `development.md` (adding a
  message, `make i18n-check`), `code-standard.md`, `CLAUDE.md` (§11), `docs/translating.md`; ADR
  0004 (`core.FieldError`, the DSL's labels) and ADR 0006 (envelope, `Accept-Language`) get amendments
  pointing here.

### Branches (one or two commits each)

None blocks the dashboard track: `settings-polish` and `d1a-server` take §3's and §6's shapes now;
D1b–D1d need none of these; D2 renders through `FormMessage` and the printer whichever lands first.

1. **`i18n-msgfmt`**: `internal/msgfmt` (parser, renderer, `x/text` plurals and numbers, the rules of
   §4), `locales/` with the manifest and `common.json`, `internal/i18n` (loader, locale table,
   fallback, printers). *Done*: tests per construct, quoting, literal `<…>`, plural categories for
   `en`, `de`, `fr`, `pl`, `ar`, `ja`; the fuzz test; the locale table against all 32 Discord codes;
   CI green.
2. **`i18n-gen`**: `cmd/i18ngen` accessors and the reference scan, `make generate`/`generate-check`.
   *Done*: golden tests of generated code, a failing fixture for an unused and a missing message, CI
   green.
3. **`i18n-core-catalog`**: `core.Msg`, `Arg`, `Literal`; the 21 rule messages to
   `locales/en/core.json`; `FieldError.Error()` and `Printer.FieldError` on `msgfmt`;
   `settings-polish`'s reordering test against a test catalog. *Done*: CLI and settings tests
   unchanged in their English output, CI green.
4. **`i18n-check`**: `make i18n-check` with every check of §9, the hook's branch,
   `docs/translating.md`, the `CLAUDE.md` rule. *Done*: a failing fixture per check, CI green.
5. **`i18n-pseudo`**: `en-XA` and its sentinel printer, the leftover-English helper for module tests.
   *Done*: the helper's own tests, CI green.
6. **`i18n-settings`**: DSL-derived settings IDs and their English files, `CheckSpec` and the reverse
   test, `FormMessage` over a printer, `ForRequest`, the envelope rendered per locale. *Done*: settings
   and CLI English output unchanged, a `webapi` test rendering a field error in `en-XA`, CI green.
7. **`i18n-bot`**: `shared.locale`, `ForInteraction`/`ForServer`, `host`, `status`, `modlog`,
   `antispam`, `cases`, `mod` on the catalog; concatenated titles as `select` messages;
   `core.Health` field names as messages; command descriptions and choice names localised.
   *Done*: English output byte-identical except durations and sizes (`42ms` → `42 ms`, `1h0m0s` →
   `1 h`); `en-XA` leftover tests per module; an ephemeral reply following the interaction's locale
   and a log post the server's; `configuration.md`; CI green.
8. **`i18n-web`**, after `d1d-shell`: `react-intl` with `ignoreTag`, precompiled `web-*` catalogs,
   `useT()`, the locale menu and `Accept-Language` in the API client, the shell's strings in
   `web-shell.json`. *Done*: `en-XA` Vitest tests, a test that `<t:1:R>` stays literal, bundle size in
   the branch description, CI green.

1 comes first; 2–5 follow it in any order; 6 after 3; 7 after 2, 3 and 5; 8 after 2 and `d1d-shell`.

### Risks

- **Translations overflow Discord limits or add pings**: limits where they can be checked, markup
  parity, `logpost` pinging nobody unless a post asks, run-time truncation.
- **Literals creep back in**: `en-XA` leftover tests per module and section.
- **Plural differences between `x/text`'s CLDR 32 and the browser's**: only the web's own UI text is
  rendered by the browser; server text has one renderer.
- **A server message in the wrong language** if the SPA sends no `Accept-Language`: the server locale
  then applies, which is the intended fallback.
- **Stale translations after an English change**: a change of meaning is a new ID.
