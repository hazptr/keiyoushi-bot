// Command bot runs the keiyoushi Discord bot.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/antispam"
	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/discordfmt"
	"github.com/hazptr/kei-kun/internal/gwext"
	"github.com/hazptr/kei-kun/internal/logpost"
	"github.com/hazptr/kei-kun/internal/modlog"
)

// Intents: GuildMembers, MessageContent are privileged (portal toggles); GuildModeration
// carries bans and audit log entries.
const intents = gateway.IntentGuilds |
	gateway.IntentGuildMembers |
	gateway.IntentGuildMessages |
	gateway.IntentMessageContent |
	gateway.IntentGuildModeration

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(); err != nil {
		// run installs the configured logger as the default; before that (bad config) this is
		// Go's built-in one. Either way the default is the right place for the last line.
		slog.Error("fatal", slog.Any("err", err)) //nolint:sloglint // see above

		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfigFromEnv()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := newLogger(cfg)
	slog.SetDefault(log)
	log.Info("starting", slog.String("version", version), slog.String("disgo", disgo.Version), slog.Bool("shadow", cfg.Shadow),
		slog.Uint64("guild", uint64(cfg.GuildID)), slog.String("log_channels", cfg.Logs.String()))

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

	started := time.Now()
	router := handler.New()
	client, err := newClient(cfg, log, router)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client.Close(closeCtx)
		log.Info("disconnected")
	}()

	posts := logpost.New(client.Rest, log)
	ml := modlog.New(modlog.Config{
		GuildID:         cfg.GuildID,
		Channels:        cfg.Logs,
		IgnoredChannels: cfg.LogIgnored,
		CacheTTL:        cfg.CacheTTL,
	}, pool, posts, client.Caches, client, log)
	as := antispam.New(antispam.Config{
		GuildID:            cfg.GuildID,
		Shadow:             cfg.Shadow,
		StaffRoles:         cfg.StaffRoles,
		HoneypotChannel:    cfg.HoneypotChannel,
		HoneypotAction:     cfg.HoneypotAction,
		HoneypotDeleteSpan: cfg.HoneypotDeleteSpan,
		Dup:                antispam.DupConfig{Channels: cfg.DupChannels, Window: cfg.DupWindow},
		DupMinTextLen:      cfg.DupMinTextLen,
		DupTimeout:         cfg.DupTimeout,
		AlertChannel:       cfg.Logs.Mod,
		AlertRoleID:        cfg.AlertRole,
	}, pool, cases.NewService(), client.Rest, client.Caches, client, posts, log)
	router.SlashCommand("/status", statusCommand(cfg, ml, started))
	client.AddEventListeners(ml, as)

	if err := handler.SyncCommands(client, commands(), []snowflake.ID{cfg.GuildID}); err != nil {
		return fmt.Errorf("register commands: %w", err)
	}
	if err := client.OpenGateway(ctx); err != nil {
		return fmt.Errorf("open gateway: %w", err)
	}

	// Deferred after pool.Close, so it runs first: the purge job stops before the pool closes.
	var jobs sync.WaitGroup
	defer jobs.Wait()
	jobs.Go(func() { ml.RunPurge(ctx, time.Hour) })

	log.Info("running")
	<-ctx.Done()
	log.Info("shutting down")
	return nil
}

// newClient builds the disgo client with our intents, caches and gateway handlers.
func newClient(cfg Config, log *slog.Logger, listeners ...bot.EventListener) (*bot.Client, error) {
	client, err := disgo.New(cfg.Token,
		bot.WithLogger(log),
		bot.WithGatewayConfigOpts(gateway.WithIntents(intents)),
		// Members are chunked so leave and nick/role logs have the old state. Messages use
		// our own Postgres cache instead of disgo's.
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagRoles, cache.FlagMembers)),
		bot.WithMemberChunkingFilter(bot.MemberChunkingFilterIncludeGuildIDs(cfg.GuildID)),
		bot.WithEventManagerConfigOpts(
			bot.WithGatewayHandlers(gwext.Handlers()),
			bot.WithAsyncEventsEnabled(),
		),
		bot.WithEventListeners(listeners...),
	)
	if err != nil {
		return nil, fmt.Errorf("build client: %w", err)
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

const staffPerms = discord.PermissionManageMessages

// commands are the slash commands registered for the guild.
func commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name:                     "status",
			Description:              "Show the bot's status",
			DefaultMemberPermissions: omit.NewPtr(staffPerms),
			Contexts:                 []discord.InteractionContextType{discord.InteractionContextTypeGuild},
		},
	}
}

// cacheCounter counts cached messages (modlog.Service).
type cacheCounter interface {
	CachedCount(ctx context.Context) (int64, error)
}

func statusCommand(cfg Config, counter cacheCounter, started time.Time) handler.SlashCommandHandler {
	return func(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		dbState := "ok"
		cached, err := counter.CachedCount(e.Ctx)
		if err != nil {
			dbState = "error: " + err.Error()
			if errors.Is(err, context.DeadlineExceeded) {
				dbState = "timeout"
			}
		}
		mode := "live"
		if cfg.Shadow {
			mode = "shadow (anti-spam only logs)"
		}
		embed := discord.NewEmbed().
			WithTitle("kei-kun "+version).
			WithColor(discordfmt.ColorBlue).
			AddField("Mode", mode, true).
			AddField("Up since", discordfmt.Relative(started), true).
			AddField("Database", dbState, true).
			AddField("Cached messages", fmt.Sprint(cached), true).
			AddField("Gateway ping", e.Client().Gateway.Latency().Round(time.Millisecond).String(), true) //nolint:forbidigo // /status becomes a module in 0b-modules
		return e.CreateMessage(discord.NewMessageCreate().WithEmbeds(embed).WithEphemeral(true))
	}
}
