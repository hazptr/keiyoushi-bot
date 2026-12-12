# Development

## Setup

- Go: the version in `go.mod` (`toolchain` line). With `GOTOOLCHAIN=auto` (Go's default) any Go 1.21+
  downloads it.
- Docker, for `make test-db` and `make docker`.
- Nothing else to install: `make lint`, `make fmt` and `make generate` build the pinned golangci-lint
  and sqlc with `go run` (cached after the first run; sqlc runs without cgo, so no C compiler).
- `make hooks` once per clone to enable the pre-commit hook.
- Only for the dashboard's front end (`web/`): Node at the version in `web/.node-version` and pnpm
  at the version `web/package.json`'s `packageManager` names
  (`npm install --global --ignore-scripts pnpm@<that version>`), then `make web-install`. Go work never needs them.

To run the bot locally, see [setup.md](setup.md); configuration is in [configuration.md](configuration.md).

## Make targets

| Target | Does |
|---|---|
| `make generate` | Regenerates the query code (`internal/<package>/internal/queries`) from the `queries.sql` files and the migrations with sqlc ([ADR 0005](adr/0005-generated-queries-with-sqlc.md)). |
| `make generate-check` | Fails with the diff if the generated query code is stale (`sqlc diff`). CI runs it in the lint job. |
| `make fmt` | Formats everything with gofumpt and gci. |
| `make fmt-check` | Fails with the diff if anything is unformatted. |
| `make vet` | `go vet ./...` |
| `make lint` | `fmt-check`, `vet`, then golangci-lint with `.golangci.yml`. CI runs it too, after checking that `go mod tidy` changes nothing. |
| `make test` | `go test -race ./...`. Database tests skip. |
| `make test-db` | Every test, including database integration tests, against a throwaway Postgres container of the version `compose.yaml` pins (`kei-kun-test-<pid>-<n>`, tmpfs storage, removed afterwards even on failure). Extra `go test` flags: `scripts/test-db.sh -run TestX ./internal/modlog`. |
| `make build` | Static binary `./kei-kun` with the version from `git describe`. |
| `make docker` | The production image, tagged `kei-kun:<version>` and `:latest`. Its first stage builds the SPA into `/web`. |
| `make web-install` | Installs `web/`'s dependencies from the lockfile (`pnpm install --frozen-lockfile`). |
| `make web-lint` | `biome ci` (format, import order, lint) and `tsc --noEmit` on `web/`. CI runs it in the web job. |
| `make web-fmt` | Rewrites `web/` files with Biome (format, import order, safe fixes). |
| `make web-test` | `vitest run`. |
| `make web-build` | The SPA into `web/dist`. |
| `make dev-web` | The Vite dev server on `127.0.0.1:5173` ([below](#web-front-end)). |
| `make hooks` | Points git at `scripts/hooks`. |
| `make help` | Lists targets. |

`make lint` and `make test` are Go-only; `make all` adds `web-lint`, `web-test` and `web-build`.

## Code standard

Every change follows [code-standard.md](code-standard.md). `make lint` enforces the mechanical part;
reviewers check the rest.

## Hooks

`make hooks` sets `core.hooksPath` to `scripts/hooks`. The pre-commit hook runs `make generate-check`
when a `.sql` file, `sqlc.yaml` or generated query code is staged, then, on the staged `.go` files
only, the format check on those files and golangci-lint on their packages, and, when anything under
`web/` is staged (deletions too), `biome ci` on the staged files and `tsc --noEmit` on the project
(it fails if pnpm or `web/node_modules` is missing: run `make web-install`). It checks the files as
they are in the working tree, so stage what you lint. `git commit --no-verify` skips it; CI runs the
full checks anyway.

## Web front end

The dashboard is a single-page app in `web/` (Vite, React, TypeScript, Tailwind, shadcn/ui;
[ADR 0006](adr/0006-dashboard-web-foundation.md)). The image builds it into `/web` in its first
stage; `go build` and the Go tests never need it. Serving it, the `/api` and `/auth` routes and the
`DASHBOARD_*` variables below come with the dashboard server (`internal/dashboard`); until that is
in, the bot ignores `/web`.

- **Dev loop:** `make dev-web` runs Vite on `127.0.0.1:5173` with hot reload and proxies `/api` and
  `/auth` to the bot on `127.0.0.1:8080`, keeping the `Host` header. Run the bot with
  `DASHBOARD_BASE_URL=http://localhost:5173`, so the redirect URI, cookies and host check all name the
  Vite origin, and open `http://localhost:5173`.
- **The production path:** `make web-build`, then run the bot with `DASHBOARD_WEB_DIR=$PWD/web/dist`
  and `DASHBOARD_BASE_URL=http://localhost:8080`.
- **Layout:** `src/app/` the shell, `src/lib/` helpers (`cn`), `src/components/ui/` shadcn components
  (added with its CLI at a fixed version, `pnpm dlx shadcn@4.24.1 add <name>`, and reviewed like our
  code; the CLI is not a dependency), `src/sections/<name>/` one folder per section, whose `routes.ts`
  (or `routes.tsx`) exports `section` with `name` equal to the folder; the shell finds them by glob,
  and a test checks that every folder yields a section.
- **Dependencies:** `pnpm-lock.yaml` is committed; versions are exact (`saveExact`). `pnpm-workspace.yaml` holds
  new releases back 7 days (`minimumReleaseAge`) and lets no dependency run a build script
  (`allowBuilds` is empty; an entry needs a comment saying why). A new dependency names its reason in
  the branch description; a runtime one needs the maintainer's yes.
- **No inline script:** `make web-build` fails if the built `index.html` has a `<script>` without
  `src` (the server's CSP would refuse it).
- **Node and pnpm** are pinned in `web/.node-version` (also the Dockerfile's `node:` image; CI fails
  if they differ) and `packageManager`. Dependabot doesn't move either: bump them by hand.

The rules for web code are in [code-standard.md](code-standard.md#web).

## Architecture check

Every feature or fix starts with an architecture check against [architecture.md](architecture.md):

1. Which package (module) owns it?
2. Which seams and shared types does it use (`db`, `cases`, `logpost`, `discordfmt`, settings, the `core`
   capabilities)?
3. Does it need anything new from core (a shared type, a new seam, a schema change outside its own
   tables)?

If it fits, build it. If it would be cleaner with an architecture change (a new shared abstraction, a
boundary move, a schema reshaping, a change to the `Module` interface), **stop**: don't work around it
inside the feature and don't make the change unilaterally. Investigate, then send a proposal up the
chain (whoever assigned the work, and ultimately the maintainer) covering:

- the problem, with the code that shows it;
- the options, including "do nothing";
- the recommendation;
- the migration: steps, and whether it can land ahead of the feature;
- the impact on existing modules and their tests.

The decision is recorded as an ADR ([adr/README.md](adr/README.md)) before the code that depends on it.

Every branch or PR description states the result in one line: `Architecture check: fits as-is` or
`Architecture check: needs ADR NNNN`.

## Writing a module

A feature is one package under `internal/` with a `Module`: `Name()` plus the optional capabilities from
`internal/core` it needs. The host ([architecture.md](architecture.md#the-module-host)) finds them by
type assertion, so assert each one at compile time; a method whose signature slips would otherwise be
skipped silently.

| Capability | Method | For |
|---|---|---|
| `core.Commander` | `Commands() []core.Command` | top-level slash commands; `Mount` registers every full path of `Create` and its autocomplete |
| `core.Interactive` | `Components(r handler.Router)` | buttons, selects and modals, mounted under `/<name>`: a pattern `/again` matches the custom ID `/<name>/again` |
| `core.Listener` | `Listen(s *core.Subscriptions)` | gateway events through `core.On(s, key, handler)` |
| `core.Trigger` | `OnMessage(ctx, *core.Message) (core.Verdict, error)` | a step of the message chain (`main` declares the order) |
| `core.Worker` | `Jobs() []core.Job` | background jobs for the process lifetime (`core.Every` for periodic ones) |
| `core.Reporter` | `Health(ctx) core.Health` | its row in `/status` and the dashboard (answer within 2 s) |
| `core.Limited` | `Limits() core.Limits` | its call timeout (default 30 s) and shard count (default `host.Config.Shards`) |

Rules the host relies on:

- **Keys order events.** Events with the same key reach the handler in gateway order, one at a time;
  key what must not overtake each other (a message's create, edit and delete by channel; member events
  by user). A nil key spreads events over the shards. Key functions run on the gateway loop: read a
  field of the event and nothing else.
- **Trigger and observer.** A module that is a chain step and also listens to `GuildMessageCreate`
  gets each message on both paths, concurrently; don't rely on an order between them.
- **State comes from the event.** A handler runs after later events may have changed disgo's cache, so
  it takes what it needs from the event, its own store, or REST; it reads the cache only for data later
  events don't change in ways it cares about (guild owner, role permissions).
- **Discord through `New`.** Declare the calls you make in a small interface and take `client.Rest`,
  `client.Caches` and the client (for `ID()`, read per use: it is 0 until READY) as arguments; never
  `e.Client()` (forbidigo).
- **Defer before slow work.** In an interaction, call `DeferCreateMessage` / `DeferUpdateMessage` before
  any Discord call or unbounded work; a bounded DB read (well under 2 s) before answering directly or
  opening a modal is fine, and a modal can't follow a defer. Return errors: the host logs them and
  answers the user in the way the acknowledgement allows. After `DeferCreateMessage` that answer edits
  the original response, so an error returned after you already edited it in replaces your text:
  return nil once the user has the answer, and log what failed after it yourself.
- **One handler per command path.** A `Mount` registers command and autocomplete handlers only
  (components go in `Components`). Patterns match by prefix, so register each leaf path (or one
  `/tag/{sub}` for all of them) rather than `/tag` before `/tag/create`; registration fails if a path
  would reach a shorter path's handler.
- **Settings per use.** Read `settings.Current()` once per handler call (one snapshot), or rebuild what
  depends on it when it changes; never copy settings into a field in `New`. Each module's `Settings`
  validates itself ([Writing settings](#writing-settings)); shared settings come as
  `core.Source[core.Shared]`.
- **Time from a clock.** Take `now func() time.Time` in `New` (`main` passes `time.Now`) and never call
  `time.Now()` in a handler or job, so tests pin every timestamp.
- **Log posts are queued.** Post to log channels through `logpost` (`Enqueue` returns at once; the post
  goes out later, in order, possibly sharing a message with neighbouring embed-only posts). Don't post
  to log channels with REST yourself.
- **Shadow mode never drops or claims.** A chain step that detects something in shadow mode logs it
  and returns `core.Pass`.

A minimal module that answers `/ping`, `!ping` and its button, and counts joins:

```go
// Package ping answers /ping, "!ping" and its button, and counts joins.
package ping

type Settings struct {
	Shadow bool
	Reply  string
}

// Validate adds no rule: the spec's String field already refuses a blank reply.
func (s Settings) Validate() error { return nil }

type sender interface {
	CreateMessage(channelID snowflake.ID, mc discord.MessageCreate,
		opts ...rest.RequestOpt) (*discord.Message, error)
}

type Module struct {
	rest     sender
	settings core.Source[Settings]
	log      *slog.Logger
	joins    atomic.Int64
}

var (
	_ core.Commander   = (*Module)(nil)
	_ core.Interactive = (*Module)(nil)
	_ core.Listener    = (*Module)(nil)
	_ core.Trigger     = (*Module)(nil)
)

func New(r sender, s core.Source[Settings], log *slog.Logger) *Module {
	return &Module{rest: r, settings: s, log: log.With(slog.String("module", "ping"))}
}

func (m *Module) Name() string { return "ping" }

func (m *Module) Commands() []core.Command {
	return []core.Command{{
		Create: discord.SlashCommandCreate{Name: "ping", Description: "Check the bot answers"},
		Mount: func(r handler.Router) {
			r.SlashCommand("/ping", m.slash)
		},
	}}
}

// Answers at once: no I/O, so no defer.
func (m *Module) slash(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	mc := discord.NewMessageCreate().
		WithContent(m.settings.Current().Reply).
		AddActionRow(discord.NewPrimaryButton("Again", "/ping/again")) // under /<name>/
	if err := e.CreateMessage(mc); err != nil {
		return fmt.Errorf("answer /ping: %w", err)
	}
	return nil
}

// Mounted under "/ping": this matches "/ping/again".
func (m *Module) Components(r handler.Router) {
	r.ButtonComponent("/again", func(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
		mu := discord.NewMessageUpdate().WithContent(m.settings.Current().Reply)
		if err := e.UpdateMessage(mu); err != nil {
			return fmt.Errorf("answer again: %w", err)
		}
		return nil
	})
}

func (m *Module) Listen(s *core.Subscriptions) {
	core.On(s,
		func(e *events.GuildMemberJoin) snowflake.ID { return e.Member.User.ID },
		func(_ context.Context, _ *events.GuildMemberJoin) error {
			m.joins.Add(1)
			return nil
		})
}

func (m *Module) OnMessage(ctx context.Context, msg *core.Message) (core.Verdict, error) {
	cfg := m.settings.Current() // one snapshot per use
	if msg.Claimed != "" || msg.Event.Message.Content != "!ping" {
		return core.Pass, nil
	}
	if cfg.Shadow {
		m.log.InfoContext(ctx, "would reply")
		return core.Pass, nil // shadow never claims or drops
	}
	_, err := m.rest.CreateMessage(msg.Event.ChannelID,
		discord.NewMessageCreate().WithContent(cfg.Reply), rest.WithCtx(ctx))
	if err != nil {
		return core.Claim, fmt.Errorf("reply !ping: %w", err)
	}
	return core.Claim, nil
}
```

Wiring in `cmd/kei-kun`, and a test of the step:

```go
p := ping.New(client.Rest, set.ping.src, log) // the group's live value (Writing settings)
err := h.Register(p) // and h.Chain(antispam, p, …)

func TestOnMessage(t *testing.T) {
	t.Parallel()
	r := &discordtest.Rest{}
	ev := discordtest.GuildMessage(discordtest.Client(r), discord.Message{Content: "!ping"})
	m := ping.New(r, core.Fixed(ping.Settings{Reply: "pong"}), slog.New(slog.DiscardHandler))

	v, err := m.OnMessage(t.Context(), &core.Message{Event: ev})

	if err != nil || v != core.Claim {
		t.Errorf("got %v, %v; want Claim, nil", v, err)
	}
	if c := r.Created(); len(c) != 1 || c[0].Message.Content != "pong" {
		t.Errorf("created = %+v, want one pong", c)
	}
}
```

Registration fails at start, not at the first event, for: a name outside `[a-z0-9-]` or taken (`chain`
and `router` are reserved), an event the host doesn't support or whose intent the client doesn't
request, a command path its `Mount` doesn't handle, that reaches a shorter path's handler or that an
earlier mount already matches, a command route that would take a module's components or modals,
negative limits, and repeated job names; `Chain` fails for a `Trigger` left out of it, and `Start` for
a `Trigger` registered without a chain. A new kind of capability is a new optional interface with its
own ADR.

## Writing settings

A module's settings are one group: a struct, its defaults and a spec listing its fields
([ADR 0004](adr/0004-settings-in-database.md), [architecture.md](architecture.md#settings)). For a new
module:

1. A `Settings` struct in the package, with `Validate` returning `core.FieldError`s by key, by value
   (not pointer), joined with `errors.Join`; a cross-field rule names the field to change. An ID or
   list that must be set is a `Validate` rule: the kinds themselves allow unset.
2. `DefaultSettings()`: safe values, shadow on. Empty lists are `nil`; each call returns fresh
   slices, since the value becomes a read-only snapshot.
3. `SettingsSpec()`: one field per leaf of the struct, keyed `[a-z0-9_]`; `settings.Shadow` if the
   module acts on members or messages. Bounds stay in `Validate`, not in the field's help.
4. A test: `settings.CheckSpec(SettingsSpec())`, plus `Validate` cases checking the `FieldError` key
   of each rule.
5. `New` takes `core.Source[Settings]`; read `Current()` once per use.
6. Rebuild derived state by comparing what it came from, never at construction (anti-spam keeps the
   `DupConfig` its `Detector` was built from).
7. Tests pass `core.Fixed(...)`.
8. `main`: a field in `botSettings`; in `buildHost`, a group with problems registers
   `settings.Unavailable(name, problems)` instead of the module (with `shared`'s problems too if it
   takes `core.Source[core.Shared]`).
9. One entry in `main`'s `settingsList` (`cmd/kei-kun/settings.go`): the spec, a nil seed (no env
   seed: the defaults) and the `botSettings` field. The bot registers it from there and the CLI
   (`kei-kun settings`) describes it from there; neither it nor the dashboard page needs further code.
10. Document the keys in `docs/<feature>.md`; records staff manage get their own table instead.

**Staff and exempt roles.** There is one staff rule for the whole bot, `core.Shared.IsStaff`: the
guild's owner, members with Administrator and members with a role in `shared.staff_roles`. Never
write another (no permission-based "moderator" checks in a feature). A feature that acts on members
(anti-spam now; levels, auto responses and the like later) that should leave some members alone
gets its own exempt roles, the same way anti-spam does:

- an `ExemptRoles []snowflake.ID` field, listed with `settings.ExemptRoles(...)` (key
  `exempt_roles`, fixed label and help, default empty);
- `Validate` starts from `core.CheckRoles("exempt_roles", s.ExemptRoles)` (zero or repeated IDs);
- at check time the member is skipped when `shared.IsStaff(member)` or
  `core.HasAnyRole(member.RoleIDs, cfg.ExemptRoles)`. Exempt roles skip only that feature and never
  make a member staff;
- if the group has an env seed, a `<FEATURE>_EXEMPT_ROLE_IDS` variable (`ANTISPAM_EXEMPT_ROLE_IDS`),
  in `envSettings` and `docs/configuration.md`; a group without one gets none.

```go
func DefaultSettings() Settings { return Settings{Shadow: true, Reply: "pong"} }

func SettingsSpec() settings.Spec[Settings] {
	return settings.Spec[Settings]{
		Name: "ping", Module: "ping", Title: "Ping",
		Default: DefaultSettings,
		Fields: []settings.Field[Settings]{
			settings.Shadow(func(s *Settings) *bool { return &s.Shadow }),
			settings.String("reply", func(s *Settings) *string { return &s.Reply },
				settings.Opts{Label: "Reply", MaxLen: 2000}),
		},
	}
}
```

Kinds: `Bool`, `Int`, `Duration`, `String` (`MaxLen` in runes; no control characters but newline
and tab), `Enum` (a `~string` type and its `settings.Choice` values with labels),
`Channel`/`Channels` (`ChannelTypes` filters the picker), `Role`/`Roles` (IDs up to 2⁶³−1). IDs and
lists may always be unset (`null`, empty), meaning off. `Optional` lets a string be `""`; any other
string must not be blank nor start or end with whitespace, checked before `Validate` runs. `settings.ParseText` turns trimmed text (a
CLI argument, a form field) into a value of the field's kind; `""` unsets. `settings.FormatText` is
its inverse (every stored value's text parses back to it), which `kei-kun settings show` prints.

## Writing a query

Queries are SQL in the owning package's `internal/<package>/queries.sql`; sqlc
([ADR 0005](adr/0005-generated-queries-with-sqlc.md)) checks them against the migrations and generates
typed Go into `internal/<package>/internal/queries`, which only that package can import.

1. Add the query to `queries.sql` under a `-- name: <Name> <kind>` line: an UpperCamelCase,
   verb-first name matching the function that will wrap it, and `:one`, `:many`, `:exec` or
   `:execrows`. Comment lines right after it become the method's doc comment.
2. Name every parameter sqlc can't name from a column (casts, expressions, CTEs) with
   `sqlc.arg(name)`, or `sqlc.narg(name)` if it may be NULL. A parameter that is never NULL but goes
   into a nullable column gets a cast (`sqlc.arg(x)::bigint`) so it isn't a pointer.
3. `make generate`. An unknown table or column, a type mismatch or an ambiguous name fails here.
4. Wrap it in the package's `queries.go`: convert snowflakes with `db.ID64`/`db.FromDB`, encode and
   decode JSONB (`[]byte`), map zero values to `nil` where the package means "none", turn
   `pgx.ErrNoRows` into `(zero, false, nil)`, and wrap errors with context. Call it as
   `queries.New().Name(ctx, q, …)` with the `db.DBTX` you were given; transactions are the caller's.
   Generated types stay inside the package.
5. Test the wrapper against Postgres (below).

A new package that owns tables adds an entry to `sqlc.yaml` (copy one; `TestQueryFilesGenerated`
fails until it's there). A schema change is a migration plus `make generate`. Commit the generated
files; never edit them, `make generate-check` fails on any difference. Generated types are
`int64` for `BIGINT`, `int32` for `INTEGER`, `time.Time` for `timestamptz`, `[]byte` for `jsonb`, and a
pointer for anything nullable. Cast every computed column (`count(*)::bigint`, `(a || b)::jsonb`,
`coalesce(x, 0)::bigint`): sqlc can't always infer an expression's type and then generates
`interface{}`. When SQL may still be hand-written:
[code-standard.md](code-standard.md#sql).

## Testing

Run `make test-db` before pushing; CI runs the same suite with `-race -shuffle=on` and a Postgres
service, and fails database tests that would skip.

**Unit tests** (no Discord, no database, no network) are required for:

- all decision logic: what to do with an event (anti-spam decisions, matchers, permission checks,
  XP maths, parsing of commands and audit entries);
- every embed or message builder: titles, fields, truncation to Discord's limits, escaping of user text;
- configuration parsing and validation, including each error;
- anything with edge cases in time, Unicode or limits.

**Integration tests** against Postgres are required for every query and migration: each query (its
wrapper in the owning package's `queries.go`) gets a test that writes, reads back and checks the edge cases (missing rows, conflicts, constraint
violations, ordering, concurrency where it matters). Use `internal/testdb`:

```go
func TestSomething(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t) // fresh schema, all migrations applied, dropped after the test
	...
}
```

Until the first deployment the migrations are edited in place, so a development database migrated
before such an edit (or before the schema was split by owner) must be dropped and recreated; goose
doesn't re-run a version it has applied.

`testdb.URL(t)` gives a bare connection URL with its own empty schema when a test needs to run
migrations itself. Tests of `internal/db` are in the external package `db_test`, because `testdb`
imports `db`. `TestTableOwners` there checks that each package's SQL (its `queries.sql` and any
hand-written SQL in its Go files) only names tables its migrations own (`-- owner:` lines).

**Discord side effects** (bans, posts) are tested with `internal/discordtest`: `discordtest.Rest`
records every REST call (method, IDs, audit log reason, whether a deadline was set and whether
the context had already ended, message and files; interaction edits through `Edits`)
and fails chosen calls on request (`Fail`, `FailWhere`) or holds them until their context ends
(`Block`, a request stuck on a rate limit); `discordtest.Client(r)` is a real `bot.Client`
around it whose caches hold the bot's own user, so `ID()` works; `GuildMessage`, `MemberJoin`,
`AuditLogEntry`, … build the events disgo dispatches, and `Slash`/`Interaction` build interactions
from Discord's JSON with a recording responder. The characterisation tests of `antispam` and `modlog`
(`honeypot_test.go`, `duplicates_test.go`, `messages_test.go`, `members_test.go`) send events this way
through a real host with `Inline: true` against `testdb`, flush the queued log posts after each event
(`logpost.Poster.Flush`), and pin the REST calls, rows, alerts, timestamps (a fixed clock) and the exact
number of error-level log records of every path. Only their `newHarness` knows how a module is built:
modules take `discordtest.Rest` (through `logpost.New(r, clock, log)` for posts), `client.Caches`, the
client itself (`ID()`) and the clock like `main` passes the real ones.
Both helper packages are test-only (depguard rule `test-only`).

Log posts are queued: a test that checks posts calls `Flush` on its `logpost.Poster` (built without the
send job) before reading `discordtest.Rest`. Posts flushed together are coalesced as in production.

**Modules** are tested by calling their handlers directly (`m.onDelete(ctx, ev)`, `m.OnMessage(ctx,
msg)`) with `discordtest`. Dispatch (ordering, shards, drops, timeouts, the chain, interaction replies,
shutdown) is covered once, by the tests of `internal/host`; a test that wants the whole path builds a
real host with `host.Config{Inline: true}`, which runs each event to completion inside `OnEvent`.

Conventions: table-driven tests, `t.Parallel()` where safe, helpers with `t.Helper()`, fakes over mocks,
no sleeps. See [code-standard.md](code-standard.md#tests).

## Commits and branches

- One branch per slice or fix, landing as one or two commits (the change, and optionally a clean-up).
- Commit subject: imperative, says what the change is, ≤ 72 characters; at most one short body line.
  No issue numbers or attribution trailers. Commits are signed.
- The branch description states the architecture check result (above).
- CI (`.github/workflows/ci.yml`: format and lint, tests with Postgres, web, Docker build) must be green
  before merge.

## Private docs submodule

`private-docs/` points at a private repository with operational notes for the maintainers. It's marked
`update = none`, so ordinary and recursive clones skip it, and nothing in the build or tests uses it.
With access: `git submodule update --init --checkout private-docs`.
