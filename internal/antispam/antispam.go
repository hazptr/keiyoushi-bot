// Package antispam runs the honeypot channel and the cross-channel duplicate detector.
package antispam

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/keiyoushi-bot/internal/modlog"
	"github.com/hazptr/keiyoushi-bot/internal/store"
)

// Config configures anti-spam.
type Config struct {
	GuildID    snowflake.ID
	Shadow     bool // log what would happen, act on nothing
	StaffRoles []snowflake.ID

	HoneypotChannel    snowflake.ID
	HoneypotAction     Action
	HoneypotDeleteSpan time.Duration // message history deleted with the ban

	Dup           DupConfig
	DupMinTextLen int
	DupTimeout    time.Duration
	AlertChannel  snowflake.ID // mod log channel
	AlertRoleID   snowflake.ID // pinged on duplicate alerts; optional
}

// Service is the anti-spam event listener.
type Service struct {
	cfg   Config
	store *store.Store
	log   *slog.Logger
	dup   *Detector
}

// New returns a Service.
func New(cfg Config, st *store.Store, log *slog.Logger) *Service {
	return &Service{cfg: cfg, store: st, log: log.With(slog.String("module", "antispam")), dup: NewDetector(cfg.Dup)}
}

// OnEvent implements bot.EventListener.
func (s *Service) OnEvent(ev bot.Event) {
	e, ok := ev.(*events.GuildMessageCreate)
	if !ok || e.GuildID != s.cfg.GuildID {
		return
	}
	author := s.author(e.Client(), e.GuildID, e.Message)
	if author.Exempt() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if act := HoneypotDecision(s.cfg.HoneypotChannel, e.ChannelID, author, s.cfg.HoneypotAction); act != ActionNone {
		s.honeypot(ctx, e.Client(), e.Message, act)
		return
	}

	infos := make([]AttachmentInfo, len(e.Message.Attachments))
	for i := range e.Message.Attachments {
		infos[i] = attachmentInfo(&e.Message.Attachments[i])
	}
	v := s.dup.Observe(Post{
		UserID:    e.Message.Author.ID,
		ChannelID: e.ChannelID,
		MessageID: e.MessageID,
		Keys:      MessageKeys(e.Message.Content, infos, s.cfg.DupMinTextLen),
		At:        e.MessageID.Time(),
	})
	if v.Triggered {
		s.duplicates(ctx, e.Client(), e.Message, v)
	}
}

func attachmentInfo(a *discord.Attachment) AttachmentInfo {
	info := AttachmentInfo{Size: a.Size, Filename: a.Filename, Placeholder: a.Placeholder}
	if a.ContentType != nil {
		info.ContentType = *a.ContentType
	}
	if a.Width != nil {
		info.Width = *a.Width
	}
	if a.Height != nil {
		info.Height = *a.Height
	}
	return info
}

func (s *Service) author(c *bot.Client, guildID snowflake.ID, m discord.Message) Author {
	a := Author{
		Bot:    m.Author.Bot || m.Author.System || m.WebhookID != nil,
		System: m.Type.System(),
	}
	if g, ok := c.Caches.Guild(guildID); ok && g.OwnerID == m.Author.ID {
		a.IsOwner = true
	}
	var roles []snowflake.ID
	var perms discord.Permissions
	if m.Member != nil {
		member := *m.Member
		member.User = m.Author
		member.GuildID = guildID
		roles = member.RoleIDs
		perms = c.Caches.MemberPermissions(member)
	}
	a.Staff = IsStaff(roles, s.cfg.StaffRoles, perms)
	return a
}

func attachmentsOf(m discord.Message) []store.Attachment {
	out := make([]store.Attachment, len(m.Attachments))
	for i := range m.Attachments {
		a := &m.Attachments[i]
		out[i] = store.Attachment{ID: a.ID, Filename: a.Filename, URL: a.URL, Size: a.Size}
	}
	return out
}

func (s *Service) honeypot(ctx context.Context, c *bot.Client, m discord.Message, act Action) {
	reason := "Honeypot: posted in the honeypot channel"
	hit := store.HoneypotHit{
		GuildID: s.cfg.GuildID, UserID: m.Author.ID, UserTag: m.Author.Username, ChannelID: m.ChannelID,
		MessageID: m.ID, Content: m.Content, Attachments: attachmentsOf(m), Action: string(act), Shadow: s.cfg.Shadow,
	}
	log := s.log.With(slog.Uint64("user", uint64(m.Author.ID)), slog.String("action", string(act)), slog.Bool("shadow", s.cfg.Shadow))

	if !s.cfg.Shadow {
		hit.CaseID, hit.Error = s.honeypotAct(ctx, c, m, act, reason, log)
	}
	log.InfoContext(ctx, "honeypot hit", slog.String("content", m.Content))
	if err := s.store.RecordHoneypotHit(ctx, hit); err != nil {
		log.ErrorContext(ctx, "record honeypot hit", slog.Any("err", err))
	}

	title := map[Action]string{ActionBan: "Honeypot: banned", ActionSoftban: "Honeypot: softbanned"}[act]
	color := modlog.ColorRed
	if s.cfg.Shadow {
		title = "[shadow] Honeypot: would " + string(act)
		color = modlog.ColorGrey
	} else if hit.Error != "" {
		title = "Honeypot: " + string(act) + " FAILED"
	}
	e := discord.NewEmbed().
		WithTitle(title).
		WithColor(color).
		WithDescription(fmt.Sprintf("<@%d> %s (`%d`) in <#%d>\n%s", m.Author.ID, m.Author.Username, m.Author.ID, m.ChannelID,
			modlog.Quote(m.Content, 3500))).
		WithTimestamp(time.Now())
	if len(m.Attachments) > 0 {
		var b strings.Builder
		for i := range m.Attachments {
			fmt.Fprintf(&b, "%s %s\n", m.Attachments[i].Filename, m.Attachments[i].URL)
		}
		e = e.AddField("Attachments", modlog.Truncate(b.String(), 1024), false)
	}
	if hit.Error != "" {
		e = e.AddField("Error", modlog.Truncate(hit.Error, 1024), false)
	}
	s.alert(ctx, c, e, "")
}

// honeypotAct bans (or softbans) the author and opens a case. It returns the case ID (0 if
// none was created) and the text of the error that stopped the action ("" on success).
func (s *Service) honeypotAct(ctx context.Context, c *bot.Client, m discord.Message, act Action, reason string,
	log *slog.Logger,
) (caseID int64, errText string) {
	err := c.Rest.AddBan(s.cfg.GuildID, m.Author.ID, s.cfg.HoneypotDeleteSpan, rest.WithReason(reason), rest.WithCtx(ctx))
	if err == nil && act == ActionSoftban {
		err = c.Rest.DeleteBan(s.cfg.GuildID, m.Author.ID, rest.WithReason("Honeypot softban: lift ban"), rest.WithCtx(ctx))
	}
	if err != nil {
		log.ErrorContext(ctx, "honeypot action failed", slog.Any("err", err))
		return 0, err.Error()
	}
	caseID, _, err = s.store.CreateCase(ctx, store.Case{
		GuildID: s.cfg.GuildID, Action: string(act), TargetID: m.Author.ID, ModeratorID: c.ID(),
		Reason: reason, Source: "antispam", Extra: map[string]any{"honeypot_message_id": m.ID.String()},
	})
	if err != nil {
		log.ErrorContext(ctx, "create case", slog.Any("err", err))
	}
	return caseID, ""
}

func (s *Service) duplicates(ctx context.Context, c *bot.Client, m discord.Message, v Verdict) {
	log := s.log.With(slog.Uint64("user", uint64(m.Author.ID)), slog.Int("channels", len(v.Channels)),
		slog.Int("messages", len(v.Messages)), slog.Bool("shadow", s.cfg.Shadow))
	reason := fmt.Sprintf("Anti-spam: same message in %d channels within %s", len(v.Channels), s.cfg.Dup.Window)
	var errs []string
	if !s.cfg.Shadow {
		until := time.Now().Add(s.cfg.DupTimeout)
		if _, err := c.Rest.UpdateMember(s.cfg.GuildID, m.Author.ID, discord.MemberUpdate{
			CommunicationDisabledUntil: omit.New(&until),
		}, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
			errs = append(errs, "timeout: "+err.Error())
		} else if _, _, err := s.store.CreateCase(ctx, store.Case{
			GuildID: s.cfg.GuildID, Action: "timeout", TargetID: m.Author.ID, ModeratorID: c.ID(),
			Reason: reason, Source: "antispam", ExpiresAt: &until,
		}); err != nil {
			log.ErrorContext(ctx, "create case", slog.Any("err", err))
		}
		for _, ref := range v.Messages {
			if err := c.Rest.DeleteMessage(ref.ChannelID, ref.MessageID, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
				errs = append(errs, fmt.Sprintf("delete %d: %v", ref.MessageID, err))
			}
		}
	}
	log.InfoContext(ctx, "duplicate spam", slog.String("key", v.Key), slog.Any("errors", errs))

	title := "Anti-spam: cross-channel duplicates, timed out"
	color := modlog.ColorOrange
	if s.cfg.Shadow {
		title = "[shadow] Anti-spam: would time out and delete copies"
		color = modlog.ColorGrey
	}
	var chans strings.Builder
	for _, ch := range v.Channels {
		fmt.Fprintf(&chans, "<#%d> ", ch)
	}
	e := discord.NewEmbed().
		WithTitle(title).
		WithColor(color).
		WithDescription(fmt.Sprintf("<@%d> %s (`%d`)\n%s", m.Author.ID, m.Author.Username, m.Author.ID, modlog.Quote(m.Content, 3000))).
		AddField("Channels", modlog.Truncate(chans.String(), 1024), false).
		AddField("Copies", fmt.Sprint(len(v.Messages)), true).
		AddField("Timeout", s.cfg.DupTimeout.String(), true).
		WithTimestamp(time.Now())
	if len(errs) > 0 {
		e = e.AddField("Errors", modlog.Truncate(strings.Join(errs, "\n"), 1024), false)
	}
	ping := ""
	if s.cfg.AlertRoleID != 0 && !s.cfg.Shadow {
		ping = fmt.Sprintf("<@&%d>", s.cfg.AlertRoleID)
	}
	s.alert(ctx, c, e, ping)
}

func (s *Service) alert(ctx context.Context, c *bot.Client, e discord.Embed, ping string) {
	if s.cfg.AlertChannel == 0 {
		return
	}
	mc := discord.NewMessageCreate().WithEmbeds(e)
	if ping != "" {
		mc.Content = ping
		mc.AllowedMentions = &discord.AllowedMentions{Roles: []snowflake.ID{s.cfg.AlertRoleID}}
	}
	if _, err := modlog.Post(ctx, c.Rest, s.cfg.AlertChannel, mc); err != nil {
		s.log.ErrorContext(ctx, "post alert", slog.Any("err", err))
	}
}
