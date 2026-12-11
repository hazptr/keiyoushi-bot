// Package antispam runs the honeypot channel and the cross-channel duplicate detector, as the
// first step of the message chain.
package antispam

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/db"
	"github.com/hazptr/kei-kun/internal/discordfmt"
	"github.com/hazptr/kei-kun/internal/logpost"
)

// Settings are anti-spam's settings.
type Settings struct {
	Shadow bool // log what would happen, act on nothing

	HoneypotChannel    snowflake.ID
	HoneypotAction     Action
	HoneypotDeleteSpan time.Duration // message history deleted with the ban

	Dup           DupConfig
	DupMinTextLen int
	DupTimeout    time.Duration
	AlertRoleID   snowflake.ID // pinged on duplicate alerts; optional
}

// Validate reports values Discord or the detector can't work with. Until settings have keys of
// their own (D0), the messages name the environment variables they come from.
func (s Settings) Validate() error {
	var errs []error
	if s.HoneypotDeleteSpan < 0 || s.HoneypotDeleteSpan > 7*24*time.Hour {
		errs = append(errs, errors.New("HONEYPOT_DELETE_MESSAGES must be between 0 and 168h"))
	}
	if s.DupTimeout < time.Second || s.DupTimeout > 28*24*time.Hour {
		errs = append(errs, errors.New("DUPLICATE_TIMEOUT must be between 1s and 672h (Discord's limit)"))
	}
	if s.Dup.Channels < 2 {
		errs = append(errs, errors.New("DUPLICATE_CHANNELS must be at least 2"))
	}
	return errors.Join(errs...)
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

// Module is anti-spam: the first step of the message chain.
type Module struct {
	settings core.Source[Settings]
	shared   core.Source[core.Shared]
	db       db.DBTX
	cases    caseCreator
	rest     discordREST
	caches   guildCache
	self     identity
	posts    poster
	now      func() time.Time
	log      *slog.Logger

	mu     sync.Mutex
	dup    *Detector // rebuilt when the duplicate settings change
	dupCfg DupConfig
}

var (
	_ core.Trigger  = (*Module)(nil)
	_ core.Limited  = (*Module)(nil)
	_ core.Reporter = (*Module)(nil)
)

// New returns the module. now is the clock.
func New(settings core.Source[Settings], shared core.Source[core.Shared], q db.DBTX, cs caseCreator,
	r discordREST, caches guildCache, self identity, posts poster, now func() time.Time, log *slog.Logger,
) *Module {
	return &Module{
		settings: settings, shared: shared, db: q, cases: cs, rest: r, caches: caches, self: self, posts: posts,
		now: now, log: log.With(slog.String("module", "antispam")),
	}
}

// Name implements core.Module.
func (s *Module) Name() string { return "antispam" }

// Limits implements core.Limited: a ban can wait on Discord's rate limit, so each message gets
// a minute.
func (s *Module) Limits() core.Limits { return core.Limits{Timeout: time.Minute} }

// Health implements core.Reporter: the mode it runs in.
func (s *Module) Health(context.Context) core.Health {
	mode := "live"
	if s.settings.Current().Shadow {
		mode = "shadow (only logs)"
	}
	return core.Health{Fields: []core.Field{{Name: "mode", Value: mode}}}
}

// detector returns the duplicate detector for cfg, starting a new one when cfg changed.
func (s *Module) detector(cfg DupConfig) *Detector {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dup == nil || s.dupCfg != cfg {
		s.dup, s.dupCfg = NewDetector(cfg), cfg
	}
	return s.dup
}

// OnMessage implements core.Trigger: both checks on a new message. A message acted on is
// dropped from the chain; in shadow mode nothing is. Failures don't stop later steps; they are
// returned together.
func (s *Module) OnMessage(ctx context.Context, msg *core.Message) (core.Verdict, error) {
	cfg := s.settings.Current()
	acted, err := s.check(ctx, cfg, msg.Event)
	if acted && !cfg.Shadow {
		return core.Drop, err
	}
	return core.Pass, err
}

// check runs the honeypot and the duplicate detector and reports whether either fired.
func (s *Module) check(ctx context.Context, cfg Settings, e *events.GuildMessageCreate) (bool, error) {
	shared := s.shared.Current()
	author := s.author(e.GuildID, e.Message, shared.StaffRoles)
	if author.Exempt() {
		return false, nil
	}
	if act := HoneypotDecision(cfg.HoneypotChannel, e.ChannelID, author, cfg.HoneypotAction); act != ActionNone {
		return true, s.honeypot(ctx, cfg, shared, e.GuildID, e.Message, act)
	}

	infos := make([]AttachmentInfo, len(e.Message.Attachments))
	for i := range e.Message.Attachments {
		infos[i] = attachmentInfo(&e.Message.Attachments[i])
	}
	v := s.detector(cfg.Dup).Observe(Post{
		UserID:    e.Message.Author.ID,
		ChannelID: e.ChannelID,
		MessageID: e.MessageID,
		Keys:      MessageKeys(e.Message.Content, infos, cfg.DupMinTextLen),
		At:        e.MessageID.Time(),
	})
	if v.Triggered {
		return true, s.duplicates(ctx, cfg, shared, e.GuildID, e.Message, v)
	}
	return false, nil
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

func (s *Module) author(guildID snowflake.ID, m discord.Message, staffRoles []snowflake.ID) Author {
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
	a.Staff = IsStaff(roles, staffRoles, perms)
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

func (s *Module) honeypot(ctx context.Context, cfg Settings, shared core.Shared, guildID snowflake.ID,
	m discord.Message, act Action,
) error {
	reason := "Honeypot: posted in the honeypot channel"
	hit := honeypotHit{
		GuildID: guildID, UserID: m.Author.ID, UserTag: m.Author.Username, ChannelID: m.ChannelID,
		MessageID: m.ID, Content: m.Content, Attachments: attachmentsOf(m), Action: string(act), Shadow: cfg.Shadow,
	}
	log := s.log.With(slog.Uint64("user", uint64(m.Author.ID)), slog.String("action", string(act)), slog.Bool("shadow", cfg.Shadow))

	var errs []error
	if !cfg.Shadow {
		var err error
		hit.CaseID, hit.Error, err = s.honeypotAct(ctx, cfg, guildID, m, act, reason)
		errs = append(errs, err)
	}
	log.InfoContext(ctx, "honeypot hit", slog.String("content", m.Content))
	if err := recordHoneypotHit(ctx, s.db, hit); err != nil {
		errs = append(errs, err)
	}

	title := map[Action]string{ActionBan: "Honeypot: banned", ActionSoftban: "Honeypot: softbanned"}[act]
	color := discordfmt.ColorRed
	if cfg.Shadow {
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
		WithTimestamp(s.now())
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
	s.alert(ctx, shared.Logs.Mod, e, 0)
	return errors.Join(errs...)
}

// honeypotAct bans (or softbans) the author and opens a case. It returns the case ID (0 if
// none was created), the text of the Discord error that stopped the action ("" on success),
// as the hit and the alert show it, and the errors met.
func (s *Module) honeypotAct(ctx context.Context, cfg Settings, guildID snowflake.ID, m discord.Message, act Action,
	reason string,
) (caseID int64, errText string, err error) {
	if err = s.rest.AddBan(guildID, m.Author.ID, cfg.HoneypotDeleteSpan, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
		return 0, err.Error(), fmt.Errorf("honeypot %s of %d: ban: %w", act, m.Author.ID, err)
	}
	if act == ActionSoftban {
		if err = s.rest.DeleteBan(guildID, m.Author.ID, rest.WithReason("Honeypot softban: lift ban"), rest.WithCtx(ctx)); err != nil {
			return 0, err.Error(), fmt.Errorf("honeypot softban of %d: lift ban: %w", m.Author.ID, err)
		}
	}
	c, err := s.cases.Create(ctx, s.db, cases.New{
		GuildID: guildID, Action: string(act), TargetID: m.Author.ID, ModeratorID: s.self.ID(),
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
func (s *Module) duplicates(ctx context.Context, cfg Settings, shared core.Shared, guildID snowflake.ID,
	m discord.Message, v Verdict,
) error {
	log := s.log.With(slog.Uint64("user", uint64(m.Author.ID)), slog.Int("channels", len(v.Channels)),
		slog.Int("messages", len(v.Messages)), slog.Bool("shadow", cfg.Shadow))
	reason := fmt.Sprintf("Anti-spam: same message in %d channels within %s", len(v.Channels), cfg.Dup.Window)
	var (
		errTexts []string
		caseErr  error
	)
	if !cfg.Shadow {
		until := s.now().Add(cfg.DupTimeout)
		if _, err := s.rest.UpdateMember(guildID, m.Author.ID, discord.MemberUpdate{
			CommunicationDisabledUntil: omit.New(&until),
		}, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
			errTexts = append(errTexts, "timeout: "+err.Error())
		} else if _, cerr := s.cases.Create(ctx, s.db, cases.New{
			GuildID: guildID, Action: "timeout", TargetID: m.Author.ID, ModeratorID: s.self.ID(),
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
	if cfg.Shadow {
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
		AddField("Timeout", cfg.DupTimeout.String(), true).
		WithTimestamp(s.now())
	if len(errTexts) > 0 {
		e = e.AddField("Errors", discordfmt.Truncate(strings.Join(errTexts, "\n"), 1024), false)
	}
	var ping snowflake.ID
	if !cfg.Shadow {
		ping = cfg.AlertRoleID
	}
	s.alert(ctx, shared.Logs.Mod, e, ping)
	return caseErr
}

// alert posts e to the mod log, pinging role unless it is zero.
func (s *Module) alert(ctx context.Context, channelID snowflake.ID, e discord.Embed, role snowflake.ID) {
	p := logpost.Post{Embeds: []discord.Embed{e}}
	if role != 0 {
		p.Content = fmt.Sprintf("<@&%d>", role)
		p.AllowedMentions = &discord.AllowedMentions{Roles: []snowflake.ID{role}}
	}
	s.posts.Enqueue(ctx, channelID, p)
}
