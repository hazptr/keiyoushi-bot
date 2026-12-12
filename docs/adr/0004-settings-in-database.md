# 0004. Settings in the database

- Status: Accepted (2026-12-12)
- Date: 2026-12-12
- Deciders: the maintainer

## Context

Slice D0 moves guild settings out of the environment so the dashboard (D1 web foundation, D2 settings
page) can read and change them while the bot runs. What exists:

- `cmd/kei-kun/config.go` reads everything from env once: bootstrap values, then three settings
  groups, `core.Shared` (staff roles, log channels), `antispam.Settings`, `modlog.Settings`. Each group
  validates itself; messages name env variables "until D0".
- Modules take `core.Source[T]` and call `Current()` per use; `main` passes `core.Fixed`. ADR 0003
  promised "D0: `main` passes live sources instead of `Fixed`; modules don't change", and left to this
  ADR `Live[T]`, the registry, and the change signal (Known future contract changes).
- Built from settings today: anti-spam's duplicate `Detector`, rebuilt when `DupConfig` differs from
  the last one (compared per message); modlog's purge reads `CacheTTL` per run. Job intervals are
  constants.
- Shadow mode is one env value read into `antispam.Settings.Shadow`; the maintainer decided it becomes
  per module in D0.
- `00001_settings.sql` (owner `settings`, a planned package) creates an unused `guild_config` table.
  Nothing is deployed yet.
- One process; the dashboard will be served by the same binary.

Out of scope: web code, Discord-side checks of a value (does the channel exist, can the bot post
there; D2's form warnings), and settings of modules not yet written.

## Options

**A. Storage.**
1. *Typed columns per module*: the database checks types; every new setting is a migration, and the
   dashboard needs a generic layer anyway.
2. *One JSONB document per group*: one table, generic read/write, one version per group for
   concurrency; Go decodes and validates.
3. *Key/value rows* (today's `guild_config`): no unit to validate or version cross-field rules
   (softban + delete span).

**B. Describing fields.**
1. *Struct tags + reflection*: terse; run-time errors, labels in tags, Go names leak into storage.
2. *An explicit field list per group* with typed accessors (`func(*T) *time.Duration`): one list
   drives encode, decode and the form; keys independent of Go names; no reflection outside a check.
3. *A codec per module*: the same logic written once per module.

**C. Change signal** (ADR 0003's open item).
1. *Compare per use*, as `detector` does today: no contract change.
2. *Subscribe* (`Source.Changed()`): every `Source` implements it, for consumers that don't exist yet.

**D. Bootstrap.**
1. *Env overrides DB*: two sources of truth; a dashboard edit is undone by `.env`.
2. *Seed from env once per group, then the DB wins.*
3. *DB only*: nothing can set the honeypot channel until D2.

**E. Cross-process changes.**
1. *In-process only*: the dashboard (same binary) installs the value after commit.
2. *`LISTEN/NOTIFY`* or *polling*: connection, reconnect and resync logic for a second live writer
   that doesn't exist.

**F. Shadow mode.**
1. *A field in each acting module's group*, as 0003 says.
2. *One `modes` group*: a module's behaviour then depends on two groups.
3. *Host-enforced*: the host can't tell which calls act; the module branches anyway.

**Do nothing:** the dashboard can only show settings; every change is an `.env` edit and a restart.

## Decision

A2, B2, C1, D2, E1, F1. The dashboard is the main editor; an admin CLI (a subcommand of the binary)
uses the same mechanism.

### 1. What a setting is

A setting is **one fixed-shape value per guild**: a channel, a role list, a toggle, a limit. Records
staff add and remove (role rewards, tags, auto responses, stickies) are feature data, with their own
tables and dashboard pages, never settings.

### 2. Packages

- `core` keeps `Settings`, `Source`, `Fixed` (now "for tests") and gains `FieldError`. No logic.
- New shared package **`internal/settings`**: the field DSL, codec, `Live[T]`, the registry and store
  (owner of the settings tables). Imports `core`, `db`; never a feature (`features-independent`).
- Each feature declares its group's `Spec` next to its `Settings`. `core.Shared`'s spec lives in
  `settings`.
- `cmd/kei-kun` registers every spec and owns env seeding. The web package (D1) imports `settings` and
  `core` only, and declares its own interface over `*settings.Group`.

### 3. Storage

`00001_settings.sql` (owner `settings`) is edited in place (nothing deployed; dev databases are
recreated: `docker compose down -v`):

```sql
CREATE TABLE guild_settings (
    guild_id   BIGINT      NOT NULL,
    grp        TEXT        NOT NULL CHECK (grp ~ '^[a-z0-9-]+$'),
    value      JSONB       NOT NULL CHECK (jsonb_typeof(value) = 'object'),
    version    BIGINT      NOT NULL CHECK (version >= 1),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by BIGINT,                 -- NULL: seed or CLI
    PRIMARY KEY (guild_id, grp)
);

CREATE TABLE guild_settings_audit (
    guild_id  BIGINT      NOT NULL,
    grp       TEXT        NOT NULL,
    version   BIGINT      NOT NULL,   -- version 1 is the seed
    value     JSONB       NOT NULL,   -- the document written
    actor_id  BIGINT,                 -- staff user; NULL: seed, CLI
    via       TEXT        NOT NULL CHECK (via IN ('seed', 'cli', 'dashboard')),
    at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (guild_id, grp, version),
    FOREIGN KEY (guild_id, grp) REFERENCES guild_settings (guild_id, grp)
);
```

- Keyed by guild: another `GUILD_ID` on the same database seeds fresh. A change's old value is the
  previous version's audit row.
- **Document**: keys `[a-z0-9_]`; IDs as decimal strings, durations as Go strings (`"30s"`), enums
  and strings as strings, lists as arrays; an unset ID is `null`.
- **Decoding** starts from the defaults and overlays stored keys: an absent key takes its default
  (adding a field needs nothing). Unknown keys are logged and ignored.
- **Writes patch the stored document** (only the patch's keys change), so unknown keys survive.
- **Shape changes are goose migrations** on the JSONB (owner `settings`, under the existing migration
  lock): a rename, retype or removal rewrites `value`. **Tightening a `Validate`** ships with a data
  migration that brings stored values inside the new rule, so no start fails on it. A schema-version
  column can come later if migrations stop being enough.
- **One transaction per write**: lock the row (`FOR UPDATE`), check the base version, patch, decode,
  validate, update to `version + 1`, insert the audit row.
- **Optimistic concurrency per group**: a stale base version is `ErrConflict`; the dashboard shows the
  current value and who set it.

### 4. The field DSL

```go
package settings

// Spec describes one settings group.
type Spec[T core.Settings] struct {
	Name    string // group key, [a-z0-9-]
	Module  string // owner's Name(); "core" for shared
	Title   string
	Default func() T // must validate
	Fields  []Field[T]
}

// Field is one setting of T. Built by the
// constructors below; its methods are unexported.
type Field[T any] interface{ Info() FieldInfo }

type Opts struct {
	Label, Help string
	Section     string // form heading within the group
	// Optional: the field may be unset (ID null,
	// list empty, string ""), meaning off. A
	// non-Optional ID or list must be set: unset is
	// a FieldError from decode, before Validate.
	Optional bool
	// MaxLen bounds String (runes), enforced on decode.
	MaxLen int
	ChannelTypes []discord.ChannelType // picker filter
}

func Bool[T any](key string, f func(*T) *bool, o Opts) Field[T]
func Int[T any](key string, f func(*T) *int, o Opts) Field[T]
func Duration[T any](key string, f func(*T) *time.Duration, o Opts) Field[T]
func String[T any](key string, f func(*T) *string, o Opts) Field[T]
func Enum[T any, E ~string](key string, f func(*T) *E, values []E, o Opts) Field[T]
func Channel[T any](key string, f func(*T) *snowflake.ID, o Opts) Field[T]
func Channels[T any](key string, f func(*T) *[]snowflake.ID, o Opts) Field[T]
func Role[T any](key string, f func(*T) *snowflake.ID, o Opts) Field[T]
func Roles[T any](key string, f func(*T) *[]snowflake.ID, o Opts) Field[T]

// Shadow is the module's shadow-mode toggle: key
// "shadow", fixed label and help, FieldInfo.Shadow.
func Shadow[T any](f func(*T) *bool) Field[T]

type FieldInfo struct {
	Key, Label, Help, Section string
	Kind         Kind // bool int duration string enum
	                  // channel channels role roles
	Enum         []string
	Optional     bool
	MaxLen       int
	ChannelTypes []discord.ChannelType
	Shadow       bool
}

// ParseText turns a text value (CLI argument, form
// input) into a document value by kind: IDs decimal,
// lists comma- or space-separated, durations Go
// syntax, bools strconv.ParseBool, "" = unset
// (Optional only).
func ParseText(f FieldInfo, s string) (json.RawMessage, error)

// CheckSpec: keys valid and unique, default
// validates, every leaf of T reached by one field
// (reflection, here only), at most one Shadow, and
// its default true.
func CheckSpec[T core.Settings](s Spec[T]) error
```

- Kinds are additive: a new kind is a new constructor, nothing else changes.
- Bounds are `Validate`'s alone; the form learns them from `Check`.
- `Validate` errors are field-keyed:

```go
package core

// FieldError is a Validate error about one setting by
// key; a cross-field rule names the field to change.
type FieldError struct{ Field, Msg string }
```

Any other error, or a `FieldError` naming an unknown key, is shown as a group-level error.

### 5. Live values

```go
// Live is a group's current value; *Live[T]
// implements core.Source[T]. Current returns an
// immutable snapshot (decoded fresh per change;
// slices are read-only).
type Live[T core.Settings] struct{ /* atomic.Pointer */ }

func (l *Live[T]) Current() T
```

- Only the registry installs values, after decode, `Validate` and commit.
- **Ordering**: each group has a mutex held around the write transaction and the install, so in this
  process the install order is the commit order. Simpler than a version guard, and writes are rare.
- **No stale `Live`**: a `Set` always ends by installing what the locked row holds, the new value on
  success and the row's current value on `ErrConflict`. Installing sets the group's snapshot and,
  if the module runs, its `Live`; a module down since start (§7) gets the value at the next restart.
  `Snapshot` and `Check` read the installed state. D2 builds on this.
- **Change signal: compare per use**. A module keeps what it derived from and compares on use (the
  `Detector`, rebuilt with an empty history). A setting-derived job interval goes through `Every`'s
  `interval()`, read before each wait, so it applies after the wait in progress. `core.Source` doesn't
  change; a consumer that needs a change at once brings `Changed()` in its own ADR.

### 6. Registry

One mechanism for every editor: `Load` reads the stored row raw, `Write` patches it. The dashboard's
`Set` wraps them with the install (§5); the CLI calls them directly.

```go
func NewRegistry(pool *pgxpool.Pool, guild snowflake.ID,
	log *slog.Logger) *Registry

// Describe adds a spec without touching the database.
func Describe[T core.Settings](r *Registry, s Spec[T]) (*Group, error)

// Register describes the spec, loads the group, seeds
// a missing row from seed() (nil: the defaults) with
// its audit row. If the stored document doesn't
// decode or validate, live is nil and problems says
// why; the group stays editable. err is for the
// database or a bad spec only. The bot's path.
func Register[T core.Settings](ctx context.Context,
	r *Registry, s Spec[T], seed func() (T, error),
) (live *Live[T], problems []core.FieldError, err error)

// Unavailable stands in for a module whose settings
// are invalid: same Name, a Reporter that is Down
// with the problems as its detail.
func Unavailable(module string,
	problems []core.FieldError) core.Module

func (r *Registry) Groups() []*Group // registration order
func (r *Registry) Group(name string) (*Group, bool)

// Group is a type-erased group.
func (g *Group) Name() string
func (g *Group) Module() string
func (g *Group) Title() string
func (g *Group) Fields() []FieldInfo

// Load reads the row, never seeding: the raw document
// (unknown keys too) and its decode and Validate
// problems; a missing row gives the defaults with
// Exists false.
func (g *Group) Load(ctx context.Context) (Doc, error)
// Write patches the stored document's keys, decodes,
// validates and commits with an audit row; never
// seeds (ErrNotSeeded); installs nothing.
func (g *Group) Write(ctx context.Context, a Actor,
	p Patch) (Doc, error)

// Registered groups (bot, dashboard):
// Snapshot is the installed document, valid or not.
func (g *Group) Snapshot() Doc
// Check patches the snapshot, decodes, validates;
// writes nothing.
func (g *Group) Check(p Patch) []core.FieldError
// Set is Write, then the install of §5.
func (g *Group) Set(ctx context.Context, a Actor,
	p Patch) (Doc, error)

type Doc struct {
	Exists    bool
	Version   int64
	Values    map[string]json.RawMessage
	UpdatedAt time.Time
	UpdatedBy snowflake.ID      // 0: seed or CLI
	Problems  []core.FieldError // Field "": group-level
	// Restart: the module is down since start; a
	// fixed value applies on restart.
	Restart bool
}

type Patch struct {
	BaseVersion int64
	Values      map[string]json.RawMessage // changed keys
}

type Actor struct {
	UserID snowflake.ID // staff member; 0 for CLI
	Via    string       // "dashboard", "cli"
}

var (
	ErrConflict   = errors.New("settings changed since read")
	ErrNotSeeded  = errors.New("settings not seeded; start the bot once")
	ErrUnknownKey = errors.New("unknown setting")
)

type ValidationError struct{ Fields []core.FieldError }
```

Who may write on the dashboard is its decision; the registry records the actor it is given. History
waits for D2.

### 7. Bootstrap, env, invalid groups

- **Env keeps** `DISCORD_TOKEN`, `GUILD_ID`, `DATABASE_URL`/`PGPASSWORD`, `LOG_LEVEL`, `LOG_FORMAT`,
  `HEALTH_FILE` and later secrets. Bad bootstrap values still exit 1 before any connection.
- **Seeding is `cmd/kei-kun`'s**: a hand-written seed function per existing group (today's env
  parsing, `LOG_CHANNEL_ID` fallback resolved) and a key → variable map. A group with no row is seeded
  from it (`via = 'seed'`); with no variables set, that is the defaults. An env value that fails to
  seed is an exit-1 error, as today. Groups added later have no seed function: defaults, shadow on, so
  an old `SHADOW_MODE=false` can't start them live.
- **Then the DB wins.** A mapped variable whose value differs from the stored one gets a warning at
  start naming both fixes: `HONEYPOT_CHANNEL_ID differs from the stored value and is ignored; change
  it on the dashboard's Anti-spam page or with: kei-kun settings set antispam honeypot_channel …`. An
  unparsable one is warned as ignored, not fatal.
- **An invalid stored group doesn't stop the start.** Its module is not built: `main` registers
  `settings.Unavailable(name, problems)` in its place (Down, with the problems in its health detail,
  so `/status` shows it and the container probe reports unhealthy), logs one error naming group and
  fields, and leaves it out of the chain. Every other module and the dashboard run; the dashboard
  shows the raw document with per-field problems and saves a fix, which applies at the next restart.
- **Invalid `shared`**: every module that takes `Source[core.Shared]` (today `modlog`, `antispam`)
  stays down the same way; `logpost`, `status`, `healthcheck` and the dashboard start. The dashboard's
  staff check doesn't depend on `shared` (owner and Administrators always get in; decision 2), so it
  can always be fixed.

### Admin CLI

A subcommand of the binary, run on the host in the running container (exec form works on distroless;
the binary is `/kei-kun`, and the container's env gives it `DATABASE_URL` and `GUILD_ID`):

```sh
docker compose exec kei-kun /kei-kun settings show [group]
docker compose exec kei-kun /kei-kun settings set <group> <key> <value> [<key> <value>…]
```

- Built with `Describe` from `main`'s spec list; never seeds.
- `show`: `Load`; values, version, last change, problems; a missing row prints the defaults marked
  `not seeded`.
- `set`: `ParseText` per value (one argument each: `"1,2"` for a list, `""` to unset), then `Write`
  over the version its own `Load` just read: the patched document is decoded and validated,
  and audited `via = 'cli'`. Invalid values are refused, listed by key.
- **Applies on restart** (`docker compose restart kei-kun`): the CLI is another process and the bot
  doesn't watch the table. A dashboard save of that group in the meantime conflicts and installs the
  CLI's value (§5).

**Tests**: modules keep `core.Fixed`. `settings` has unit tests (codec per kind, defaults overlay,
unknown keys, `ParseText`, `CheckSpec`, concurrent `Current` under `-race`) and `testdb` tests (seed
once, DB wins, conflict and install, audit rows, unknown keys kept, guild scoping, an invalid row
registers with problems and is fixed by `Set`, `Load`/`Write` never seed).

### 8. One process (E1)

The dashboard's writes install in-process (§5). Two bot processes on one guild are already unsupported.
CLI writes apply on restart. A second live writer would add `NOTIFY` after commit inside `settings`
(payload: group; the listener reloads it).

### 9. Per-module shadow mode (F1)

Each acting module's spec has `settings.Shadow(…)`, default `true` (`CheckSpec`). The module reads it
from its own snapshot; the host never does. The dashboard lists modes from `FieldInfo.Shadow`;
anti-spam's health row keeps reporting its mode. Observers (`modlog`) have none.

### 10. Settings for a new module

1. `Settings` struct in the package, `Validate` returning `core.FieldError`s by key.
2. `DefaultSettings()`: safe values, shadow on.
3. `SettingsSpec()`: one field per leaf; `settings.Shadow` if it acts on members or messages.
4. A test: `settings.CheckSpec(SettingsSpec())`.
5. `New` takes `core.Source[Settings]`; read `Current()` once per use.
6. Rebuild derived state by comparing what it came from, never at construction.
7. Tests pass `core.Fixed(...)`.
8. `main`: `settings.Register(ctx, reg, mod.SettingsSpec(), nil)` (no env seed); a nil live value
   registers `settings.Unavailable` instead of the module.
9. Add the spec to `main`'s list (the CLI reuses it); the dashboard page needs no further code.
10. Document the keys in `docs/<feature>.md`; records staff manage get their own table instead (§1).

## Consequences

### Impact on existing code

| Package | Change |
|---|---|
| `core` | `FieldError`; `Fixed`'s comment. `Source` unchanged. |
| `antispam`, `modlog` | `SettingsSpec`, `DefaultSettings`; `Validate` keyed by setting. Reads unchanged. |
| `logpost`, `status`, `healthcheck`, `cases` | None. |
| `cmd/kei-kun` | `config.go` split into bootstrap and seeds; registry in `main`; `Unavailable` for invalid groups; `settings` subcommand. |
| docs | `configuration.md`, `architecture.md`, `.env.example`, `antispam.md`, `development.md` (the recipe). |

### Branches (one or two commits each, behaviour-preserving)

1. **`d0-settings`**: the DSL, codec, `CheckSpec`, `Live`, `core.FieldError`, plus the
   specs and defaults of `shared`, `antispam`, `modlog` as its acceptance test (`Validate` messages
   keyed by setting are the only changed expectations).
2. **`d0-store`**: `00001` edited in place (recreate dev volumes), the store, `Registry`, `Register`,
   `Describe`, `Load`, `Write`, `Set`, `Unavailable`. `testdb` tests; the owner test covers the tables.
3. **`d0-wiring`**: config split, seeds, the variable map, differing-value warnings, docs. An
   equivalence test: for each env set of today's config tests, seeding a fresh schema gives `Current()`
   equal to the old `LoadConfig` result. Intended difference: env changes after the first start are
   ignored (warned).
4. **`d0-cli`**: `kei-kun settings show|set`, tested against `testdb`. May land after D2, before the
   first deployment.

### Risks

- **Settings drift out of sight of `.env`**: the dashboard, `settings show`, the audit table, the differing-value
  warning.
- **A bad stored group takes its module down** (or both modules, for `shared`): visible in `/status`,
  the probe and the error log; fixed on the dashboard or with the CLI. Tightened rules ship with data
  migrations so an upgrade doesn't cause it.
- **Snapshot aliasing**: values decoded fresh per change; read-only rule documented; `-race` tests.
- **A mutex held across a transaction**: bounded by the caller's context; saves are rare.

### Proposed decisions (approved with this ADR)

1. Nothing is deployed: `00001` is edited in place.
2. Env seeding is dropped after D2. D1 lets the guild owner and Administrators into the dashboard
   regardless of staff roles, so a fresh install is never locked out.
3. The dashboard is the main editor; an admin CLI ships as a subcommand of the binary
   (`kei-kun settings show|set`), changes applying on restart.
4. Conflicts are per group.
5. One `shared` group (staff roles, log channels), with sections.

## Amendments

- 2026-12-12, `d0-settings` review: **ID and list kinds are always nullable** (an unset ID is
  `null`, an unset list empty); a module that needs one set says so in `Validate`. `Opts.Optional`
  applies to `String` only (`""` allowed; otherwise a blank string is a decode error) and is refused
  on bool, int, duration and enum. **Enum choices carry labels**: `Enum` takes `[]settings.Choice`
  (`Value`, `Label`) and `FieldInfo.Choices` replaces `FieldInfo.Enum`, so the form shows labels.
  Strings refuse control characters other than newline and tab (JSONB can't store NUL); IDs are at
  most `math.MaxInt64` (the column type).
- 2026-12-12, `d0-store`: **Reset is its own patch operation**: `Patch.Reset` lists keys to remove
  from the document, so they take (and follow) their defaults; `null` in `Patch.Values` keeps
  meaning "clear" for IDs and lists (a list decodes `null` as empty). A key no field knows may be
  reset when the document holds it, which removes it for good. **Problems come in one round**: a
  stored or patched document's decode problems and `Validate`'s on the fields that decoded are
  reported together (`Validate` sees the defaults for fields that didn't decode, and its problems
  about those keys are dropped). Caveat: a cross-field rule can still report field B because of
  A's default while A failed to decode; fixing A may clear it. **Writes store canonical values**:
  each known key the document holds is stored as its decoded value encoded again (`"60m"` becomes
  `"1h0m0s"`, text as it decodes), unknown keys as they are; a patch that leaves the document
  unchanged writes no version and no audit row. **Seeds are checked like writes**: the seed is
  encoded, decoded and validated, so a value only the decoder refuses (too long, blank, not a
  choice) fails the start instead of being stored. **Shape migrations rewrite the latest audit
  row too**: a migration that rewrites `guild_settings.value` also rewrites the `value` of that
  group's latest `guild_settings_audit` row the same way, so `History` shows the next change's
  `Before` in the new shape (older audit rows keep the shape they were written in). The update
  also checks the base version (`AND version = base`) besides the row lock.
  **`Register` returns a report** instead of bare problems: `(live, Registered, err)`, where
  `Registered` holds `Problems`, `Seeded`, `Differs` (keys whose seed value differs from the stored
  one, for `d0-wiring`'s warnings; the caller keeps the keys its environment set) and `SeedErr` (a
  failing seed when the row exists already, not fatal); a process whose seed lost a race to
  another's gets `Differs` too. **`Group.History`** reads the audit table,
  newest first, each version with the document it replaced. A `Set` waiting for the group's mutex
  gives up when its context ends.
- 2026-12-12, `d0-wiring`: **Problems are named `group.key`** in `main` before they reach
  `settings.Unavailable` (`shared.staff_roles`; a group-level one is the group's name), since keys
  repeat across groups and a module down for `shared` and its own group lists both. **Seeds check
  their own values**: a seed function reports what doesn't parse (by variable) and its group's
  `Validate` (by key) together, so on a stored group any invalid variable, not only an unparsable
  one, is the non-fatal `SeedErr` warning. **A failed first start stores nothing**: `main` runs
  every seed before registering any group and asks `Registry.Stored(ctx, name)` (new: does the
  row exist) for each failing one; seed errors of groups without a row are all reported and the
  start exits before any `Register`. Env IDs are 1 to `math.MaxInt64` (0 and larger IDs are parse
  errors), so a seed can't produce what only the decoder refuses. **One settings list**:
  `cmd/kei-kun`'s `settingsList` holds each group's spec, seed (nil for later groups) and the
  `botSettings` field it fills; `loadSettings` registers from it and the CLI will describe from
  it, so a new module's group is one entry there. The differing-value warning is one log record
  per key with static text and `variable`, `group`, `key`, `fix` attributes; each group's load
  ends with one `settings loaded` info record (version, seeded, valid, shadow if it has one).
- 2026-12-12, `d0-cli`: **`kei-kun settings show|set|reset|history`**: `reset <group> <key>...`
  (a `Patch.Reset`) and `history <group> [--limit n]` (`Group.History`) join `show` and `set`. **The
  CLI is its own package**, `internal/settingscli` (`Run(ctx, args, open, out, errOut)`), an editor
  like the dashboard's: `cmd/kei-kun` keeps the environment, the pool and `describeGroups`, and
  passes `open` (called once the command line parses, so usage errors need no database).
  **It connects once** (`db.Connect`, new: one attempt, 5 s) instead of `db.Open`'s wait.
  **The author is a Discord user ID**: `set` and `reset` take `--by <user ID>` (an empty one is
  refused), written as `actor_id`/`updated_by` with `via = 'cli'`; without it they stay NULL. An OS
  user name has no column to go in, and in the distroless image every `exec` is the same `nonroot`
  user, so it would name nobody; `--by` is a label for the audit trail, not a check.
  **`settings.FormatText`** (`ParseText`'s inverse) and **`Group.Defaults`** (the default document)
  are new in `settings`. **Text round-trips**: `ParseText` trims strings as it trims everything,
  so a stored **string with whitespace at either end is now a decode problem** (a tightening with
  no data migration: no group has a string field yet); every stored value's `FormatText` text
  parses back to it, and the CLI prints it as one shell word (bare, `'…'`, or `$'…'` for newlines
  and tabs) that pastes back into `set`. A write first reads all it needs (defaults, fields), so
  exit 1 means nothing was written unless only printing the result failed, which the message
  says; the report lists the keys whose stored value changed, not the keys named. **Wording of a
  missing group**: `show` prints "<group> (<title>): not stored yet, the bot stores it on its first
  start; the defaults:", `history` the same without the defaults, `set`/`reset` fail with "settings
  group <group> isn't stored yet: start the bot once, it stores the group on its first start", and
  a database without the settings tables (the bot never ran its migrations) gives "the database has
  no settings yet: start the bot once" for every command. The CLI reads only `GUILD_ID` and
  `DATABASE_URL` and doesn't migrate. Exit status 0 done, 1 failed or refused, 2 usage or no such
  group, as `healthcheck`'s; an unknown command now goes to stderr.
- 2026-12-12, `generic-staff`: **One staff rule.** Staff are the guild's owner, members with
  Administrator and members with a role in `shared.staff_roles` (default empty), for every module
  and the dashboard alike (decision 2 becomes the rule everywhere): `core.Shared.IsStaff`. Anti-spam's
  own rule, which also counted Manage Server, Ban, Kick, Moderate Members and Manage Messages, is
  gone; moderators need a staff role. **Exempt roles** are per feature: an `exempt_roles` key
  (`settings.ExemptRoles`, checked with `core.CheckRoles`) whose members that feature skips like
  staff, without making them staff; anti-spam has the first (`ANTISPAM_EXEMPT_ROLE_IDS` seeds it).
- 2026-12-12, `docs-wording`: user-facing text is terse and direct (repository `CLAUDE.md`,
  Wording). The messages quoted above are superseded: the differing-variable warning is
  `settings: env differs from stored value, ignored` with `fix` `kei-kun settings set <group> <key>
  <value>` (no dashboard yet); `ErrNotSeeded` reads `settings not seeded (bot not started yet)`; the
  CLI prints `<group> (<title>): not stored` and `no settings tables (bot not started yet)`.
- 2026-12-12, `settings-polish`: **Every field has a section** (`Opts.Section`, the dashboard
  form's heading) and a section's fields are listed together; `CheckSpec` refuses either. `Shadow`
  comes with section `Mode`, `ExemptRoles` with `Exemptions`. Anti-spam's sections are Mode,
  Honeypot, Duplicate messages, Alerts, Exemptions; `shared`'s Staff and Log channels; `modlog`'s
  Message logging. **`core.FieldError` is a message ID and typed arguments**: `{Field, ID, Args}`,
  built with `core.NewFieldError(key, id, args...)`. The English text of each ID is in one catalog,
  `core.EnglishCatalog` (`internal/core/messages.go`), with `%s` per argument; IDs are stable and
  generic (`above_zero`, `between`, `above_zero_when`, `not_choice`, the decode messages), so a
  translation catalog keyed by them can plug in (ADR 0007) and may reorder arguments. Arguments are
  typed: `core.Ref` (`KeyRef(key)`, another setting; `ValueRef(key, values...)`, values of one),
  `core.Quoted` (input), `time.Duration`, numbers; `core.TextError` passes on text from outside the
  catalog (group-level, untranslated). `Render(catalog, ref)` fills a catalog's text; `Error()`
  (CLI, logs, always English) gives keys and values (`honeypot_delete_messages: must be above 0
  when honeypot_action is softban`), `settings.FormMessage(fields, err)` (dashboard) labels and
  choice labels (`Delete history must be above 0 when Action is Softban.`). Messages follow the
  setting's name, lowercase, without a period. The struct is no longer comparable (`Args []any`,
  read-only once built); `Msg()` is the English message. Labels, help, section titles and choice
  labels stay English strings in the spec; IDs for them derive from the spec
  (`<group>.<key>.label`, `.help`, `<group>.<key>.<value>`), which ADR 0007 decides. **Durations
  take `d` and `w`**: `core.ParseDuration` is Go's syntax plus `d` (24h) and `w` (7d) in any
  combination, used by decoding, `ParseText` and the env seeds; `core.FormatDuration` prints the
  shortest exact form, largest unit first and each part below the next (`24h` → `1d`, `90m` →
  `1h30m`), days as weeks only when whole (`7d` → `1w`, `9d` stays), zero as `0`. Both live in
  `core` because messages render duration arguments. **Stored durations change format**: the
  document holds `FormatDuration`'s text (`"1d"`, `"1h30m"`), the same as `FormatText` and the CLI
  print, instead of Go's (`"24h0m0s"`). Go's form still decodes, so existing documents stay valid
  without a migration; a group's next write rewrites its durations in the new form (canonical
  storage), and `Differs` compares both sides re-encoded, so the env check doesn't flag the change
  of form.
