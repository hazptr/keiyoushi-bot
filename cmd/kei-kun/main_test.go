package main

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
	"github.com/hazptr/kei-kun/internal/host"
	"github.com/hazptr/kei-kun/internal/logpost"
	"github.com/hazptr/kei-kun/internal/settings"
	"github.com/hazptr/kei-kun/internal/testdb"
)

// readyGateway is a connected gateway for status and healthcheck.
type readyGateway struct{}

func (readyGateway) Latency() time.Duration { return 40 * time.Millisecond }
func (readyGateway) Status() gateway.Status { return gateway.StatusReady }

// TestCommand runs the healthcheck subcommand against reports a bot would leave.
func TestCommand(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		args   []string
		report string // "" = no report file
		code   int
		out    string
	}{
		{"healthy", []string{"healthcheck"}, `{"at":"2026-12-11T11:59:50Z","gateway":"Ready"}`, 0, "healthy\n"},
		{"no report", []string{"healthcheck"}, "", 1, "unhealthy: no health report (starting or stopped)\n"},
		{"stale", []string{"healthcheck"}, `{"at":"2026-12-11T11:58:00Z","gateway":"Ready"}`, 1, "unhealthy: health report stale: 2m0s old\n"},
		{"gateway down", []string{"healthcheck"}, `{"at":"2026-12-11T11:59:50Z","gateway":"Disconnected"}`, 1, "unhealthy: gateway: Disconnected\n"},
		{"relative health file", []string{"healthcheck"}, "", 1, "unhealthy: HEALTH_FILE \"rel\": want an absolute path\n"},
		{"unknown", []string{"serve"}, "", 2, "unknown command \"serve\" (commands: healthcheck, settings)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "health.json")
			if tt.report != "" {
				if err := os.WriteFile(path, []byte(tt.report), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out, errOut strings.Builder
			if tt.name == "relative health file" {
				path = "rel"
			}
			code := command(t.Context(), tt.args, env(map[string]string{"HEALTH_FILE": path}), &out, &errOut, now)
			// healthcheck answers on stdout, failures included (the probe's output is what Docker
			// keeps); an unknown command is a usage error on stderr.
			wantOut, wantErr := tt.out, ""
			if tt.code == 2 {
				wantOut, wantErr = "", tt.out
			}
			if code != tt.code || out.String() != wantOut || errOut.String() != wantErr {
				t.Errorf("command = %d, %q, %q; want %d, %q, %q", code, out.String(), errOut.String(), tt.code, wantOut, wantErr)
			}
		})
	}
}

// errorCounter is a slog handler counting error-level records.
type errorCounter struct {
	mu   sync.Mutex
	errs []string
}

func (l *errorCounter) Enabled(context.Context, slog.Level) bool { return true }

func (l *errorCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		l.mu.Lock()
		l.errs = append(l.errs, r.Message)
		l.mu.Unlock()
	}
	return nil
}

func (l *errorCounter) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *errorCounter) WithGroup(string) slog.Handler      { return l }

func (l *errorCounter) errors() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.errs)
}

// stopHost shuts the host down and closes the posts, as shutdown does.
func stopHost(tb testing.TB, h *host.Host, posts *logpost.Poster) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(tb.Context()), 30*time.Second)
	defer cancel()
	if err := h.Shutdown(ctx); err != nil {
		tb.Errorf("Shutdown = %v", err)
	}
	if err := posts.Close(ctx); err != nil {
		tb.Errorf("Close = %v", err)
	}
}

// TestBuildHost checks the wiring: every module registers with the intents the client asks
// for, the chain covers every trigger, and the host starts, runs its jobs and stops without an
// error record.
func TestBuildHost(t *testing.T) {
	t.Parallel()
	cfg, err := LoadConfig(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	logs := &errorCounter{}
	cfg.HealthFile = filepath.Join(t.TempDir(), "health.json")
	h, posts, err := buildHost(cfg, defaultSettings(), testdb.Pool(t), discordtest.Client(&discordtest.Rest{}),
		readyGateway{}, slog.New(logs))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if cmds := h.Commands(); len(cmds) != 1 || cmds[0].CommandName() != "status" {
		t.Errorf("commands = %+v, want /status", cmds)
	}
	rows := h.Health(t.Context())
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Module)
		if row.Health.State != core.StateOK {
			t.Errorf("%s: %+v", row.Module, row.Health)
		}
	}
	if want := []string{"logpost", "modlog", "antispam", "status", "healthcheck", "chain", "router"}; !slices.Equal(names, want) {
		t.Errorf("health rows = %v, want %v", names, want)
	}
	stopHost(t, h, posts)
	if _, err := os.Stat(cfg.HealthFile); !os.IsNotExist(err) {
		t.Errorf("health report left after shutdown (stat: %v)", err)
	}
	if errs := logs.errors(); len(errs) != 0 {
		t.Errorf("error records: %q", errs)
	}
}

// TestBuildHostDashboard: with DASHBOARD_BASE_URL set, the dashboard is registered after the
// other modules and its row is never Down (here Degraded: no built SPA in the directory).
func TestBuildHostDashboard(t *testing.T) {
	t.Parallel()
	m := base()
	m["DASHBOARD_BASE_URL"] = "http://localhost:8080"
	m["DASHBOARD_LISTEN"] = "127.0.0.1:0"
	m["DASHBOARD_WEB_DIR"] = t.TempDir()
	cfg, err := LoadConfig(env(m))
	if err != nil {
		t.Fatal(err)
	}
	cfg.HealthFile = filepath.Join(t.TempDir(), "health.json")
	h, posts, err := buildHost(cfg, defaultSettings(), testdb.Pool(t), discordtest.Client(&discordtest.Rest{}),
		readyGateway{}, slog.New(&errorCounter{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := h.Health(t.Context())
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Module)
		if row.Module == "dashboard" && row.Health.State == core.StateDown {
			t.Errorf("dashboard down: %+v", row.Health)
		}
	}
	if want := []string{"logpost", "modlog", "antispam", "status", "healthcheck", "dashboard", "chain", "router"}; !slices.Equal(names, want) {
		t.Errorf("health rows = %v, want %v", names, want)
	}
	stopHost(t, h, posts)
}

// TestModulesThroughHost drives the real modlog and antispam modules through the host main
// builds, with settings seeded from the environment and real shards and the logpost job: a
// honeypot message bans and alerts, and a deleted message is logged with its cached text.
func TestModulesThroughHost(t *testing.T) {
	t.Parallel()
	const (
		honeypot = snowflake.ID(1215000000000000040)
		chat     = snowflake.ID(1215000000000000041)
		messages = snowflake.ID(1215000000000000051)
		mod      = snowflake.ID(1215000000000000054)
		user     = snowflake.ID(1215000000000000020)
	)
	m := base()
	maps.Copy(m, map[string]string{
		"GUILD_ID": discordtest.GuildID.String(), "SHADOW_MODE": "false", "HONEYPOT_CHANNEL_ID": honeypot.String(),
		"LOG_CHANNEL_MESSAGES": messages.String(), "LOG_CHANNEL_MOD": mod.String(),
	})
	cfg, err := LoadConfig(env(m))
	if err != nil {
		t.Fatal(err)
	}
	r := &discordtest.Rest{}
	c := discordtest.Client(r)
	c.Caches.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: discordtest.GuildID}}) // the staff check needs it
	logs := &errorCounter{}
	cfg.HealthFile = filepath.Join(t.TempDir(), "health.json")
	pool := testdb.Pool(t)
	set, err := loadSettings(t.Context(), settings.NewRegistry(pool, cfg.GuildID, slog.New(logs)), env(m), slog.New(logs))
	if err != nil {
		t.Fatal(err)
	}
	h, posts, err := buildHost(cfg, set, pool, c, readyGateway{}, slog.New(logs))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	author := discord.User{ID: user, Username: "someone"}
	h.OnEvent(discordtest.GuildMessage(c, discord.Message{ID: snowflake.New(at), ChannelID: chat, Content: "hello", Author: author}))
	h.OnEvent(discordtest.GuildMessageDelete(c, discordtest.GuildID, chat, snowflake.New(at)))
	h.OnEvent(discordtest.GuildMessage(c, discord.Message{
		ID: snowflake.New(at.Add(time.Second)), ChannelID: honeypot, Content: "spam", Author: author,
	}))
	stopHost(t, h, posts)

	var bans []discordtest.Call
	for _, call := range r.Calls() {
		if call.Method == discordtest.MethodAddBan {
			bans = append(bans, call)
		}
	}
	if len(bans) != 1 || bans[0].UserID != user {
		t.Errorf("bans = %+v, want the honeypot author", bans)
	}
	got := map[snowflake.ID][]string{}
	for _, call := range r.Created() {
		for _, e := range call.Message.Embeds {
			got[call.ChannelID] = append(got[call.ChannelID], e.Title)
		}
	}
	want := map[snowflake.ID][]string{messages: {"Message deleted"}, mod: {"Honeypot: banned"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("posts = %v, want %v", got, want)
	}
	if errs := logs.errors(); len(errs) != 0 {
		t.Errorf("error records: %q", errs)
	}
}

// order records the shutdown steps and the log posts sent, in order.
type order struct {
	mu    sync.Mutex
	steps []string
}

func (o *order) add(step string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.steps = append(o.steps, step)
}

func (o *order) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.steps)
}

type gatewayStep struct {
	o      *order
	closed chan struct{}
}

func (g gatewayStep) Close(context.Context) {
	g.o.add("gateway")
	close(g.closed)
}

type hostStep struct {
	o *order
	h *host.Host
}

func (s hostStep) Shutdown(ctx context.Context) error {
	s.o.add("host")
	return s.h.Shutdown(ctx)
}

type postsStep struct {
	o *order
	p *logpost.Poster
}

func (s postsStep) Close(ctx context.Context) error {
	s.o.add("logpost")
	return s.p.Close(ctx)
}

type restStep struct{ o *order }

func (s restStep) Close(context.Context) { s.o.add("rest") }

type poolStep struct{ o *order }

func (s poolStep) Close() { s.o.add("pool") }

// sender records each log message sent as a step.
type sender struct {
	*discordtest.Rest
	o *order
}

func (s sender) CreateMessage(channelID snowflake.ID, mc discord.MessageCreate, opts ...rest.RequestOpt,
) (*discord.Message, error) {
	s.o.add("post " + mc.Content)
	return s.Rest.CreateMessage(channelID, mc, opts...)
}

// drainPoster is a module whose handler waits until the gateway is closed, then posts: a
// handler still running while the host drains.
type drainPoster struct {
	posts   *logpost.Poster
	started chan struct{}
	closed  <-chan struct{}
}

func (d *drainPoster) Name() string { return "drain-poster" }

func (d *drainPoster) Listen(s *core.Subscriptions) {
	core.On(s, nil, func(ctx context.Context, _ *events.GuildMessageCreate) error {
		close(d.started)
		select {
		case <-d.closed:
		case <-ctx.Done():
			return ctx.Err()
		}
		d.posts.Enqueue(ctx, 5, logpost.Post{Content: "while draining"})
		return nil
	})
}

// TestShutdown checks the order of the steps, and that a post a handler makes while the host
// drains is sent by logpost's Close, before the REST client closes.
func TestShutdown(t *testing.T) {
	t.Parallel()
	o := &order{}
	posts := logpost.New(sender{Rest: &discordtest.Rest{}, o: o}, time.Now, slog.New(slog.DiscardHandler))
	closed := make(chan struct{})
	mod := &drainPoster{posts: posts, started: make(chan struct{}), closed: closed}
	h := host.New(host.Config{GuildID: discordtest.GuildID, Intents: gateway.IntentGuildMessages}, slog.New(slog.DiscardHandler))
	if err := h.Register(mod); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := discordtest.Client(&discordtest.Rest{})
	h.OnEvent(discordtest.GuildMessage(c, discord.Message{ID: 1, ChannelID: 2}))
	<-mod.started

	logs := &errorCounter{}
	shutdown(closers{
		gateway: gatewayStep{o: o, closed: closed}, host: hostStep{o: o, h: h}, posts: postsStep{o: o, p: posts},
		rest: restStep{o: o}, pool: poolStep{o: o},
	}, slog.New(logs))

	want := []string{"gateway", "host", "logpost", "post while draining", "rest", "pool"}
	if got := o.get(); !slices.Equal(got, want) {
		t.Errorf("shutdown order = %q, want %q", got, want)
	}
	if errs := logs.errors(); len(errs) != 0 {
		t.Errorf("error records: %q", errs)
	}
}
