package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/settings"
	"github.com/hazptr/kei-kun/internal/settingscli"
)

// cliConnectTimeout bounds the CLI's one attempt to reach the database: unlike the bot, it
// doesn't wait for Postgres to come up.
const cliConnectTimeout = 5 * time.Second

// settingsCommand runs `kei-kun settings args…` (internal/settingscli) on the groups of
// settingsList, in the database get's environment names.
func settingsCommand(ctx context.Context, args []string, get func(string) string, out, errOut io.Writer) int {
	open := func(ctx context.Context) ([]settingscli.Editor, func(), error) {
		cfg, err := LoadCLIConfig(get)
		if err != nil {
			return nil, nil, fmt.Errorf("config: %w", err)
		}
		pool, err := db.Connect(ctx, cfg.DatabaseURL, cliConnectTimeout)
		if err != nil {
			return nil, nil, err
		}
		log := slog.New(slog.NewTextHandler(errOut, &slog.HandlerOptions{Level: slog.LevelWarn}))
		eds, err := describeGroups(settings.NewRegistry(pool, cfg.GuildID, log))
		if err != nil {
			pool.Close()
			return nil, nil, err
		}
		return eds, pool.Close, nil
	}
	return settingscli.Run(ctx, args, open, out, errOut)
}

// describeGroups adds every group of settingsList to reg and returns them as editors.
func describeGroups(reg *settings.Registry) ([]settingscli.Editor, error) {
	for _, g := range settingsList(&botSettings{}) {
		if err := g.describe(reg); err != nil {
			return nil, err
		}
	}
	groups := reg.Groups()
	eds := make([]settingscli.Editor, len(groups))
	for i, g := range groups {
		eds[i] = g
	}
	return eds, nil
}
