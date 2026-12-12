// Package status answers /status: the bot's version, uptime, gateway latency and a line per
// module from the host's health report.
package status

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordfmt"
)

// Discord's limits for one embed: fields, and characters of all its text together.
const (
	maxFields = 25
	maxChars  = 6000
)

// healthReader is the host's health report (host.Host).
type healthReader interface {
	Health(ctx context.Context) []core.ModuleHealth
}

// latency is the gateway's heartbeat latency (the client's gateway).
type latency interface {
	Latency() time.Duration
}

// Module is the status command.
type Module struct {
	version string
	started time.Time
	health  healthReader
	gateway latency
	shared  core.Source[core.Shared]
	caches  core.MemberCache
}

var _ core.Commander = (*Module)(nil)

// New returns the module for the bot's version, started at started. shared and caches answer
// the staff rule (core.Shared.IsStaff, core.MemberFromCache).
func New(version string, started time.Time, h healthReader, gw latency, shared core.Source[core.Shared],
	caches core.MemberCache,
) *Module {
	return &Module{version: version, started: started, health: h, gateway: gw, shared: shared, caches: caches}
}

// Name implements core.Module.
func (m *Module) Name() string { return "status" }

// Commands implements core.Commander: /status. Discord shows it to everyone in the guild; the
// handler answers staff only (core.Shared.IsStaff).
func (m *Module) Commands() []core.Command {
	return []core.Command{{
		Create: discord.SlashCommandCreate{
			Name:        "status",
			Description: "Bot status",
			Contexts:    []discord.InteractionContextType{discord.InteractionContextTypeGuild},
		},
		Mount: func(r handler.Router) { r.SlashCommand("/status", m.slash) },
	}}
}

// slash answers staff only; anyone else gets an ephemeral refusal. For staff it defers first:
// the health report asks every Reporter, each allowed 2 s. A member the cache can't answer the
// staff rule for is an error (the host answers it), never let through.
func (m *Module) slash(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	staff, err := m.isStaff(e)
	if err != nil {
		return err
	}
	if !staff {
		if err := e.CreateMessage(discord.NewMessageCreate().
			WithContent("Not staff.").WithEphemeral(true)); err != nil {
			return fmt.Errorf("refuse /status: %w", err)
		}
		return nil
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return fmt.Errorf("defer /status: %w", err)
	}
	embed := Embed(m.version, m.started, m.gateway.Latency(), m.health.Health(e.Ctx))
	if _, err := e.UpdateInteractionResponse(discord.NewMessageUpdate().WithEmbeds(embed)); err != nil {
		return fmt.Errorf("answer /status: %w", err)
	}
	return nil
}

// isStaff applies the staff rule to the member who ran the command.
func (m *Module) isStaff(e *handler.CommandEvent) (bool, error) {
	guildID, member := e.GuildID(), e.Member()
	if guildID == nil || member == nil {
		return false, nil
	}
	mem, err := core.MemberFromCache(m.caches, *guildID, member.User.ID, &member.Member)
	if err != nil {
		return false, fmt.Errorf("/status staff check: %w", err)
	}
	return m.shared.Current().IsStaff(mem), nil
}

// Embed builds the status embed: version, uptime, gateway ping, then a field per health row,
// as many as fit Discord's limits. The colour is the worst state of any row.
func Embed(version string, started time.Time, ping time.Duration, rows []core.ModuleHealth) discord.Embed {
	worst := core.StateOK
	for i := range rows {
		worst = max(worst, rows[i].Health.State)
	}
	color := map[core.State]int{
		core.StateOK: discordfmt.ColorBlue, core.StateDegraded: discordfmt.ColorOrange, core.StateDown: discordfmt.ColorRed,
	}[worst]
	e := discord.NewEmbed().
		WithTitle("kei-kun "+version).
		WithColor(color).
		AddField("Up since", discordfmt.Relative(started), true).
		AddField("Gateway ping", ping.Round(time.Millisecond).String(), true)
	chars := utf8.RuneCountInString(e.Title)
	for _, f := range e.Fields {
		chars += utf8.RuneCountInString(f.Name) + utf8.RuneCountInString(f.Value)
	}
	for i := range rows {
		value := discordfmt.Truncate(rowText(&rows[i]), 1024)
		chars += utf8.RuneCountInString(rows[i].Module) + utf8.RuneCountInString(value)
		if len(e.Fields) == maxFields || chars > maxChars {
			break
		}
		e = e.AddField(rows[i].Module, value, false)
	}
	return e
}

// stateText is a row's state as /status shows it.
func stateText(s core.State) string {
	switch s {
	case core.StateOK:
		return "OK"
	case core.StateDegraded:
		return "Degraded"
	case core.StateDown:
		return "Down"
	default:
		return "Unknown"
	}
}

// rowText is one row: its state and detail (escaped: it may quote an error), its own fields, and what the host counted (zero
// counts left out).
func rowText(r *core.ModuleHealth) string {
	lines := []string{stateText(r.Health.State)}
	if r.Health.Detail != "" {
		lines[0] += ": " + discordfmt.Escape(r.Health.Detail)
	}
	fields := make([]string, 0, len(r.Health.Fields))
	for _, f := range r.Health.Fields {
		fields = append(fields, f.Name+": "+f.Value)
	}
	if len(fields) > 0 {
		lines = append(lines, strings.Join(fields, " · "))
	}
	var stats []string
	for _, s := range []struct {
		name string
		n    int64
	}{
		{"Handled", r.Host.Handled},
		{"Errors", r.Host.Errors},
		{"Panics", r.Host.Panics},
		{"Queued", r.Host.Queued},
		{"Dropped", r.Host.Dropped},
		{"Discarded", r.Host.Discarded},
		{"Job restarts", r.Host.JobRestarts},
	} {
		if s.n != 0 {
			stats = append(stats, fmt.Sprintf("%s: %d", s.name, s.n))
		}
	}
	if len(stats) > 0 {
		lines = append(lines, strings.Join(stats, " · "))
	}
	return strings.Join(lines, "\n")
}
