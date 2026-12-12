# Dashboard

The staff dashboard is a web app served by the bot's own process: a JSON API in Go and a
single-page app built into a directory of the image
([ADR 0006](adr/0006-dashboard-web-foundation.md)). It is being built in slices; this page grows
with them.

Status: the server runs (headers, host check, static files, the API's routing and error envelope).
Signing in comes next, so every API route answers `401` for now.

## Turning it on

Set `DASHBOARD_BASE_URL` to the origin users open ([configuration.md](configuration.md#dashboard)).
Unset, the bot opens no port. Locally:

```sh
DASHBOARD_BASE_URL=http://localhost:8080 DASHBOARD_WEB_DIR=$PWD/web/dist ./kei-kun
```

Published, the bot listens on the compose network (`DASHBOARD_LISTEN=:8080`) behind a
TLS-terminating reverse proxy, with an `https` base URL. The proxy must pass the public `Host`
through: any other host is refused with `421`. The server reads no `X-Forwarded-*` headers.

## What it serves

| Path | What |
|---|---|
| `/api/…` | The JSON API: every route needs a signed-in staff member. Failures use one envelope, `{"error": {"code", "message", "fields": [{"field", "code", "message"}]}}`: `code` is stable, `message` is text rendered by the server (English for now), shown by the app as it is. Internal errors add a request ID. |
| `/auth/login`, `/auth/callback` | Discord sign-in (not available yet). |
| anything else | The built app from `DASHBOARD_WEB_DIR`. Paths that aren't files get `index.html`, so the app's own router takes them. |

Every response the dashboard writes carries a Content Security Policy without inline script,
`nosniff`, frame and referrer restrictions, and HSTS with an `https` base URL (the HTTP server's
own answers to malformed requests don't). API, sign-in and error responses are never cached; hashed
files under `/assets/` are cached for a year; `index.html` and other files are revalidated by
`ETag`.

## Limits

| Limit | Default | Per route |
|---|---|---|
| Request body | 64 KB (`413` `too_large`) | `RawOpts.BodyLimit` |
| Request context | 15 s (`503` `timeout` when a handler returns the deadline) | `RawOpts.Timeout` |
| Reading the request | 15 s (`http.Server` `ReadTimeout`; headers 5 s, at most 16 KB) | `RawOpts.Timeout` |
| Writing the response | 30 s (`http.Server` `WriteTimeout`) | `RawOpts.Timeout` plus 5 s |
| Shutdown | 5 s for requests in flight, then their connections close | none |

A `Raw` route with its own timeout gets its connection's read and write deadlines moved through
`http.ResponseController`, so a long download or import isn't cut at the server's limits. Its
handler may stream: the writer it gets supports `Flush` (`http.Flusher` or
`http.ResponseController`). A panic after part of a response is out drops the connection, so a
client never takes a truncated response for a complete one.

## Health and failures

The `dashboard` row in `/status` is OK or Degraded, never Down, so the dashboard never takes the
bot's health check down and moderation never depends on it. It is Degraded when:

- it isn't serving: the port is in use or the server failed (the bot retries with backoff);
- the app isn't built: `DASHBOARD_WEB_DIR` has no `index.html` (the row names the directory). The
  API still runs and every page answers `503` "Dashboard not built." A build placed there later is
  served without a restart.

Its fields are the listen address and the web directory.

## Adding a section

A section is a `webapi.Provider` (`internal/webapi`): a name (`[a-z0-9-]`), a title, and `API`,
which registers endpoints with `webapi.Get`, `Query`, `Post`, `Patch`, `Delete` or `Raw`, on
`r.Admin()` for those only the server owner and Administrators may use. They mount under
`/api/m/<name>/`. Handlers return a value (sent as JSON) or an error: a `*webapi.Error` is shown as
it is (status, code, message, per-field problems), anything else is a logged `500`. `Get` routes
answer `HEAD` too. Request bodies
are decoded refusing unknown fields; responses write empty lists as `[]`, never `null`. Providers
are listed in `buildHost` (`cmd/kei-kun/main.go`), in navigation order.

Handlers are tested directly: `httptest.NewRequestWithContext` with `webapi.WithViewer` for the
signed-in member, no server or Discord.
