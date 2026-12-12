# 0006. Dashboard web foundation: Go JSON API and a React SPA

- Status: Accepted (2026-12-12)
- Date: 2026-12-12
- Deciders: the maintainer

## Context

Slice D1 gives the staff dashboard its foundation: an HTTP server in the bot's binary, Discord login,
sessions, staff access, CSRF protection, security headers, an audit trail, health, and the app shell
the later pages live in. D2 (settings page) through D7 (levels) add pages on top and must not need to
change it.

What is decided already:

- **ADR 0001 §3** said the dashboard would be server-rendered Go templates with htmx and no JavaScript
  build chain. **The maintainer has changed that (2026-12-12): the dashboard is a single-page app in
  Vite + React + TypeScript**, served next to a JSON API by the same binary in the same container.
  This ADR records that change; on acceptance ADR 0001 gets an amendment pointing here for its
  dashboard clause and its "no JavaScript build chain" consequence.
- **ADR 0003**: modules plug into `host` through optional capabilities; "dashboard pages are a new
  optional interface declared by the web package, under `/m/<name>/`; health comes from
  `ModuleHealth`". `main` starts no goroutines of its own; a `Worker`'s jobs run on the host, which
  cancels them first at `Shutdown` and waits for them within its 10 s drain.
- **ADR 0004**: the dashboard is the main settings editor, through `settings.Group` (`Snapshot`,
  `Check`, `Set`, `History`, `Defaults`, `FormatText`/`ParseText`), auditing `via = 'dashboard'` with
  the staff member as `actor_id`. It sits in the **Editors** layer next to `settingscli`: imports
  shared packages only, imported only by `cmd/kei-kun`. Decision 2: the guild owner and members with
  Administrator always get in, so invalid `shared` settings never lock staff out.
- **The staff rule** is being moved into `core` for the whole bot (branch `generic-staff`, in
  progress): `core.Shared.IsStaff(core.Member)`, true for the guild owner, a member with
  Administrator, or a member with a role in `shared.staff_roles`; no other permission makes anyone
  staff. The dashboard uses that rule and defines none of its own.
- **The maintainer's decisions** (12-11, 12-12): Discord OAuth2 login; access for staff, rechecked
  during the session; sessions in Postgres with HttpOnly cookies; CSRF protection; strict security
  headers and a CSP without inline script; every dashboard edit audited; Go keeps authentication,
  authorisation, audit and all settings validation, and the settings forms are generated from the Go
  specs; Tailwind and shadcn/ui; the SPA is built in a Node stage of the Dockerfile into a directory of
  the image, which the binary serves (no `go:embed`); the review decisions of 12-12 folded in below.
  Built and tested locally first (listening on 127.0.0.1, Discord redirect URI on localhost); later
  published through a TLS-terminating reverse proxy in compose with no code change. Deployment
  specifics stay out of this repository.

Today the bot opens no port (the container probe reads a file), the repository has no JavaScript,
and CI, the lint gate and the pre-commit hook are Go-only. D1 is the first code that faces the
internet and the first non-Go toolchain, so both are set here, once, for every later page.

Out of scope: the settings page and every other content page (D2–D7, though §8 fixes the settings API
shape D2 implements), the reverse proxy and its compose service.

## Options

**A. Package layout (Go).**
1. *One `dashboard` package holding every API endpoint, later slices included*: D4–D7 endpoints need
   feature data (tags, levels) that only the owning feature may query (ADR 0003 §4), and an Editor
   can't import a feature.
2. *A server package plus an API contract providers implement*: the server (Editor layer) owns HTTP,
   auth and static files; a small shared package declares how endpoints are contributed, so a feature
   serves its own data without importing the server.

**B. Router.** (1) *stdlib `http.ServeMux`*: no dependency; its precedence rules make some pattern
pairs conflict (a panic at registration), so the patterns are fixed in §3. (2) *chi*: route groups for
what a few wrapper functions do. (3) *An OpenAPI framework (huma)*: see F.

**C. Discord's view of the member** (for the staff check).
1. *OAuth scope `guilds.members.read`*: role IDs but not role permissions or the owner, so
   Administrator still needs the bot's view; the user token must be stored (encrypted) and refreshed
   for rechecks; a broader consent screen.
2. *Scope `identify` only; member and guild through the bot's REST client*: the user token is used
   once, for `/users/@me`, and dropped. Works with the gateway down; two REST calls per check on the
   bot's rate limits.
3. *`identify`, then the bot's gateway cache*: empty until READY and member chunking, stale while
   disconnected.

**D. Session state.** (1) *Signed or encrypted cookies*: a key to configure and rotate, no
server-side revocation. (2) *Opaque random token in an HttpOnly cookie, row in Postgres keyed by its
hash*: no key, revocable, a database leak yields no usable token.

**E. Login flow state** (state, PKCE verifier, where to land). (1) *A table row per login, the state
in a cookie*: single use enforced by the database, but a table, a row cap and a per-client limiter to
keep strangers from filling it. (2) *All of it in one sealed HttpOnly cookie*: nothing stored, nothing
for strangers to fill; the cookie is cleared at the callback and Discord's codes are single use.

**F. TypeScript API types from Go.**
1. *tygo*: generates TS declarations from Go types (structs, constants, generics), configured per
   package and file, run with `go run` at a pinned version like sqlc. Go stays the source of truth and
   regenerating needs no Node. It types payloads, not endpoints.
2. *OpenAPI from Go (huma), then openapi-typescript*: endpoint-level typing, but huma becomes the
   HTTP framework (routing, validation, errors), overlapping every middleware decision below, and the
   second step needs Node, so a Go-only change to an API type couldn't be checked without it.
3. *coder/guts*: a library for the same job as tygo; we would write and maintain the generator.
4. *Hand-written TS types*: drift found only at run time.

**G. CSRF for an SPA** (beside `SameSite` and Go's fetch-metadata check).
1. *Double-submit cookie*: a JS-readable cookie echoed in a header. A second cookie, and without
   signing it falls to a sibling subdomain writing the cookie (cookie tossing).
2. *A custom header carrying a session-bound token*: the SPA gets the token from `GET /api/me` and
   sends it on every unsafe request. A cross-site form can't set a header, a cross-origin `fetch` with
   one needs a CORS preflight the server never grants, and the value is tied to the session even if an
   endpoint is ever wrongly opened to CORS. No readable cookie.
3. *A constant custom header (`X-Requested-With`)*: stops forms and preflights, but nothing ties the
   request to the session.

**H. Where the built SPA lives.**
1. *`go:embed` in the binary*: one artifact, but `go build` and every Go test then need the built
   assets (or a committed placeholder, or a build tag choosing between the two), so Go-only work
   depends on Node or on a placeholder that can ship by mistake.
2. *A directory in the image, served by the binary from a configured path*: the Dockerfile's Node
   stage builds into it; `go build` and the Go tests never need Node or built assets (tests use a
   temp-dir fixture); binary and assets still come from the same commit in the same image; the
   directory could be served by a CDN or a Pages deploy later with no binary change.

**I. Styles under the CSP.** (1) *`style-src 'self'` plus a per-response nonce*: the server rewrites
`index.html` per response, the shell hands the nonce to every library that inserts `<style>` (Radix
scroll lock, sonner, vaul each have their own way or none), and a static host can't serve the files.
(2) *`style-src 'self' 'unsafe-inline'`*: injected style is tolerated. Style injection can restyle the
page and, with attribute selectors, leak attribute values to an allowed image origin; it can't run
code. Script stays strict either way.

**J. Front-end toolchain.** *Package manager*: npm (bundled with Node) or pnpm (strict
`node_modules`, no phantom dependencies, dependency build scripts off unless allowed, a minimum release
age for new versions). *Lint and format*: ESLint + typescript-eslint + Prettier (largest rule set;
several packages and plugin graphs to keep in step) or Biome (one tool for lint, format and import
order, one dependency, includes the React hooks rules and type-aware checks such as floating
promises).

**Do nothing:** settings change only through the CLI and a restart; D2–D7 can't start.

## Decision

A2, B1, C2, D2, E2, F1 (tygo), G2, H2, I2, pnpm and Biome; React, Tailwind and shadcn/ui as the
maintainer chose. The details below are what the code is checked against.

### 1. Layout

| Path | Layer | Holds |
|---|---|---|
| `internal/webapi` | shared (Go) | The API contract: `Provider`, `Router`, the typed registrations, the raw-handler escape hatch, `Error` and `FieldError`, `Viewer` and its request accessors, `SetAuditSummary`, the JSON encoder rules (§2). No server, auth or SQL. Imports `core` and the standard library. |
| `internal/dashboard` | Editor (Go) | The server: config, the `dashboard` module (`Worker`, `Reporter`), `http.Server`, the `ServeMux`, middleware (recover, headers, host check, log, timeout, body limit, session, access, CSRF, audit), OAuth login and logout, sessions and the audit trail (owner of `dashboard_sessions` and `dashboard_audit`), the static file server and SPA fallback, `/api/me`, `/api/status`, and mounting every provider. |
| `web/` | front end | The SPA: `package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`, `tsconfig.json`, `biome.json`, `vite.config.ts`, `index.html`, `src/` (`app/` shell, router and API client, `api/gen/` generated types, `components/ui/` shadcn components, `sections/<name>/` one folder per section). |

- `internal/dashboard` is one package, as `host` is; files by concern (`server.go`, `mux.go`,
  `middleware.go`, `headers.go`, `static.go`, `oauth.go`, `loginstate.go`, `access.go`,
  `sessions.go`, `csrf.go`, `audit.go`, `mount.go`, `queries.sql`, `queries.go`).
- depguard gains `editors-from-main`: `internal/dashboard`, `internal/settingscli` and (from D2)
  `internal/settingsapi` are denied to `internal/**` outside tests, as `host` is. `internal/webapi`
  is a shared package any feature may import.

### 2. How sections plug in

A *section* is one provider's endpoints under `/api/m/<name>/` and its pages under `/m/<name>/` in
the SPA.

```go
package webapi

// Provider contributes a dashboard section. main collects
// providers and hands them to the dashboard; it is not a
// host capability. Endpoints mount under /api/m/<Name()>/.
type Provider interface {
	Name() string  // [a-z0-9-], unique; a module's Name()
	Title() string // navigation heading
	API(r *Router)
}

// Admin returns a router whose routes require an Admin
// viewer (owner or Administrator); others get 403.
func (r *Router) Admin() *Router

// Get registers a GET endpoint, path relative to the
// section ("/cases/{id}"); the result is sent as JSON.
func Get[Resp any](r *Router, path string,
	h func(r *http.Request) (Resp, error))

// Query registers a POST that changes nothing (a search, a
// validation preview): CSRF-checked, not audited, no forced
// access recheck.
func Query[Req, Resp any](r *Router, path string,
	h func(r *http.Request, req Req) (Resp, error))

// Post, Patch and Delete change state: CSRF-checked, access
// rechecked if older than 30 s, audited (§4). The body is
// decoded into Req, unknown members refused.
func Post[Req, Resp any](r *Router, path string,
	h func(r *http.Request, req Req) (Resp, error))
func Patch[Req, Resp any](...)
func Delete[Resp any](...)

// Raw registers a plain handler for what JSON can't carry
// (a download, a file import). Same session, access, CSRF
// and audit rules by method; o sets a body limit or marks
// an unsafe method as a Query.
func Raw(r *Router, method, path string, h http.Handler, o RawOpts)

// SetAuditSummary attaches a one-line summary to the
// request's audit row ("set antispam.shadow = false").
func SetAuditSummary(r *http.Request, s string)

// Error is a failure the user sees: Status 4xx, a stable
// Code ("conflict", "validation", "not_found"), a message,
// and per-field problems.
type Error struct {
	Status int
	Code   string
	Msg    string
	Fields []FieldError
}

// FieldError is core.FieldError on the wire.
type FieldError struct {
	Field string `json:"field"` // "" for the whole group
	Msg   string `json:"msg"`
}

type Viewer struct {
	UserID snowflake.ID
	Name   string
	Admin  bool // the guild owner or Administrator
}
func ViewerOf(r *http.Request) Viewer
func WithViewer(ctx context.Context, v Viewer) context.Context // dashboard and tests
```

- **Collected by `main`, not the host.** `main` passes the providers to `dashboard.New` in navigation
  order, as it declares the chain. A module with pages (tags in D4) implements `webapi.Provider`
  beside its `core` capabilities; the host never looks for it. An editor with pages (the settings API
  in D2, package `internal/settingsapi`, an Editor like `settingscli`) is built in `main` and listed
  the same way. A module replaced by `settings.Unavailable` isn't listed, so its section is absent
  from `/api/me` and the SPA shows it as unavailable; its settings stay editable on D2's page.
- **Admin-only routes.** `r.Admin()` gives a sub-router whose routes refuse a non-Admin viewer with
  `403` code `admin_only`; a provider may put all of its routes there. `/api/me` tells the SPA whether
  the viewer is Admin, to hide what it can't use (the server still refuses). In D2, changing
  `shared.staff_roles` is Admin-only: staff can't grant staff.
- **Mounting.** Each endpoint becomes a route of the dashboard's `/api/` dispatcher (§3), behind the
  session, access and (by method) CSRF and audit middleware. `dashboard.New` fails (an error, never a
  panic) for a bad or duplicate name, a malformed or duplicate path, two handlers for one method and
  path, or a registration outside `API`.
- **Wire types.** Each section declares its own JSON wire types in its `api.go`, with `json` tags,
  and converts to them in its handlers; no internal type goes on the wire as it is (the settings
  section redeclares `FieldInfo`, `Choice` and the rest with JSON tags). Responses are encoded with
  `encoding/json/v2`, whose defaults write a nil slice as `[]` and a nil map as `{}`; that is the
  rule, the generated TS declares arrays as non-null, and a `webapi` test pins it (nil slices and maps
  at the top level, in nested structs, behind pointers). Requests are decoded with
  `RejectUnknownMembers`.
- **Responses.** Success: `200` with the JSON value. A `webapi.Error`: its status with
  `{"error": {"code", "message", "fields"}}`. Any other error: `500` with code `internal` and the
  request ID, logged with the cause. The same envelope for the dashboard's own failures (`401`
  `unauthenticated` or `revoked`, `403` `forbidden`, `admin_only` or `csrf`, `404` `not_found`, `405`
  `method_not_allowed` with `Allow`, `413`, `429`, `503`).
- **Data.** A provider reads and writes through the package that owns the data (settings through
  `settings.Group`, cases through `cases`, tags in `tags`), recording `webapi.ViewerOf(r).UserID` as
  the author with `via = 'dashboard'` wherever that data has its own audit trail, besides the
  foundation's row (§4).
- **The SPA side.** Each section is a folder `web/src/sections/<name>/` with a `routes.ts` exporting
  its name, routes and navigation entries. The shell finds them with
  `import.meta.glob('../sections/*/routes.ts', { eager: true })`, so adding a section edits no shell
  file; a Vitest test checks that each exported name equals its folder. The shell shows the sections
  `/api/me` names, in its order. A new section is a provider in Go, an entry in `main`'s list and in
  `tygo.yaml`, and a folder.
- Tests: a provider's handlers are called with `httptest.NewRequest` and `webapi.WithViewer`; a
  section's components are rendered with a fake API client (§14). Neither needs a server or Discord.

### 3. Routes and the mux

The dashboard's `http.ServeMux` holds exactly these patterns, which register without conflict
(a method-less pattern and a method pattern with a less specific path would panic, so the catch-all
is method-less and checks its own method):

| Pattern | Handler |
|---|---|
| `/api/` | The API dispatcher: an inner `ServeMux` with one method-less pattern per registered path (`/api/me`, `/api/m/settings/groups/{group}`, …), whose handler picks by method or answers `405` `method_not_allowed` with `Allow`; no match (the inner mux reports an empty pattern) is `404` `not_found`. Both in the JSON envelope; `/api/…` never reaches the SPA. |
| `GET /auth/login` | Starts the OAuth flow (§6). |
| `GET /auth/callback` | Ends it. |
| `/` | Static files and the SPA fallback (§9); methods other than GET and HEAD get `405`. |

Every registration (outer and inner) runs in a wrapper that turns a `ServeMux` panic into an error,
so a conflicting pattern from any provider fails `dashboard.New` with the pattern named.

| API route | Access | What |
|---|---|---|
| `GET /api/me` | staff | The viewer (ID, name, avatar, `admin`), the CSRF token, the sections (`name`, `title`, `adminOnly`). `401` signed out. |
| `POST /api/logout` | staff, CSRF | Deletes the session. Audited. |
| `GET /api/status` | staff | The host's health rows and the gateway state, as `/status` shows them. |
| `/api/m/<name>/…` | staff (by method: CSRF, audit) | Providers' endpoints. |

The SPA itself is public: it holds no data, and every byte of data comes through `/api`, which is
behind the session and access middleware by construction (no public API route exists). A test calls
every registered `/api` route signed out and expects `401` for all of them. There is no `/healthz`:
health is the bot's (§13).

### 4. Sessions and the audit trail

```sql
-- owner: dashboard
CREATE TABLE dashboard_sessions (
    token_hash   BYTEA       PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    guild_id     BIGINT      NOT NULL,
    user_id      BIGINT      NOT NULL,
    display_name TEXT        NOT NULL,
    avatar       TEXT,                  -- Discord avatar hash
    admin        BOOLEAN     NOT NULL,  -- owner or Administrator at the last check
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    seen_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    checked_at   TIMESTAMPTZ NOT NULL,  -- last access check (§7)
    expires_at   TIMESTAMPTZ NOT NULL   -- absolute end
);
CREATE INDEX dashboard_sessions_user ON dashboard_sessions (guild_id, user_id);
CREATE INDEX dashboard_sessions_expires ON dashboard_sessions (expires_at);

CREATE TABLE dashboard_audit (
    id       BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    guild_id BIGINT      NOT NULL,
    user_id  BIGINT      NOT NULL,
    method   TEXT        NOT NULL,
    route    TEXT        NOT NULL,   -- the registered pattern, not the raw path
    section  TEXT,                   -- provider name; NULL for the dashboard's own
    status   INT         NOT NULL,
    summary  TEXT,                   -- SetAuditSummary, at most 500 runes
    at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX dashboard_audit_at ON dashboard_audit (guild_id, at);
```

- Migration `00010_dashboard.sql`, owner `dashboard`; queries in `internal/dashboard/queries.sql`
  through sqlc (ADR 0005); `TestTableOwners` covers both tables.
- **Audit**: the wrapper of every state-changing route (`Post`, `Patch`, `Delete`, an unsafe `Raw`,
  `/api/logout`) writes one `dashboard_audit` row after the handler: who, method, route pattern,
  section, final status (refusals and failures too), and the summary if the handler set one. The row
  is written on its own short context after the response status is known; a failed write is logged at
  error and makes the health row Degraded for 5 minutes (it never changes the response already
  decided). Sign-ins and refused sign-ins are audited the same way (`route` `/auth/callback`). Settings
  keep their own richer audit (`guild_settings_audit`, the document written) as well. Rows are kept;
  reading them is a later page.
- **Token**: 32 bytes from `crypto/rand`, base64url in the cookie; the row stores its SHA-256 only. A
  session is found by `token_hash` and `guild_id = GUILD_ID`.
- **CSRF token**: SHA-256 of a fixed label and the session token, base64url. Derived, so no column and
  no key; it reveals nothing about the session token.
- **Lifetime**: 24 h idle, 7 days absolute, then sign in again (Discord skips its consent screen for a
  returning user, §6). `seen_at` is written at most once per 5 minutes per session.
- **Rotation**: a new token at every sign-in. There is no session before sign-in to fixate. Logout
  deletes the row; a failed access check deletes every session of that user.
- **Sweep**: the module's `sweep` job deletes expired sessions hourly.

### 5. Cookies

| Cookie | Holds | Attributes |
|---|---|---|
| `__Host-kei_session` (`kei_session` on http) | the session token | `HttpOnly`, `Path=/`, `SameSite=Lax`, expires with the session |
| `__Host-kei_login` (`kei_login` on http) | the sealed login state (§6) | `HttpOnly`, `Path=/`, `SameSite=Lax`, 10 minutes |

- With an `https` base URL both are `Secure` and `__Host-` prefixed; with an `http` one (loopback
  only, §10) neither. The scheme comes from the configuration, never the request: behind a
  TLS-terminating proxy the server sees plain HTTP.
- **`__Host-` rule**, enforced by one cookie constructor and a test over every cookie the server sets:
  a `__Host-` cookie has `Path=/`, `Secure` and no `Domain`; anything else is a programming error.
- `SameSite=Lax`, not Strict: Strict would drop the cookies on the redirect back from Discord and on
  dashboard links posted in Discord.

### 6. OAuth flow

Authorization code grant with PKCE (S256), which Discord supports, through `golang.org/x/oauth2`.
Sign-in is full-page navigation, not `fetch`:

1. **`GET /auth/login?next=<path>`**: a 32-byte random `state`, a verifier from
   `oauth2.GenerateVerifier`, and the validated `next` (below) are sealed into the `kei_login` cookie
   with an expiry 10 minutes out. `303` to `https://discord.com/oauth2/authorize` with
   `response_type=code`, `client_id`, `scope=identify`, `state`, `redirect_uri=<base URL>/auth/callback`,
   `code_challenge`, `code_challenge_method=S256`, `prompt=none` (no consent screen for a user who has
   authorized before). Nothing is stored server-side.
2. **`GET /auth/callback`**: the `kei_login` cookie is cleared whatever happens. An `error` parameter
   (cancelled) redirects to `/?signin=cancelled`. Otherwise the cookie must open, be unexpired, and
   hold the `state` the query carries (constant time); else `/?signin=expired`. The code is exchanged
   (client secret by HTTP Basic, the verifier), `/users/@me` read with the bearer token, and the token
   dropped: never stored or logged. The access check (§7) decides. Allowed: a session row, the
   session cookie, `303` to the sealed `next`. Refused: `303` to `/?signin=denied`, audited and logged
   at info with the user ID. The SPA's sign-in screen words each outcome.
3. **Sealing without a configured key**: AES-256-GCM under a 32-byte key drawn from `crypto/rand`
   when the process starts, never stored. A login in flight across a restart fails with
   `signin=expired` and the user clicks again; one process serves the dashboard (ADR 0004 §8), so
   nothing else needs the key. The seal gives integrity (a forged or edited cookie doesn't open) and
   confidentiality (the verifier never leaves the server readable). The cookie binds the flow to the
   browser that started it (login CSRF); it is cleared at the callback, and Discord accepts each code
   once, so a replay gets nothing.
4. **No `iss` check.** Discord adds `iss` (RFC 9207) to defend against mix-up attacks, where a client
   talking to several authorization servers sends a code to the wrong one. The dashboard has one
   provider and one token endpoint fixed in code, so there is nothing to mix up; the parameter is
   ignored.
5. **One global cap on outbound token exchanges**: at most 30 a minute across all users (fixed
   window, injected clock); beyond it the callback redirects to `/?signin=busy`. `/auth/login` stores
   nothing and calls nothing, so it needs no limit of its own, and a callback reaches Discord only
   with a cookie this process sealed. A `429` from Discord's token endpoint also gives
   `signin=busy`.
6. Codes, tokens, states, verifiers and cookies never appear in logs or responses.

The exchange and `/users/@me` share one 10 s timeout on the dashboard's own `http.Client`, so they
never touch the bot's rate-limit buckets. The client ID is the bot's application ID
(`client.ApplicationID`, which disgo reads from the token); only the secret is configured.

**`next` validation** (`safeNext`, a pure function): the result is the input if all of these hold,
else `/`:

- at most 2048 bytes, no ASCII control characters (`0x00`–`0x1F`, `0x7F`) and no backslash anywhere;
- starts with exactly one `/`: not `//`, not `/\`;
- `url.Parse` succeeds with no scheme, no host, no user info and no opaque part;
- `path.Clean` of the decoded path is neither `/api` nor `/auth` nor under `/api/` or `/auth/`;
- the fragment is dropped; path and query are re-encoded from the parsed URL.

Test cases: kept: `/`, `/m/settings`, `/m/settings?group=antispam`, `/m/cases/42`; replaced by `/`:
the empty string, `settings`, ` /m` (leading space), `//evil.example`, `/\evil.example`,
`/\/evil.example`, `\\evil.example`, `/%0d%0aSet-Cookie:x`, `/m\tx`, `https://evil.example`,
`http:/evil.example`, `javascript:alert(1)`, `/api/me`, `/api`, `/auth/login`, `/auth`,
`/%2e%2e/api/me`, `/m/../api/me`, and a 2049-byte path. `/m#x` becomes `/m`.

### 7. Access

- **The rule** is `core.Shared.IsStaff` (from `generic-staff`): the guild owner, a member with
  Administrator, or a member with a role in `shared.staff_roles`. `Viewer.Admin` is the first two.
  A member still `pending` membership screening, or not a member (REST 404), is refused before the
  rule is asked.
- **Inputs from the bot's REST client**: `GetMember(GUILD_ID, user)` and `GetGuild(GUILD_ID)` (owner,
  roles with permissions, from which the member's server-wide permissions are computed), 5 s
  together. Independent of the gateway and its cache.
- **Staff roles** come from `main`'s `core.Source[core.Shared]`. When `shared` is invalid that source
  is nil and the rule runs with no staff roles: only the owner and Administrators get in (ADR 0004
  decision 2); a fix saved on the dashboard applies to it at the next restart, as for modules.
- **Rechecks**: a request whose session was checked more than 5 minutes ago is rechecked first. A
  state-changing request (§2: `Post`, `Patch`, `Delete`, unsafe `Raw`) forces a recheck when the last
  one is more than 30 s old. `Get` and `Query` (the settings `check` endpoint among them) never force
  one. Checks are singleflighted per user: concurrent requests of one user share the check in flight.
  So a revoked staff member reads for at most 5 minutes and can change something for at most 30 s.
- **Outcomes**: allowed: `checked_at`, `admin`, `display_name` (server nickname, else global name,
  else user name) and `avatar` updated. Refused: every session of the user deleted, `401` code
  `revoked`. Discord failing: `503` code `discord_unavailable`, the session kept, nothing served (fail
  closed).

### 8. The settings API (built in D2, shape fixed here)

The forms are generated from the Go specs; the SPA has no validation rules of its own, only hints
taken from the field descriptions. Endpoints of `internal/settingsapi` (section `settings`), with its
wire types in its `api.go`:

- `GET /api/m/settings/groups`: every group in registration order: name, title, module, version, last
  change (when, by whom, how), `restart` (its module is down since start), problems, and per field
  its description (key, label, help, section, kind, choices with labels, optional, maximum length,
  channel types, shadow, `adminOnly`) plus `text` (`FormatText` of the current value, the CLI's text),
  `default` (the same for the default), `stored` (false when the key follows its default) and `value`
  (the document's JSON value, for pickers).
- `POST /api/m/settings/groups/{group}/check` (a `Query`): `{values, reset}` → the problems
  `Group.Check` finds, so the form shows server-side problems as the user types (debounced). Writes
  nothing, isn't audited, forces no access recheck.
- `PATCH /api/m/settings/groups/{group}` (a `Patch`): `{baseVersion, values: {key: text}, reset:
  [key]}`. Each text goes through `settings.ParseText`, the same parser the CLI uses, then `Group.Set`
  with `Actor{UserID: viewer, Via: "dashboard"}`. `200` with the group as `GET` shows it; `409`
  `conflict` with the current group (the row's value is installed, ADR 0004 §5); `422` `validation`
  with `fields`. A patch touching `shared.staff_roles` from a non-Admin viewer is `403` `admin_only`.
  The audit summary names the keys changed.
- `GET /api/m/settings/groups/{group}/history?before=&limit=`: `Group.History`.
- Role and channel pickers read `GET /api/m/settings/guild/roles` and `/channels` from the bot's
  cache (names, colours, types, for display only; IDs are validated on save like any value).

The SPA renders an input per `kind` (toggle, number, duration text, text, select over `choices`, role
and channel pickers filtered by `channelTypes`), shows `help`, groups by `section`, and maps
`fields[].field` to inputs. It never decides whether a value is valid.

### 9. Static files and the SPA

- **Where**: `DASHBOARD_WEB_DIR` (default `/web`, where the image puts the build).
- **The root is opened per request**: the `/` handler calls `os.OpenRoot` on the directory, serves
  from it and closes it before returning (deferred in the handler). So a directory created, rebuilt or
  replaced after start is picked up with no restart, and no handle outlives a request. `os.Root`
  refuses `..`, absolute paths and symlinks leading out of the directory at the OS level; a cleaned
  path still containing `..` is `400` before that. Directory listings are off; dotfiles are `404`.
- **Not built**: when the directory can't be opened or has no `index.html`, the API and `/auth` still
  run, every SPA path answers `503` with a plain page "The dashboard isn't built: <dir> has no
  index.html", and the `dashboard` health row is Degraded with the same detail.
- **Caching**: `/assets/*` (Vite names them by content hash) `Cache-Control: public,
  max-age=31536000, immutable`; `index.html` and every other file `no-cache`. A missing `/assets/`
  file is `404`, never `index.html`, so a stale page never loads HTML as a script.
- **Fallback**: `index.html` is served as built, unmodified, for `/` and for every GET path that isn't
  a file (the SPA's router takes the path), never for `/api/…`, `/auth/…` or `/assets/…`.
- **Same image, same commit**: the Dockerfile builds the SPA and the binary from one checkout, so they
  can't drift; the API types the SPA was built against are the ones the binary serves (§12). The files
  are plain static files the server doesn't rewrite, so a CDN or a static Pages deploy could serve the
  directory later with no binary change (API on the same origin, or a CORS decision of its own).

### 10. Configuration

Process configuration (bootstrap, ADR 0004 §7), validated with the rest; a bad value exits 1 before
any connection.

| Variable | Default | Rules |
|---|---|---|
| `DASHBOARD_BASE_URL` | unset: dashboard off | The public origin: `https://host[:port]`, or `http://` only for `localhost`, `127.0.0.1` or `[::1]`. No path, query, fragment or user info. Gives the redirect URI (`<base>/auth/callback`, registered in the Developer Portal), cookie security (§5), HSTS and the host check. |
| `DASHBOARD_LISTEN` | `127.0.0.1:8080` | `host:port` for `net.Listen`. In a container it must be reachable by the proxy (`:8080` on the compose network, no published port). |
| `DASHBOARD_CLIENT_SECRET` | none | Required when the dashboard is on: the application's OAuth2 client secret. |
| `DASHBOARD_WEB_DIR` | `/web` | The built SPA (§9). An absolute path. |

- No session, signing or sealing key is configured (§4, §6). The client ID is the application ID.
- The server never reads `X-Forwarded-*`: the public side comes from the base URL.
- `.env.example` and `configuration.md` gain a *Dashboard* section; `compose.yaml` publishes nothing in
  D1.

### 11. Request path, CSRF and headers

Middleware, outermost first: recover (a panic is a logged `500` with a request ID); security headers;
host check; request log; per-request timeout (15 s); body limit (64 KB, per-route override through
`RawOpts`); then on `/api` the session, access (with admin-only routes), CSRF on unsafe methods, and
the audit wrapper on state-changing routes.

- **CSRF** (G2), three checks on every POST, PATCH and DELETE under `/api`: Go's
  `http.CrossOriginProtection` (`Sec-Fetch-Site`, else `Origin` against `Host`); `Content-Type:
  application/json` (a cross-site form can't send it without a preflight; a `Raw` import may accept
  `multipart/form-data` instead, the other two checks still apply); the `X-CSRF-Token` header equal to
  the session's token (constant time). The SPA's API client sets the header from `/api/me`. Failure:
  `403` code `csrf`, logged. With `SameSite=Lax` the session cookie doesn't ride cross-site POSTs in
  the first place. GET handlers never change state. The server sends no CORS headers.
- **Host check**: a `Host` other than the base URL's gets `421`. It stops DNS rebinding against the
  loopback listener; the proxy must pass the public host through.
- **Headers on every response:**
  - `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'
    'unsafe-inline'; img-src 'self' data: https://cdn.discordapp.com; font-src 'self'; connect-src
    'self'; manifest-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`;
  - `X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin`, `X-Frame-Options: DENY`,
    `Cross-Origin-Opener-Policy: same-origin`, `Cross-Origin-Resource-Policy: same-origin`,
    `Permissions-Policy` denying camera, microphone, geolocation, payment, USB and the rest of the
    usual list;
  - `Strict-Transport-Security: max-age=63072000` with an `https` base URL;
  - `Cache-Control: no-store` on `/api` and `/auth`; static files as §9.
- **Script is strict, style is not** (I2). No inline script, ever: Vite's production build emits only
  external module scripts; `script-src 'self'` has no nonce, hash, `unsafe-inline` or `unsafe-eval`;
  `dangerouslySetInnerHTML` and `eval`-like calls are lint errors (§12). Inline style is allowed, so
  Radix, sonner and vaul work as shipped and `index.html` is never rewritten. The trade-off is
  recorded: an injection could restyle pages or leak attribute values through CSS to
  `cdn.discordapp.com` (the only image origin besides our own), but never run code; data is reachable
  only through `/api`, and the session cookie is HttpOnly. `img-src` allows Discord's CDN for avatars
  and emoji. The Vite dev server is never behind this CSP: Go doesn't serve its pages. Trusted Types
  are left for later.
- **Request log**: one debug record per request (method, route pattern, status, duration, request
  ID); one info record per state-changing call, sign-in, sign-out and refusal (user ID, route,
  status). Never query strings of `/auth/*`, cookies, tokens or bodies.
- `http.Server`: `ReadHeaderTimeout` 5 s, `ReadTimeout` 15 s, `WriteTimeout` 30 s, `IdleTimeout` 60 s,
  `MaxHeaderBytes` 16 KB, `ErrorLog` bridged to slog.

### 12. Front-end toolchain and code standard

- **Node** pinned to an exact LTS release older than the 7-day hold in `web/.node-version` (26.14.0,
  released 2026-11-30; 26.15.0 came out on 12-07), used by CI (`actions/setup-node`'s
  `node-version-file`) and by the Dockerfile's `node:26.14.0-trixie-slim` stage; a CI step fails if the
  two differ.
- **pnpm** pinned in `web/package.json`'s `packageManager` field as `pnpm@12.27.0` (released 12-04,
  older than the hold), the one place its version is written:
  - *CI*: `pnpm/action-setup` pinned by commit SHA (v6.1.1), with no `version` input, so it installs
    what `packageManager` names; then `pnpm install --frozen-lockfile`.
  - *Docker*: the Node stage copies `web/package.json` first and runs
    `npm install --global --ignore-scripts "$(node -p "require('./package.json').packageManager")"`,
    so the image installs exactly the pinned version from the registry; then `pnpm install
    --frozen-lockfile`.
  - Corepack isn't used (Node 25 stopped shipping it).
  - `pnpm-lock.yaml` is committed. In `pnpm-workspace.yaml`: `allowBuilds` is an empty map, so no
    dependency runs a build script (pnpm 12 ignores the old `onlyBuiltDependencies`); an entry needs a
    comment saying why. `minimumReleaseAge` holds new versions back 7 days.
- **TypeScript** strict: `strict`, `noUncheckedIndexedAccess`, `exactOptionalPropertyTypes`,
  `noImplicitOverride`, `noFallthroughCasesInSwitch`, `verbatimModuleSyntax`; `tsc --noEmit` is part
  of lint (Vite only strips types).
- **Biome** for formatting, import order and lint (`biome ci`), recommended rules plus: no `any`, no
  non-null assertions, no `dangerouslySetInnerHtml`, no `console`, exhaustive hook dependencies,
  floating promises. `web/src/api/gen/` is formatted by its generator and excluded from Biome's
  formatter, not from `tsc`.
- **Tests**: Vitest with Testing Library (`@testing-library/react`, `user-event`) on jsdom. Components
  take the API client from a React context, so tests pass a fake instead of mocking `fetch`; no MSW.
  Playwright end-to-end tests are a later decision.
- **Runtime dependencies**, the whole list for D1: `react`, `react-dom`, `react-router` (client
  routing), `@tanstack/react-query` (server state: caching, refetch after a save, retries), Tailwind
  CSS, and what the shadcn/ui components we copy import (Radix primitives, `class-variance-authority`,
  `clsx`, `tailwind-merge`, `lucide-react`; `sonner` and `vaul` when their components are added).
  shadcn components are source in `web/src/components/ui/`, added with its CLI and reviewed like our
  code; the CLI is not a dependency. No form, state-management or CSS-in-JS library: generated forms
  are simple, and the server validates. Dev dependencies: `vite`, `@vitejs/plugin-react`,
  `@tailwindcss/vite`, `typescript`, `@biomejs/biome`, `vitest`, `jsdom` and the Testing Library
  packages. A new dependency of either kind names its reason in the branch description; a runtime one
  needs the maintainer's yes.
- **API types** (F1): `tygo` at a pinned version (`TYGO_VERSION` in the `Makefile`, `go run`, like
  sqlc), added by the branch that adds the first API type (`d1b-sessions`, for `/api/me`).
  `tygo.yaml` lists each package with API types and reads only its `api.go`, writing
  `web/src/api/gen/<package>.ts`; snowflakes map to `string` (they are JSON strings), `time.Time` to
  `string`, `json.RawMessage` to `unknown`, slices to non-null arrays (§2). Endpoint paths are Go
  constants in the same files, so they arrive in TS too. `make generate` runs sqlc and tygo; `make
  generate-check` also regenerates the TS into a temporary copy and diffs it, needing Go only; it runs
  in CI's lint job and in the pre-commit hook when an `api.go`, `tygo.yaml` or the generated files
  are staged. Generated files are committed and marked `linguist-generated`.
- **Make targets**: `web-install`, `web-lint` (`biome ci` and `tsc --noEmit`), `web-fmt`, `web-test`
  (`vitest run`), `web-build` (into `web/dist`), `dev-web` (§14). `make lint` and `make test` stay
  Go-only, so Go contributors never need Node; `make all` adds the web targets.
- **Pre-commit hook**: when files under `web/` are staged, `biome ci` on them and `tsc --noEmit`; if
  `web/node_modules` is missing it fails, saying to run `make web-install` (or `--no-verify`; CI still
  checks).
- **CI**: a `web` job: `setup-node` from `web/.node-version`, pnpm as above, cached store, install,
  `web-lint`, `web-test`, `web-build`, the Node-version match. The docker job builds the image with the
  Node stage. Go jobs are unchanged apart from the tygo check.
- **Dockerfile**: a first stage `web` (`node:26.14.0-trixie-slim`): copies `web/package.json`, the
  lockfile and the workspace file (a cached layer), installs pnpm and the dependencies, copies the rest
  of `web/`, builds into `/out`. The Go stage copies only what the binary is built from (`go.mod`,
  `go.sum`, `cmd/`, `internal/`), so editing `web/` doesn't invalidate its layers and editing Go
  doesn't rebuild the SPA. The final stage adds `COPY --from=web /out /web`. `.dockerignore` excludes
  `web/node_modules`, `web/dist`, `.git` and the private docs.
- **Dependabot** (`.github/dependabot.yml`), weekly, with a 7-day cooldown: `npm` in `web/` grouped
  into `web-runtime` and `web-dev` (major versions on their own), `gomod`, `github-actions` and
  `docker` (the Node, Go and distroless images) each grouped. Dependabot over Renovate: built into
  GitHub, no app to install, groups and cooldown cover what we need. Pins Dependabot doesn't track
  (`.node-version`, `packageManager`) move by hand, checked against each other in CI.
- `docs/code-standard.md` gains a *Web* section with these rules and those of §11 (no inline script,
  no `dangerouslySetInnerHTML`, GET never changes state, every request through the API client).

### 13. Lifecycle and health

- `dashboard.New(cfg, deps, providers...)` returns the `dashboard` module, registered on the host with
  the others when `DASHBOARD_BASE_URL` is set. Dependencies by consumer interfaces: the pool, the bot's
  REST client (`GetMember`, `GetGuild`), the host's health and the gateway's state (as `status` takes
  them), the `shared` source, the clock, the logger.
- **Jobs**: `serve` listens and serves; when its context ends it calls `Server.Shutdown` with 5 s,
  then `Close`. Request contexts derive from the job's context without its cancellation, so requests
  in flight finish within that budget. A listen or serve failure returns an error and the host
  restarts the job with its backoff (1 s doubling to 1 min). `sweep` runs hourly.
- **Shutdown order** is the host's: the gateway closes first (the dashboard still serves), then
  `Shutdown` cancels the jobs, so the server stops inside the 10 s drain, before `logpost`, the REST
  client and the pool close. `main`'s budgets and compose's 25 s are unchanged.
- **The dashboard never takes the bot's health down.** Its row is OK or Degraded, never Down, so the
  container probe (which fails only on Down rows and the gateway) ignores it. Degraded with a detail:
  not serving (a port in use, a serve failure: the listen error), the web directory not built (§9),
  an audit write failed in the last 5 minutes, a sign-in or access check failed on Discord's side in
  the last 5 minutes (not a refusal). Fields: listen address, web directory, active sessions (a
  bounded count). `/status`, `/api/status` and the error log show it; moderation is never affected.
- **The dashboard doesn't need the gateway**: it serves from `Start`, before the gateway opens, and
  while it is disconnected (§7 uses REST). The process lifetime is unchanged: a gateway that can't
  open at start still ends the process.

### 14. Local development

- `make dev-web` runs the Vite dev server on `127.0.0.1:5173` with `server.proxy` sending `/api` and
  `/auth` to the bot on `127.0.0.1:8080`, keeping the `Host` header. The bot runs with
  `DASHBOARD_BASE_URL=http://localhost:5173`, so the redirect URI, cookies and host check all name the
  Vite origin; both the dev server's callback and the built one (`http://localhost:8080/auth/callback`)
  are registered as redirect URIs on the test application.
- To check the production serving path locally: `make web-build`, then run the bot with
  `DASHBOARD_WEB_DIR=$PWD/web/dist` and `DASHBOARD_BASE_URL=http://localhost:8080`.

### 15. Tests

- **Go unit**: configuration (every base URL rule, defaults); `safeNext` (the cases in §6); the login
  seal (round trip, tampered, expired, another process's key); the cookie rule over every cookie set,
  for `http` and `https` base URLs; headers on each kind of response; host check; CSRF (each of the
  three checks, GET and `Query` handling); the token-exchange cap; `webapi` registration errors
  (including a conflicting pattern turned into an error), admin-only routes, the error envelope, the
  `405`/`404` envelopes under `/api`, nil slices and maps as `[]`/`{}`; the static server against a
  `t.TempDir()` fixture (index, hashed assets, a favicon): cache headers, fallback, `/assets/` miss
  `404`, `/api` never the SPA, `index.html` byte-identical to the file, traversal (`..`, encoded
  `%2e%2e`, a symlink out of the root) refused, a missing directory or index giving `503` and the
  Degraded row, a directory created after start served without restart.
- **Go HTTP end to end** (`httptest`): a fake Discord `httptest.Server` (authorize parameters, the
  token endpoint checking Basic auth, `code`, `redirect_uri` and that the verifier matches the
  challenge, `/users/@me`); the staff check through `discordtest.Rest` (gaining `GetMember`,
  `GetGuild`) and `core.Shared.IsStaff`. Sign-in allowed and refused; state mismatch, expired or
  missing cookie, a cookie from before a restart, `error=access_denied`, the cap; every `/api` route
  signed out; rechecks (5 minutes for reads, 30 s for writes, none forced by `Query`, singleflight
  under concurrent requests, refused deleting sessions, Discord down giving `503`); idle and absolute
  expiry; logout; Admin set from owner and Administrator.
- **Database** (`testdb`): sessions (create, find by hash and guild, touch throttling, expiry, delete
  by user), audit rows (every state-changing route writes one, with status and summary; reads and
  `Query` write none), sweep.
- **Lifecycle**: the module on a real host with `Inline`: serves after `Start`; `Shutdown` finishes a
  slow request in flight within budget, then refuses connections; a port in use gives a Degraded row
  while the rest of the host runs and the probe stays healthy; `-race` on concurrent requests.
- **Web** (Vitest): the API client (CSRF header on unsafe calls, `401` to the sign-in screen, the error
  envelope to typed errors); section discovery (each folder's name, a missing section shown as
  unavailable); the shell (sections from `/api/me`, admin-only entries hidden, sign-out); each sign-in
  outcome's wording.
- **Manual, before D1 is done**: against a test guild and a real application, through `make dev-web`
  and through the built directory: sign in as staff, as an Administrator and as a non-staff member,
  cancel the consent screen, sign out; no CSP violations in the browser console on every screen;
  headers checked with `curl -I`. Steps in `docs/dashboard.md`.

## Consequences

- One place decides HTTP security for every later section: a D2–D7 provider writes endpoints and a
  section folder and gets sign-in, access, admin-only routes, CSRF, headers, errors, audit and logging
  without touching `internal/dashboard` or the shell.
- The repository gains a Node toolchain, confined to `web/`, the web CI job, the Dockerfile's first
  stage and the hook's web branch. Go builds and tests don't need it; the generated TS types are
  checked with Go alone.
- New Go dependencies: `golang.org/x/oauth2` (in the binary), tygo (a tool, run pinned, not in
  `go.mod`). The JS dependencies are listed in §12.
- The image carries `/web` beside the binary; an image without it still runs the bot and the API,
  with the dashboard row Degraded.
- The bot opens a port when the dashboard is on, loopback by default; it never depends on it.
- Two REST calls per access check on the bot's buckets: at most one per staff member per 5 minutes
  while reading, one per 30 s while changing things.
- A Discord outage blocks sign-in and rechecks (fail closed); moderation is unaffected.
- The dashboard depends on `generic-staff`'s `core.Shared.IsStaff`; `d1c-oauth` lands after it.
- On acceptance: ADR 0001's amendment (§Context); `architecture.md` (packages, the Editors layer with
  `dashboard` and `settingsapi`, the `dashboard` row, routes, table owners), `configuration.md` and
  `.env.example`, `development.md` (web setup, `make dev-web`, writing a section), `code-standard.md`
  (*Web*), `.golangci.yml` (`editors-from-main`), `docs/dashboard.md` (signing in, access rules,
  Developer Portal setup, local run, running behind a proxy in general terms).

### Branches (one or two commits each)

1. **`d1a-server`**: `internal/webapi` (contract, typed and raw registrations, admin sub-router, error
   envelope, JSON v2 encoding rules, viewer); `internal/dashboard` without auth: config
   (`DASHBOARD_BASE_URL`, `DASHBOARD_LISTEN`, `DASHBOARD_WEB_DIR`), the module with `serve` and health,
   server timeouts, the mux of §3 with the registration wrapper and the `/api` 404/405 envelopes,
   middleware (recover, headers and CSP, host check, log, timeout, body limit), the static server and
   SPA fallback, provider mounting, the cookie constructor and its rule, and the access gate as a stub
   answering `401` on every `/api` route. Wiring in `main`, depguard rule, docs skeleton. *Done*: the
   Go unit and lifecycle tests for these parts (static server on a temp-dir fixture), a test provider
   mounted and called through `webapi.WithViewer`, `make fmt lint test-db` clean, CI green. No Node.
2. **`d1a-web`**: the `web/` scaffold (Vite, React, TS strict, Tailwind, shadcn init, a one-screen
   app, section discovery), Biome, Vitest with a first test, pnpm and Node pins, Make targets, the
   hook's web branch, the CI `web` job, the Dockerfile `web` stage with the narrowed Go `COPY`,
   `.dockerignore`, Dependabot. *Done*: `web-lint`, `web-test`, `web-build` clean; the built image
   serves the SPA from `/web` with the CSP and no console violations; a `web/` edit leaves the Go
   stage's layers cached (checked by building twice); CI green.
3. **`d1b-sessions`**: migration `00010_dashboard.sql` and its `sqlc.yaml` entry, the session store,
   the audit table and wrapper, idle and absolute expiry, the session middleware, CSRF (the three
   checks), `GET /api/me`, `POST /api/logout`, `GET /api/status`, `sweep`, tygo with
   `generate-check`, the sessions field in health. Access goes through an interface that
   `d1c-oauth` implements; tests create sessions through the store and use a fake checker. *Done*:
   `testdb` store and audit tests, CSRF and session tests, recheck scheduling and singleflight against
   the fake, the owner and generated-code checks (sqlc and tygo), CI green.
4. **`d1c-oauth`**: `golang.org/x/oauth2`; `/auth/login`, `/auth/callback`, the sealed state cookie,
   PKCE, `safeNext`; access through `core.Shared.IsStaff` and its REST inputs, `Viewer.Admin`;
   rechecks; the token-exchange cap; `DASHBOARD_CLIENT_SECRET`. After `generic-staff` merges.
   *Done*: the fake-provider end-to-end tests, a manual sign-in through the scaffold page and `curl`,
   CI green.
5. **`d1d-shell`**: the React shell: typed API client over the generated types (CSRF header, error
   envelope, `401` handling), React Query, the router over the discovered sections, layout and
   navigation from `/api/me` (admin-only entries hidden), the sign-in screen with each outcome,
   sign-out, the status page, an error boundary. *Done*: the Vitest tests of §15, the manual run of
   §15 recorded in the branch description, `docs/dashboard.md` complete, CI green. D1 is done when
   this merges.

### Risks

- **An API route outside the gate.** No public API route exists, providers register only through
  `webapi`, and a test calls every registered `/api` route signed out.
- **XSS in the SPA.** React's escaping, no `dangerouslySetInnerHTML` (lint), a CSP without inline or
  evaluated script, `nosniff`, an HttpOnly cookie. Inline style is the accepted gap (§11).
- **Supply chain.** Small dependency list, lockfile, build scripts off, a 7-day release age and
  Dependabot cooldown, grouped and reviewed updates; nothing from a CDN at run time.
- **Two toolchains.** Node and pnpm pins are checked in CI; Go-only work never needs Node.
- **Drift between Go API types and the SPA.** The generated types are checked in CI; image builds use
  one commit.
- **An audit row lost after a change.** Logged at error and shown as Degraded; the change itself
  stands. Settings keep their own transactional audit.
- **Discord changes PKCE or `prompt=none` behaviour.** Caught by the manual run on upgrades; without
  `prompt=none` users only see the consent screen again.
- **A restart during sign-in** fails that one sign-in (`signin=expired`); the user clicks again.

## Amendments

- 2026-12-12, `d1a-server` review:
  - **Error envelope** (§2): `{"error": {"code", "message", "fields": [{"field", "code",
    "message"}]}}`. `code` is the stable ID the SPA may branch on; `message` is text the server
    renders for the viewer (English until locale selection, ADR 0007) and the SPA shows as it is,
    never rendering server messages itself. `FieldError` gains `Code` and its text goes on the
    wire as `message` (was `msg`); a `core.FieldError` becomes code `invalid_value`. Internal
    errors add `requestId`. A handler's deadline is `503` `timeout`; a client that went away gets
    no answer.
  - **Contract additions** (§2): `webapi` also exports `Collect`, `Section`, `Endpoint` and `Kind`,
    which the dashboard mounts (they bypass the gate until mounted), and `Decode`, `WriteJSON`,
    `WriteError` and the codes. A typed endpoint returns its error and the dashboard writes the
    envelope and logs, so `webapi` has no logger. `RawOpts` gains `Timeout` (request context,
    plus read and write deadlines through `http.ResponseController`); `Raw` accepts only GET, HEAD,
    POST, PUT, PATCH and DELETE. `Get` routes answer `HEAD`. A top-level `null` body is `400`.
  - **Request path** (§11): under `/api` the timeout and body limit are per route (a per-route
    override can't widen an outer limit); a path the mux would redirect is a `404` envelope; a
    panic after a partial write drops the connection. Error pages (static 4xx, `421`, `503`) are
    `no-store`.
  - **Static files** (§9): routes are judged on the path with empty and `.` segments removed, so
    escaped forms (`/%2e/api/…`) behave like the clean ones. Files other than `/assets/` carry an
    `ETag` of size and modification time and no `Last-Modified`, so a rollback never gets a `304`.
    The not-built page reads "Dashboard not built." without the directory; the health row names
    it.
