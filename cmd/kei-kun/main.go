// Command kei-kun runs the Discord bot for one server (GUILD_ID): it reads the process configuration, loads the
// settings from the database (ADR 0004), builds the modules and runs them on the host (ADR
// 0003). `kei-kun healthcheck` probes a running bot instead (the container's healthcheck), and
// `kei-kun settings` shows and changes the stored settings (settingscli.go).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hazptr/kei-kun/internal/antispam"
	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/gwext"
	"github.com/hazptr/kei-kun/internal/healthcheck"
	"github.com/hazptr/kei-kun/internal/host"
	"github.com/hazptr/kei-kun/internal/logpost"
	"github.com/hazptr/kei-kun/internal/mod"
	"github.com/hazptr/kei-kun/internal/modlog"
	"github.com/hazptr/kei-kun/internal/settings"
	"github.com/hazptr/kei-kun/internal/status"
)

// Intents: GuildMembers, MessageContent are privileged (portal toggles); GuildModeration
// carries bans and audit log entries.
const intents = gateway.IntentGuilds |
	gateway.IntentGuildMembers |
	gateway.IntentGuildMessages |
	gateway.IntentMessageContent |
	gateway.IntentGuildModeration

// Shutdown budgets. Compose's stop_grace_period (25 s) covers them all: the host's drain plus
// 15 s for the rest.
const (
	gatewayCloseTimeout = 5 * time.Second
	drainTimeout        = 10 * time.Second
	postsCloseTimeout   = 5 * time.Second
	restCloseTimeout    = 2 * time.Second
)

// Exit statuses of the subcommands; settingscli's are the same.
const (
	exitOK     = 0
	exitFailed = 1 // it ran and failed
	exitUsage  = 2 // the command line doesn't parse
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := command(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr, time.Now())
		stop()
		os.Exit(code)
	}
	if err := run(); err != nil {
		// run installs the configured logger as the default; before that (bad config) this is
		// Go's built-in one. Either way the default is the right place for the last line.
		slog.Error("fatal", slog.Any("err", err)) //nolint:sloglint // see above

		os.Exit(1)
	}
}

// command runs the subcommand args name and returns the exit status: 0 done, 1 failed, 2 a
// command line that doesn't parse. healthcheck writes its result to out, failures included (the
// probe's output is what Docker keeps); settings writes failures to errOut.
func command(ctx context.Context, args []string, get func(string) string, out, errOut io.Writer, now time.Time,
) int {
	switch args[0] {
	case "settings":
		return settingsCommand(ctx, args[1:], get, out, errOut)
	case "healthcheck":
		r := &envReader{get: get}
		path := r.healthFile()
		if err := errors.Join(r.errs...); err != nil {
			_, _ = fmt.Fprintf(out, "unhealthy: %v\n", err) // the exit status is the result
			return exitFailed
		}
		if err := healthcheck.Check(path, now); err != nil {
			_, _ = fmt.Fprintf(out, "unhealthy: %v\n", err) // the exit status is the result
			return exitFailed
		}
		_, _ = fmt.Fprintln(out, "healthy") // the exit status is the result
		return exitOK
	default:
		_, _ = fmt.Fprintf(errOut, "unknown command %q (commands: healthcheck, settings)\n", args[0]) // the exit status is the result
		return exitUsage
	}
}

func run() error {
	cfg, err := loadConfigFromEnv()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := newLogger(cfg)
	slog.SetDefault(log)
	log.Info("starting", slog.String("version", version), slog.String("disgo", disgo.Version),
		slog.Uint64("guild", uint64(cfg.GuildID)))
	// A report left by the previous run must not count while this one starts. Failing that only
	// costs the probe (the job can't write there either, so it reads stale); the bot runs on.
	if clearErr := healthcheck.Clear(cfg.HealthFile); clearErr != nil {
		log.Warn("clear health report", slog.Any("err", clearErr))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dbCtx, cancel := context.WithTimeout(ctx, time.Minute)
	pool, err := db.Open(dbCtx, cfg.DatabaseURL)
	cancel()
	if err != nil {
		return err
	}
	defer pool.Close()
	if migErr := db.Migrate(ctx, pool, log); migErr != nil {
		return migErr
	}
	set, err := loadSettings(ctx, settings.NewRegistry(pool, cfg.GuildID, log), os.Getenv, log)
	if err != nil {
		return err
	}

	client, err := newClient(cfg, log)
	if err != nil {
		return err
	}
	h, posts, err := buildHost(cfg, set, pool, client, client.Gateway, log)
	if err != nil {
		return err
	}
	client.AddEventListeners(h)
	if err := h.Start(ctx); err != nil {
		return fmt.Errorf("start host: %w", err)
	}
	defer shutdown(closers{gateway: client.Gateway, host: h, posts: posts, rest: client.Rest, pool: pool}, log)

	if err := connect(ctx, client, h, cfg.GuildID); err != nil {
		if ctx.Err() != nil { // stopped while connecting: a requested stop, not a failure
			stop()
			log.Info("shutting down")
			return nil
		}
		return err
	}

	log.Info("running")
	<-ctx.Done()
	stop() // from here a second signal kills the process
	log.Info("shutting down")
	return nil
}

// connect registers the host's commands for the guild and opens the gateway.
func connect(ctx context.Context, client *bot.Client, h *host.Host, guildID snowflake.ID) error {
	if err := handler.SyncCommands(client, h.Commands(), []snowflake.ID{guildID}, rest.WithCtx(ctx)); err != nil {
		return fmt.Errorf("register commands: %w", err)
	}
	if err := client.OpenGateway(ctx); err != nil {
		return fmt.Errorf("open gateway: %w", err)
	}
	return nil
}

// gatewayState is what status and healthcheck read from the client's gateway.
type gatewayState interface {
	Latency() time.Duration
	Status() gateway.Status
}

// buildHost builds the services and modules and registers them on a host, which run then adds
// as the client's only event listener. A module whose settings (its own group or shared) are
// invalid in the database isn't built: settings.Unavailable stands in for it, Down with the
// problems, and it is left out of the chain.
func buildHost(cfg Config, set botSettings, pool *pgxpool.Pool, client *bot.Client, gw gatewayState,
	log *slog.Logger,
) (*host.Host, *logpost.Poster, error) {
	posts := logpost.New(client.Rest, time.Now, log)
	mods := []core.Module{posts}
	var chain []core.Trigger
	// With shared invalid the modules that open or show cases are down, so cs posts nothing.
	cs := cases.NewService(pool, orEmpty(set.shared.src), posts, log)
	if p := slices.Concat(set.shared.problems, set.modlog.problems); len(p) > 0 {
		mods = append(mods, settings.Unavailable("modlog", p))
	} else {
		mods = append(mods, modlog.New(set.modlog.src, set.shared.src, pool, posts, client.Caches, client.Rest, client,
			time.Now, log))
	}
	if p := slices.Concat(set.shared.problems, set.antispam.problems); len(p) > 0 {
		mods = append(mods, settings.Unavailable("antispam", p))
	} else {
		as := antispam.New(set.antispam.src, set.shared.src, pool, cs, client.Rest, client.Caches,
			client, posts, time.Now, log)
		mods = append(mods, as)
		chain = append(chain, as)
	}
	if p := set.shared.problems; len(p) > 0 {
		mods = append(mods, settings.Unavailable("mod", p))
	} else {
		mods = append(mods, mod.New(pool, cs, set.shared.src, client.Caches, log))
	}

	h := host.New(host.Config{GuildID: cfg.GuildID, Intents: intents}, log)
	// /status stays up with an invalid shared group: then only the owner and Administrators are
	// staff, so the problem can still be seen.
	st := status.New(version, time.Now(), h, gw, orEmpty(set.shared.src), client.Caches)
	hc := healthcheck.New(cfg.HealthFile, h, gw, time.Now, log)
	if err := h.Register(append(mods, st, hc)...); err != nil {
		return nil, nil, fmt.Errorf("register modules: %w", err)
	}
	if err := h.Chain(chain...); err != nil {
		return nil, nil, fmt.Errorf("chain: %w", err)
	}
	return h, posts, nil
}

// orEmpty is src, or the empty shared group (no staff roles, every log off) when shared is
// invalid and src is nil.
func orEmpty(src core.Source[core.Shared]) core.Source[core.Shared] {
	if src == nil {
		return core.Fixed(core.Shared{})
	}
	return src
}

// The closers shutdown needs, in the order it calls them.
type (
	gatewayCloser interface{ Close(ctx context.Context) }
	drainer       interface {
		Shutdown(ctx context.Context) error
	}
	postsCloser interface {
		Close(ctx context.Context) error
	}
	restCloser interface{ Close(ctx context.Context) }
	poolCloser interface{ Close() }
)

type closers struct {
	gateway gatewayCloser // the client's gateway
	host    drainer       // host.Host
	posts   postsCloser   // logpost.Poster
	rest    restCloser    // the client's REST client
	pool    poolCloser    // the database pool
}

// shutdown stops in order: the gateway (no new events), the host (drains the modules within
// drainTimeout), the log posts the modules left (including those posted while draining), the
// REST client they went out on, then the pool. Each step has its own budget: the signal context
// has already ended.
func shutdown(c closers, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), gatewayCloseTimeout)
	c.gateway.Close(ctx)
	cancel()

	ctx, cancel = context.WithTimeout(context.Background(), drainTimeout)
	if err := c.host.Shutdown(ctx); err != nil {
		log.ErrorContext(ctx, "shut down host", slog.Any("err", err))
	}
	cancel()

	ctx, cancel = context.WithTimeout(context.Background(), postsCloseTimeout)
	if err := c.posts.Close(ctx); err != nil {
		log.ErrorContext(ctx, "close log posts", slog.Any("err", err))
	}
	cancel()

	ctx, cancel = context.WithTimeout(context.Background(), restCloseTimeout)
	c.rest.Close(ctx)
	cancel()
	c.pool.Close() // run's deferred Close, for the paths before the host started, is then a no-op
	log.Info("stopped")
}

// newClient builds the disgo client with our intents, caches and gateway handlers. Events run
// synchronously on the gateway loop: the host, added later as the only listener, queues them
// without blocking.
func newClient(cfg Config, log *slog.Logger) (*bot.Client, error) {
	client, err := disgo.New(cfg.Token,
		bot.WithLogger(log),
		bot.WithGatewayConfigOpts(gateway.WithIntents(intents)),
		// Members are chunked so leave and nick/role logs have the old state. Messages use
		// our own Postgres cache instead of disgo's.
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagRoles, cache.FlagMembers)),
		bot.WithMemberChunkingFilter(bot.MemberChunkingFilterIncludeGuildIDs(cfg.GuildID)),
		bot.WithEventManagerConfigOpts(bot.WithGatewayHandlers(gwext.Handlers())),
	)
	if err != nil {
		return nil, fmt.Errorf("build client: %w", err)
	}
	if client.Gateway == nil {
		return nil, errors.New("build client: no gateway")
	}
	return client, nil
}

func newLogger(cfg Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}
