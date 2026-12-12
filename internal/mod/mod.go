// Package mod holds the moderation commands: /case shows one case, /history a member's cases a
// page at a time. Both are for staff only (core.Shared.IsStaff) and answer ephemerally.
package mod

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/db"
)

// pageSize is how many cases a /history page lists.
const pageSize = 10

// caseReader reads cases (cases.Service).
type caseReader interface {
	Get(ctx context.Context, q db.DBTX, guildID snowflake.ID, number int) (cases.Case, bool, error)
	History(ctx context.Context, q db.DBTX, guildID, targetID snowflake.ID, page, size int) (cases.Page, error)
}

// Module is the moderation commands.
type Module struct {
	db     db.DBTX
	cases  caseReader
	shared core.Source[core.Shared]
	caches core.MemberCache
	log    *slog.Logger
}

var (
	_ core.Commander   = (*Module)(nil)
	_ core.Interactive = (*Module)(nil)
)

// New returns the module, reading cases through cs on q (the pool). shared and caches answer the
// staff rule (core.Shared.IsStaff, core.MemberFromCache).
func New(q db.DBTX, cs caseReader, shared core.Source[core.Shared], caches core.MemberCache, log *slog.Logger) *Module {
	return &Module{db: q, cases: cs, shared: shared, caches: caches, log: log.With(slog.String("module", "mod"))}
}

// Name implements core.Module.
func (m *Module) Name() string { return "mod" }

// Commands implements core.Commander: /case and /history. Discord shows them to everyone in the
// guild; the handlers answer staff only.
func (m *Module) Commands() []core.Command {
	guildOnly := []discord.InteractionContextType{discord.InteractionContextTypeGuild}
	minNumber := 1
	return []core.Command{
		{
			Create: discord.SlashCommandCreate{
				Name:        cmdCase,
				Description: cmdCaseDesc,
				Contexts:    guildOnly,
				Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionInt{
					Name: optNumber, Description: optNumberDesc, Required: true, MinValue: &minNumber,
				}},
			},
			Mount: func(r handler.Router) { r.SlashCommand("/case", m.slashCase) },
		},
		{
			Create: discord.SlashCommandCreate{
				Name:        cmdHistory,
				Description: cmdHistoryDesc,
				Contexts:    guildOnly,
				Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionUser{
					Name: optMember, Description: optMemberDesc, Required: true,
				}},
			},
			Mount: func(r handler.Router) { r.SlashCommand("/history", m.slashHistory) },
		},
	}
}

// Components implements core.Interactive: the /history page buttons, custom ID
// "/mod/history/<user>/<page>".
func (m *Module) Components(r handler.Router) {
	r.ButtonComponent("/history/{user}/{page}", m.historyPage)
}

// slashCase answers /case <number>: the case's embed, or that there is no such case. One bounded
// database read comes before the answer, so it doesn't defer.
func (m *Module) slashCase(data discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID, ok, err := m.staff(e.GuildID(), e.Member())
	if err != nil {
		return fmt.Errorf("/case: %w", err)
	}
	if !ok {
		return answer(e.CreateMessage, ephemeral(msgNotStaff), "refuse /case")
	}
	number := data.Int(optNumber)
	c, found, err := m.cases.Get(e.Ctx, m.db, guildID, number)
	if err != nil {
		return fmt.Errorf("/case %d: %w", number, err)
	}
	if !found {
		return answer(e.CreateMessage, ephemeral(msgCaseNotFound(number)), "answer /case")
	}
	return answer(e.CreateMessage, discord.NewMessageCreate().WithEmbeds(cases.PostEmbeds(c)...).WithEphemeral(true),
		"answer /case")
}

// slashHistory answers /history <member> with the first page of the member's cases.
func (m *Module) slashHistory(data discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID, ok, err := m.staff(e.GuildID(), e.Member())
	if err != nil {
		return fmt.Errorf("/history: %w", err)
	}
	if !ok {
		return answer(e.CreateMessage, ephemeral(msgNotStaff), "refuse /history")
	}
	target := data.Snowflake(optMember)
	view, err := m.history(e.Ctx, guildID, target, 1)
	if err != nil {
		return err
	}
	mc := discord.NewMessageCreate().WithEmbeds(view.Embeds...).WithComponents(view.Components...).WithEphemeral(true)
	return answer(e.CreateMessage, mc, "answer /history")
}

// historyPage turns the /history message to another page. The staff rule is checked again: the
// ephemeral message outlives a member's staff role, so a member demoted since could still press
// its buttons.
func (m *Module) historyPage(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	guildID, ok, err := m.staff(e.GuildID(), e.Member())
	if err != nil {
		return fmt.Errorf("/history page: %w", err)
	}
	if !ok {
		return answer(e.CreateMessage, ephemeral(msgNotStaff), "refuse /history page")
	}
	target, err := snowflake.Parse(e.Vars["user"])
	if err != nil {
		return fmt.Errorf("/history page: user %q: %w", e.Vars["user"], err)
	}
	page, err := parsePage(e.Vars["page"])
	if err != nil {
		return fmt.Errorf("/history page: %w", err)
	}
	view, err := m.history(e.Ctx, guildID, target, page)
	if err != nil {
		return err
	}
	mu := discord.NewMessageUpdate().WithEmbeds(view.Embeds...).WithComponents(view.Components...)
	if err := e.UpdateMessage(mu); err != nil {
		return fmt.Errorf("answer /history page: %w", err)
	}
	return nil
}

// history reads page (from 1) of the member's cases and builds its message; a page past the
// last shows the last.
func (m *Module) history(ctx context.Context, guildID, target snowflake.ID, page int) (HistoryView, error) {
	p, err := m.cases.History(ctx, m.db, guildID, target, page, pageSize)
	if err != nil {
		return HistoryView{}, fmt.Errorf("/history of %d: %w", target, err)
	}
	return History(target, p), nil
}

// parsePage reads a page number from a custom ID: a positive decimal, any size (one too large
// for an int is a page past the last).
func parsePage(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if errors.Is(err, strconv.ErrRange) && s != "" && s[0] != '-' {
		return math.MaxInt, nil
	}
	if err != nil || n < 1 {
		return 0, fmt.Errorf("page %q is not a page number", s)
	}
	return n, nil
}

// staff applies the staff rule to the member who used an interaction and returns the guild. An
// interaction outside a guild is refused; a member the cache can't answer the rule for is an
// error (the host answers it), never let through.
func (m *Module) staff(guildID *snowflake.ID, member *discord.ResolvedMember) (snowflake.ID, bool, error) {
	if guildID == nil || member == nil {
		return 0, false, nil
	}
	mem, err := core.MemberFromCache(m.caches, *guildID, member.User.ID, &member.Member)
	if err != nil {
		return 0, false, fmt.Errorf("staff check: %w", err)
	}
	return *guildID, m.shared.Current().IsStaff(mem), nil
}

func ephemeral(content string) discord.MessageCreate {
	return discord.NewMessageCreate().WithContent(content).WithEphemeral(true).
		WithAllowedMentions(&discord.AllowedMentions{})
}

// answer sends mc with send (the event's CreateMessage), wrapping a failure with what.
func answer(send func(discord.MessageCreate, ...rest.RequestOpt) error, mc discord.MessageCreate, what string) error {
	if err := send(mc); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}
