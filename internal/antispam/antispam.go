// Package antispam runs the honeypot channel and the cross-channel duplicate detector.
package antispam

import (
	"context"
	"errors"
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

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/discordfmt"
	"github.com/hazptr/kei-kun/internal/logpost"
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

// discordREST is what anti-spam does on Discord (the client's REST API).
type discordREST interface {
	AddBan(guildID, userID snowflake.ID, deleteSpan time.Duration, opts ...rest.RequestOpt) error
	DeleteBan(guildID, userID snowflake.ID, opts ...rest.RequestOpt) error
	UpdateMember(guildID, userID snowflake.ID, mu discord.MemberUpdate, opts ...rest.RequestOpt) (*discord.Member, error)
	DeleteMessage(channelID, messageID snowflake.ID, opts ...rest.RequestOpt) error
}

// guildCache answers the staff check (the client's caches). Guild owner and role permissions
// aren't changed by the events anti-spam handles, so reading them later is safe.
type guildCache interface {
	Guild(guildID snowflake.ID) (discord.CacheGuild, bool)
	MemberPermissions(member discord.Member) discord.Permissions
}

// identity is the bot's own user ID (the client); it is 0 until READY, so read it per use.
type identity interface {
	ID() snowflake.ID
}

// caseCreator opens moderation cases (cases.Service).
type caseCreator interface {
	Create(ctx context.Context, q db.DBTX, c cases.New) (cases.Case, error)
}

// poster posts alerts (logpost.Poster).
type poster interface {
	Enqueue(ctx context.Context, channelID snowflake.ID, p logpost.Post)
}

// Service is the anti-spam event listener.
type Service struct {
	cfg    Config
	db     db.DBTX
	cases  caseCreator
	rest   discordREST
	caches guildCache
	self   identity
	posts  poster
	log    *slog.Logger
	dup    *Detector
}

// New returns a Service.
func New(cfg Config, q db.DBTX, cs caseCreator, r discordREST, caches guildCache, self identity, posts poster,
	log *slog.Logger,
) *Service {
	return &Service{
		cfg: cfg, db: q, cases: cs, rest: r, caches: caches, self: self, posts: posts,
		log: log.With(slog.String("module", "antispam")), dup: NewDetector(cfg.Dup),
	}
}

// OnEvent implements bot.EventListener.
func (s *Service) OnEvent(ev bot.Event) {
	e, ok := ev.(*events.GuildMessageCreate)
	if !ok || e.GuildID != s.cfg.GuildID {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.onMessage(ctx, e); err != nil {
		s.log.ErrorContext(ctx, "handle message", slog.Uint64("message", uint64(e.MessageID)), slog.Any("err", err))
	}
}

// onMessage runs both checks on a new message. Failures don't stop later steps; they are
// returned together.
func (s *Service) onMessage(ctx context.Context, e *events.GuildMessageCreate) error {
	author := s.author(e.GuildID, e.Message)
	if author.Exempt() {
		return nil
	}
	if act := HoneypotDecision(s.cfg.HoneypotChannel, e.ChannelID, author, s.cfg.HoneypotAction); act != ActionNone {
		return s.honeypot(ctx, e.Message, act)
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
		return s.duplicates(ctx, e.Message, v)
	}
	return nil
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

func (s *Service) author(guildID snowflake.ID, m discord.Message) Author {
	a := Author{
		Bot:    m.Author.Bot || m.Author.System || m.WebhookID != nil,
		System: m.Type.System(),
	}
	if g, ok := s.caches.Guild(guildID); ok && g.OwnerID == m.Author.ID {
		a.IsOwner = true
	}
	var roles []snowflake.ID
	var perms discord.Permissions
	if m.Member != nil {
		member := *m.Member
		member.User = m.Author
		member.GuildID = guildID
		roles = member.RoleIDs
		perms = s.caches.MemberPermissions(member)
	}
	a.Staff = IsStaff(roles, s.cfg.StaffRoles, perms)
	return a
}

func attachmentsOf(m discord.Message) []hitAttachment {
	out := make([]hitAttachment, len(m.Attachments))
	for i := range m.Attachments {
		a := &m.Attachments[i]
		out[i] = hitAttachment{ID: a.ID, Filename: a.Filename, URL: a.URL, Size: a.Size}
	}
	return out
}

func (s *Service) honeypot(ctx context.Context, m discord.Message, act Action) error {
	reason := "Honeypot: posted in the honeypot channel"
	hit := honeypotHit{
		GuildID: s.cfg.GuildID, UserID: m.Author.ID, UserTag: m.Author.Username, ChannelID: m.ChannelID,
		MessageID: m.ID, Content: m.Content, Attachments: attachmentsOf(m), Action: string(act), Shadow: s.cfg.Shadow,
	}
	log := s.log.With(slog.Uint64("user", uint64(m.Author.ID)), slog.String("action", string(act)), slog.Bool("shadow", s.cfg.Shadow))

	var errs []error
	if !s.cfg.Shadow {
		var err error
		hit.CaseID, hit.Error, err = s.honeypotAct(ctx, m, act, reason)
		errs = append(errs, err)
	}
	log.InfoContext(ctx, "honeypot hit", slog.String("content", m.Content))
	if err := recordHoneypotHit(ctx, s.db, hit); err != nil {
		errs = append(errs, err)
	}

	title := map[Action]string{ActionBan: "Honeypot: banned", ActionSoftban: "Honeypot: softbanned"}[act]
	color := discordfmt.ColorRed
	if s.cfg.Shadow {
		title = "[shadow] Honeypot: would " + string(act)
		color = discordfmt.ColorGrey
	} else if hit.Error != "" {
		title = "Honeypot: " + string(act) + " FAILED"
	}
	e := discord.NewEmbed().
		WithTitle(title).
		WithColor(color).
		WithDescription(fmt.Sprintf("<@%d> %s (`%d`) in <#%d>\n%s", m.Author.ID, m.Author.Username, m.Author.ID, m.ChannelID,
			discordfmt.Quote(m.Content, 3500))).
		WithTimestamp(time.Now())
	if len(m.Attachments) > 0 {
		var b strings.Builder
		for i := range m.Attachments {
			fmt.Fprintf(&b, "%s %s\n", m.Attachments[i].Filename, m.Attachments[i].URL)
		}
		e = e.AddField("Attachments", discordfmt.Truncate(b.String(), 1024), false)
	}
	if hit.Error != "" {
		e = e.AddField("Error", discordfmt.Truncate(hit.Error, 1024), false)
	}
	s.alert(ctx, e, "")
	return errors.Join(errs...)
}

// honeypotAct bans (or softbans) the author and opens a case. It returns the case ID (0 if
// none was created), the text of the Discord error that stopped the action ("" on success),
// as the hit and the alert show it, and the errors met.
func (s *Service) honeypotAct(ctx context.Context, m discord.Message, act Action, reason string,
) (caseID int64, errText string, err error) {
	if err = s.rest.AddBan(s.cfg.GuildID, m.Author.ID, s.cfg.HoneypotDeleteSpan, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
		return 0, err.Error(), fmt.Errorf("honeypot %s of %d: ban: %w", act, m.Author.ID, err)
	}
	if act == ActionSoftban {
		if err = s.rest.DeleteBan(s.cfg.GuildID, m.Author.ID, rest.WithReason("Honeypot softban: lift ban"), rest.WithCtx(ctx)); err != nil {
			return 0, err.Error(), fmt.Errorf("honeypot softban of %d: lift ban: %w", m.Author.ID, err)
		}
	}
	c, err := s.cases.Create(ctx, s.db, cases.New{
		GuildID: s.cfg.GuildID, Action: string(act), TargetID: m.Author.ID, ModeratorID: s.self.ID(),
		Reason: reason, Source: "antispam", Extra: map[string]any{"honeypot_message_id": m.ID.String()},
	})
	if err != nil {
		return 0, "", fmt.Errorf("honeypot %s of %d: %w", act, m.Author.ID, err)
	}
	return c.ID, "", nil
}

// duplicates times the author out, deletes the copies and alerts. A failed timeout or delete
// is Discord refusing (permissions, hierarchy, a message already gone): moderators see it in the
// alert's Errors field, so it isn't an error of the bot. It returns only what is: the case insert.
func (s *Service) duplicates(ctx context.Context, m discord.Message, v Verdict) error {
	log := s.log.With(slog.Uint64("user", uint64(m.Author.ID)), slog.Int("channels", len(v.Channels)),
		slog.Int("messages", len(v.Messages)), slog.Bool("shadow", s.cfg.Shadow))
	reason := fmt.Sprintf("Anti-spam: same message in %d channels within %s", len(v.Channels), s.cfg.Dup.Window)
	var (
		errTexts []string
		caseErr  error
	)
	if !s.cfg.Shadow {
		until := time.Now().Add(s.cfg.DupTimeout)
		if _, err := s.rest.UpdateMember(s.cfg.GuildID, m.Author.ID, discord.MemberUpdate{
			CommunicationDisabledUntil: omit.New(&until),
		}, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
			errTexts = append(errTexts, "timeout: "+err.Error())
		} else if _, cerr := s.cases.Create(ctx, s.db, cases.New{
			GuildID: s.cfg.GuildID, Action: "timeout", TargetID: m.Author.ID, ModeratorID: s.self.ID(),
			Reason: reason, Source: "antispam", ExpiresAt: &until,
		}); cerr != nil {
			caseErr = fmt.Errorf("duplicate spam of %d: %w", m.Author.ID, cerr)
		}
		for _, ref := range v.Messages {
			if err := s.rest.DeleteMessage(ref.ChannelID, ref.MessageID, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
				errTexts = append(errTexts, fmt.Sprintf("delete %d: %v", ref.MessageID, err))
			}
		}
	}
	log.InfoContext(ctx, "duplicate spam", slog.String("key", v.Key), slog.Any("errors", errTexts))

	title := "Anti-spam: cross-channel duplicates, timed out"
	color := discordfmt.ColorOrange
	if s.cfg.Shadow {
		title = "[shadow] Anti-spam: would time out and delete copies"
		color = discordfmt.ColorGrey
	}
	var chans strings.Builder
	for _, ch := range v.Channels {
		fmt.Fprintf(&chans, "<#%d> ", ch)
	}
	e := discord.NewEmbed().
		WithTitle(title).
		WithColor(color).
		WithDescription(fmt.Sprintf("<@%d> %s (`%d`)\n%s", m.Author.ID, m.Author.Username, m.Author.ID, discordfmt.Quote(m.Content, 3000))).
		AddField("Channels", discordfmt.Truncate(chans.String(), 1024), false).
		AddField("Copies", fmt.Sprint(len(v.Messages)), true).
		AddField("Timeout", s.cfg.DupTimeout.String(), true).
		WithTimestamp(time.Now())
	if len(errTexts) > 0 {
		e = e.AddField("Errors", discordfmt.Truncate(strings.Join(errTexts, "\n"), 1024), false)
	}
	ping := ""
	if s.cfg.AlertRoleID != 0 && !s.cfg.Shadow {
		ping = fmt.Sprintf("<@&%d>", s.cfg.AlertRoleID)
	}
	s.alert(ctx, e, ping)
	return caseErr
}

func (s *Service) alert(ctx context.Context, e discord.Embed, ping string) {
	p := logpost.Post{Embeds: []discord.Embed{e}}
	if ping != "" {
		p.Content = ping
		p.AllowedMentions = &discord.AllowedMentions{Roles: []snowflake.ID{s.cfg.AlertRoleID}}
	}
	s.posts.Enqueue(ctx, s.cfg.AlertChannel, p)
}
