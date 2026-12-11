// Package antispam runs the honeypot channel and the cross-channel duplicate detector, as the
// first step of the message chain.
package antispam

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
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

// maxTimeout is the longest timeout anti-spam sets: a minute under Discord's 28 days, so a
// clock running a little ahead of Discord's doesn't get it refused.
const maxTimeout = 28*24*time.Hour - time.Minute

// Validate reports values Discord or the detector can't work with. Until settings have keys of
// their own (D0), the messages name the environment variables they come from.
func (s Settings) Validate() error {
	var errs []error
	switch {
	case s.HoneypotDeleteSpan < 0 || s.HoneypotDeleteSpan > 7*24*time.Hour:
		errs = append(errs, errors.New("HONEYPOT_DELETE_MESSAGES must be between 0 and 168h"))
	case s.HoneypotAction == ActionSoftban && s.HoneypotDeleteSpan == 0:
		errs = append(errs, errors.New("HONEYPOT_DELETE_MESSAGES must be above 0 with HONEYPOT_ACTION=softban "+
			"(a softban that deletes nothing is a kick)"))
	}
	if s.DupTimeout < time.Second || s.DupTimeout > maxTimeout {
		errs = append(errs, errors.New("DUPLICATE_TIMEOUT must be between 1s and 671h59m (a minute under Discord's 28 days)"))
	}
	if s.Dup.Channels < 2 {
		errs = append(errs, errors.New("DUPLICATE_CHANNELS must be at least 2"))
	}
	if s.Dup.Window <= 0 {
		errs = append(errs, errors.New("DUPLICATE_WINDOW must be above 0"))
	}
	if s.DupMinTextLen < 1 {
		errs = append(errs, errors.New("DUPLICATE_MIN_TEXT_LENGTH must be at least 1"))
	}
	return errors.Join(errs...)
}

// discordREST is what anti-spam does on Discord (the client's REST API).
type discordREST interface {
	AddBan(guildID, userID snowflake.ID, deleteSpan time.Duration, opts ...rest.RequestOpt) error
	DeleteBan(guildID, userID snowflake.ID, opts ...rest.RequestOpt) error
	UpdateMember(guildID, userID snowflake.ID, mu discord.MemberUpdate, opts ...rest.RequestOpt) (*discord.Member, error)
	DeleteMessage(channelID, messageID snowflake.ID, opts ...rest.RequestOpt) error
	GetMember(guildID, userID snowflake.ID, opts ...rest.RequestOpt) (*discord.Member, error)
}

// guildCache answers the staff check and the honeypot's threads (the client's caches). Guild
// owner, role permissions and a thread's parent aren't changed by the events anti-spam handles,
// so reading them later is safe. Member is read only for a user-installed app's message, which
// carries no member: the member's roles as they are when the message is handled (fetched when
// the cache lacks them).
type guildCache interface {
	Guild(guildID snowflake.ID) (discord.CacheGuild, bool)
	Member(guildID, userID snowflake.ID) (discord.Member, bool)
	MemberPermissions(member discord.Member) discord.Permissions
	GuildThread(channelID snowflake.ID) (discord.GuildThread, bool)
}

// identity is the bot's own user ID (the client); it is 0 until READY, so read it per use.
type identity interface {
	ID() snowflake.ID
}

// caseService opens moderation cases and records where they were logged (cases.Service).
type caseService interface {
	Create(ctx context.Context, q db.DBTX, c cases.New) (cases.Case, error)
	SetLogMessage(ctx context.Context, q db.DBTX, caseID int64, channelID, messageID snowflake.ID) error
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
	cases    caseService
	rest     discordREST
	caches   guildCache
	self     identity
	posts    poster
	now      func() time.Time
	log      *slog.Logger

	recent *recent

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
func New(settings core.Source[Settings], shared core.Source[core.Shared], q db.DBTX, cs caseService,
	r discordREST, caches guildCache, self identity, posts poster, now func() time.Time, log *slog.Logger,
) *Module {
	return &Module{
		settings: settings, shared: shared, db: q, cases: cs, rest: r, caches: caches, self: self, posts: posts,
		now: now, log: log.With(slog.String("module", "antispam")), recent: newRecent(),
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
	who, err := s.sender(ctx, e.GuildID, e.Message)
	if err != nil {
		// Without the member's roles anti-spam can't tell staff apart: never act on that.
		s.log.WarnContext(ctx, "app message sender unknown, not checked", slog.Uint64("message", uint64(e.MessageID)),
			slog.Uint64("user", uint64(who.User.ID)), slog.Any("err", err))
		return false, nil
	}
	author := s.author(e.GuildID, e.Message, who, shared.StaffRoles)
	if author.Exempt() {
		return false, nil
	}
	if act := HoneypotDecision(cfg.HoneypotChannel, s.honeypotScope(e.ChannelID), author, cfg.HoneypotAction); act != ActionNone {
		if !s.recent.claimHoneypot(who.User.ID, s.now()) {
			return true, s.honeypotRepeat(ctx, cfg, who, e.Message)
		}
		return true, s.honeypot(ctx, cfg, shared, e.GuildID, who, e.Message, act)
	}

	atts := attachmentsOf(e.Message)
	infos := make([]AttachmentInfo, len(atts))
	for i := range atts {
		infos[i] = attachmentInfo(&atts[i])
	}
	post := Post{
		UserID:    who.User.ID,
		ChannelID: e.ChannelID,
		MessageID: e.MessageID,
		Keys:      MessageKeys(contentOf(e.Message), infos, cfg.DupMinTextLen),
		At:        e.MessageID.Time(),
	}
	v, run, late := s.recent.observe(s.detector(cfg.Dup), post, s.now(), func(v Verdict) string {
		return dupReason(len(v.Channels), cfg.Dup.Window)
	})
	if late {
		return true, s.lateCopy(ctx, cfg, who, e.Message, run)
	}
	if v.Triggered {
		return true, s.duplicates(ctx, cfg, shared, e.GuildID, who, e.Message, v)
	}
	return false, nil
}

// sender is who a message counts as from.
type sender struct {
	User   discord.User
	Member *discord.Member // nil if unknown
	App    snowflake.ID    // the user-installed app that posted it for User; 0 if none
}

// sender returns who m counts as from: for a message a user-installed app posted, the user
// who installed it (the authorising owner, not whoever clicked a button on it), with their
// member from the cache or, failing that, from Discord; otherwise its author. A guild-installed
// app's messages stay its own, exempt like any bot's. An error means the owner's member is
// unknown; the returned sender then names the owner.
func (s *Module) sender(ctx context.Context, guildID snowflake.ID, m discord.Message) (sender, error) {
	im := m.InteractionMetadata
	if im == nil || !m.Author.Bot {
		return sender{User: m.Author, Member: m.Member}, nil
	}
	owner, byUser := im.AuthorizingIntegrationOwners[discord.ApplicationIntegrationTypeUserInstall]
	_, byGuild := im.AuthorizingIntegrationOwners[discord.ApplicationIntegrationTypeGuildInstall]
	if !byUser || byGuild || owner == 0 {
		return sender{User: m.Author, Member: m.Member}, nil
	}
	who := sender{User: discord.User{ID: owner}, App: m.Author.ID}
	if im.User.ID == owner {
		who.User = im.User
	}
	if mem, ok := s.caches.Member(guildID, owner); ok {
		who.Member = &mem
	} else {
		mem, err := s.rest.GetMember(guildID, owner, rest.WithCtx(ctx))
		if err != nil {
			return who, fmt.Errorf("fetch member %d: %w", owner, err)
		}
		who.Member = mem
	}
	if who.User.Username == "" {
		who.User = who.Member.User
		who.User.ID = owner
	}
	return who, nil
}

// honeypotScope is the channel a message in channelID counts as posted in for the honeypot: a
// thread's parent, so threads and forum posts under the honeypot are in it; else the channel.
// A thread the cache doesn't know counts as itself.
func (s *Module) honeypotScope(channelID snowflake.ID) snowflake.ID {
	if th, ok := s.caches.GuildThread(channelID); ok && th.ParentID() != nil {
		return *th.ParentID()
	}
	return channelID
}

// contentOf is the text m carries: its own, then that of the message it forwards.
func contentOf(m discord.Message) string {
	parts := make([]string, 0, 1+len(m.MessageSnapshots))
	if m.Content != "" {
		parts = append(parts, m.Content)
	}
	for i := range m.MessageSnapshots {
		if c := m.MessageSnapshots[i].Message.Content; c != "" {
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, "\n")
}

// attachmentsOf is the files m carries: its own, then those of the message it forwards.
func attachmentsOf(m discord.Message) []discord.Attachment {
	out := slices.Clone(m.Attachments)
	for i := range m.MessageSnapshots {
		out = append(out, m.MessageSnapshots[i].Message.Attachments...)
	}
	return out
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

func (s *Module) author(guildID snowflake.ID, m discord.Message, who sender, staffRoles []snowflake.ID) Author {
	a := Author{
		Bot:    who.User.Bot || who.User.System || (who.App == 0 && m.WebhookID != nil),
		System: m.Type.System(),
	}
	if g, ok := s.caches.Guild(guildID); ok && g.OwnerID == who.User.ID {
		a.IsOwner = true
	}
	var roles []snowflake.ID
	var perms discord.Permissions
	if who.Member != nil {
		member := *who.Member
		member.User = who.User
		member.GuildID = guildID
		roles = member.RoleIDs
		perms = s.caches.MemberPermissions(member)
	}
	a.Staff = IsStaff(roles, staffRoles, perms)
	return a
}

func hitAttachments(atts []discord.Attachment) []hitAttachment {
	out := make([]hitAttachment, len(atts))
	for i := range atts {
		a := &atts[i]
		out[i] = hitAttachment{ID: a.ID, Filename: a.Filename, URL: a.URL, Size: a.Size}
	}
	return out
}

// honeypotOutcome is what a live honeypot action did.
type honeypotOutcome struct {
	caseID    int64 // 0 if no case was opened
	banErr    error // the ban failed: nothing was done
	unbanErr  error // softban: the member was banned, but the ban couldn't be lifted
	deleteErr error // the app message couldn't be deleted
}

// errText is the failure as the hit and the alert show it; "" on success.
func (o honeypotOutcome) errText() string {
	switch {
	case o.banErr != nil:
		return o.banErr.Error()
	case o.unbanErr != nil:
		return "lift ban: " + o.unbanErr.Error()
	}
	return ""
}

func (s *Module) honeypot(ctx context.Context, cfg Settings, shared core.Shared, guildID snowflake.ID,
	who sender, m discord.Message, act Action,
) error {
	reason := "Honeypot: posted in the honeypot channel"
	text, atts := contentOf(m), attachmentsOf(m)
	hit := honeypotHit{
		GuildID: guildID, UserID: who.User.ID, UserTag: who.User.Username, ChannelID: m.ChannelID,
		MessageID: m.ID, Content: text, Attachments: hitAttachments(atts), Action: string(act), Shadow: cfg.Shadow,
	}
	log := s.log.With(slog.Uint64("user", uint64(who.User.ID)), slog.String("action", string(act)), slog.Bool("shadow", cfg.Shadow))

	var (
		errs []error
		out  honeypotOutcome
	)
	if !cfg.Shadow {
		var err error
		out, err = s.honeypotAct(ctx, cfg, guildID, who.User.ID, m.ID, act, reason)
		hit.CaseID, hit.Error = out.caseID, out.errText()
		if out.unbanErr != nil {
			hit.Action = string(ActionBan) // as the case: the member stays banned
		}
		errs = append(errs, err, s.deleteAppMessage(ctx, who, m, act, reason, &out))
	}
	log.InfoContext(ctx, "honeypot hit", slog.String("content", text))
	if err := recordHoneypotHit(ctx, s.db, hit); err != nil {
		errs = append(errs, err)
	}

	e := discord.NewEmbed().
		WithTitle(honeypotTitle(act, cfg.Shadow, out)).
		WithColor(discordfmt.ColorRed).
		WithDescription(fmt.Sprintf("%s in <#%d>\n%s", discordfmt.UserLine(who.User.ID, who.User.Username), m.ChannelID,
			discordfmt.Quote(text, 3500))).
		WithTimestamp(s.now())
	if cfg.Shadow {
		e = e.WithColor(discordfmt.ColorGrey)
	}
	e = withApp(e, who)
	if len(atts) > 0 {
		var b strings.Builder
		for i := range atts {
			fmt.Fprintf(&b, "%s %s\n", atts[i].Filename, atts[i].URL)
		}
		e = e.AddField("Attachments", discordfmt.Truncate(b.String(), 1024), false)
	}
	if errText := out.alertErrText(m.ID); errText != "" {
		e = e.AddField("Error", discordfmt.Truncate(errText, 1024), false)
	}
	s.alert(ctx, shared.Logs.Mod, e, 0, hit.CaseID)
	return errors.Join(errs...)
}

// alertErrText is the alert's Error field: errText, then a failed delete of an app's message.
func (o honeypotOutcome) alertErrText(messageID snowflake.ID) string {
	lines := make([]string, 0, 2)
	if t := o.errText(); t != "" {
		lines = append(lines, t)
	}
	if o.deleteErr != nil {
		lines = append(lines, fmt.Sprintf("delete %d: %v", messageID, o.deleteErr))
	}
	return strings.Join(lines, "\n")
}

func honeypotTitle(act Action, shadow bool, out honeypotOutcome) string {
	switch {
	case shadow:
		return "[shadow] Honeypot: would " + string(act)
	case out.banErr != nil:
		return "Honeypot: " + string(act) + " FAILED"
	case out.unbanErr != nil:
		return "Honeypot: banned, unban FAILED"
	case act == ActionSoftban:
		return "Honeypot: softbanned"
	}
	return "Honeypot: banned"
}

// withApp names the user-installed app a message came through.
func withApp(e discord.Embed, who sender) discord.Embed {
	if who.App == 0 {
		return e
	}
	return e.AddField("Via app", fmt.Sprintf("<@%d>", who.App), false)
}

// honeypotAct bans (or softbans) the user and opens a case once the ban is in place. If a
// softban's unban fails, the member stays banned, so the case records a ban. It returns what
// happened and the errors met.
func (s *Module) honeypotAct(ctx context.Context, cfg Settings, guildID, userID, messageID snowflake.ID, act Action,
	reason string,
) (honeypotOutcome, error) {
	var out honeypotOutcome
	if err := s.rest.AddBan(guildID, userID, cfg.HoneypotDeleteSpan, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
		out.banErr = err
		return out, fmt.Errorf("honeypot %s of %d: ban: %w", act, userID, err)
	}
	var errs []error
	caseAction := act
	if act == ActionSoftban {
		if err := s.rest.DeleteBan(guildID, userID, rest.WithReason("Honeypot softban: lift ban"), rest.WithCtx(ctx)); err != nil {
			out.unbanErr, caseAction = err, ActionBan
			errs = append(errs, fmt.Errorf("honeypot softban of %d: lift ban: %w", userID, err))
		}
	}
	c, err := s.cases.Create(ctx, s.db, cases.New{
		GuildID: guildID, Action: string(caseAction), TargetID: userID, ModeratorID: s.self.ID(),
		Reason: reason, Source: "antispam", Extra: map[string]any{"honeypot_message_id": messageID.String()},
	})
	if err != nil {
		errs = append(errs, fmt.Errorf("honeypot %s of %d: %w", act, userID, err))
	} else {
		out.caseID = c.ID
	}
	return out, errors.Join(errs...)
}

func dupReason(channels int, window time.Duration) string {
	return fmt.Sprintf("Anti-spam: same message in %d channels within %s", channels, window)
}

// duplicates times the user out, deletes the copies and alerts. Every failure is returned;
// the alert lists the ones Discord gave.
func (s *Module) duplicates(ctx context.Context, cfg Settings, shared core.Shared, guildID snowflake.ID,
	who sender, m discord.Message, v Verdict,
) error {
	log := s.log.With(slog.Uint64("user", uint64(who.User.ID)), slog.Int("channels", len(v.Channels)),
		slog.Int("messages", len(v.Messages)), slog.Bool("shadow", cfg.Shadow))
	var out dupOutcome
	if !cfg.Shadow {
		out = s.dupAct(ctx, cfg, guildID, who.User.ID, v)
	}
	log.InfoContext(ctx, "duplicate spam", slog.String("key", v.Key), slog.Any("errors", out.errTexts))

	title, color := "Anti-spam: cross-channel duplicates, timed out", discordfmt.ColorOrange
	switch {
	case cfg.Shadow:
		title, color = "[shadow] Anti-spam: would time out and delete copies", discordfmt.ColorGrey
	case out.timeoutFailed:
		title = "Anti-spam: cross-channel duplicates, timeout FAILED"
	}
	var chans strings.Builder
	for _, ch := range v.Channels {
		fmt.Fprintf(&chans, "<#%d> ", ch)
	}
	e := discord.NewEmbed().
		WithTitle(title).
		WithColor(color).
		WithDescription(discordfmt.UserLine(who.User.ID, who.User.Username) + "\n" + discordfmt.Quote(contentOf(m), 3000))
	e = withApp(e, who).
		AddField("Channels", discordfmt.Truncate(chans.String(), 1024), false).
		AddField("Copies", strconv.Itoa(len(v.Messages)), true).
		AddField("Timeout", cfg.DupTimeout.String(), true).
		WithTimestamp(s.now())
	if len(out.errTexts) > 0 {
		e = e.AddField("Errors", discordfmt.Truncate(strings.Join(out.errTexts, "\n"), 1024), false)
	}
	var ping snowflake.ID
	if !cfg.Shadow {
		ping = cfg.AlertRoleID
	}
	s.alert(ctx, shared.Logs.Mod, e, ping, out.caseID)
	return errors.Join(out.errs...)
}

// dupOutcome is what a live duplicate action did.
type dupOutcome struct {
	caseID        int64
	timeoutFailed bool
	errTexts      []string // Discord's refusals, as the alert lists them
	errs          []error
}

// dupAct times the user out, opens a case if that worked, and deletes every copy either way.
func (s *Module) dupAct(ctx context.Context, cfg Settings, guildID, userID snowflake.ID, v Verdict) dupOutcome {
	var out dupOutcome
	reason := dupReason(len(v.Channels), cfg.Dup.Window)
	until := s.now().Add(cfg.DupTimeout)
	if _, err := s.rest.UpdateMember(guildID, userID, discord.MemberUpdate{
		CommunicationDisabledUntil: omit.New(&until),
	}, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
		out.timeoutFailed = true
		out.errTexts = append(out.errTexts, "timeout: "+err.Error())
		out.errs = append(out.errs, fmt.Errorf("duplicate spam of %d: timeout: %w", userID, err))
	} else if c, err := s.cases.Create(ctx, s.db, cases.New{
		GuildID: guildID, Action: string(ActionTimeout), TargetID: userID, ModeratorID: s.self.ID(),
		Reason: reason, Source: "antispam", ExpiresAt: &until,
	}); err != nil {
		out.errs = append(out.errs, fmt.Errorf("duplicate spam of %d: %w", userID, err))
	} else {
		out.caseID = c.ID
	}
	for _, ref := range v.Messages {
		if err := s.rest.DeleteMessage(ref.ChannelID, ref.MessageID, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
			out.errTexts = append(out.errTexts, fmt.Sprintf("delete %d: %v", ref.MessageID, err))
			out.errs = append(out.errs, fmt.Errorf("duplicate spam of %d: delete %d: %w", userID, ref.MessageID, err))
		}
	}
	return out
}

// deleteAppMessage deletes a honeypot message an app posted for who: the ban's deleted history
// covers only the user's own messages. A failure is kept in out for the alert and returned.
func (s *Module) deleteAppMessage(ctx context.Context, who sender, m discord.Message, act Action, reason string,
	out *honeypotOutcome,
) error {
	if who.App == 0 {
		return nil
	}
	if err := s.rest.DeleteMessage(m.ChannelID, m.ID, rest.WithReason(reason), rest.WithCtx(ctx)); err != nil {
		out.deleteErr = err
		return fmt.Errorf("honeypot %s of %d: delete app message %d: %w", act, who.User.ID, m.ID, err)
	}
	return nil
}

// honeypotRepeat handles a honeypot message from a user acted on less than recentFor ago: no new
// ban, case, hit or alert. In live mode the message is deleted, since a softban, a failed ban
// or an app's message leaves it up; one the ban already removed counts as deleted.
func (s *Module) honeypotRepeat(ctx context.Context, cfg Settings, who sender, m discord.Message) error {
	s.log.InfoContext(ctx, "honeypot hit, already acted on", slog.Uint64("user", uint64(who.User.ID)),
		slog.Uint64("message", uint64(m.ID)), slog.Bool("shadow", cfg.Shadow))
	if cfg.Shadow {
		return nil
	}
	err := s.rest.DeleteMessage(m.ChannelID, m.ID, rest.WithReason("Honeypot: posted in the honeypot channel"), rest.WithCtx(ctx))
	var re *rest.Error
	if err == nil || (errors.As(err, &re) && re.Code == rest.JSONErrorCodeUnknownMessage) {
		return nil
	}
	return fmt.Errorf("honeypot repeat of %d: delete %d: %w", who.User.ID, m.ID, err)
}

// lateCopy deletes a copy of a run already acted on, which was on its way when the run
// triggered: no new timeout, case or alert.
func (s *Module) lateCopy(ctx context.Context, cfg Settings, who sender, m discord.Message, run dupRun) error {
	s.log.InfoContext(ctx, "duplicate spam, late copy", slog.Uint64("user", uint64(who.User.ID)),
		slog.Uint64("message", uint64(m.ID)), slog.String("key", run.key), slog.Bool("shadow", cfg.Shadow))
	if cfg.Shadow {
		return nil
	}
	if err := s.rest.DeleteMessage(m.ChannelID, m.ID, rest.WithReason(run.reason), rest.WithCtx(ctx)); err != nil {
		return fmt.Errorf("duplicate spam of %d: delete late copy %d: %w", who.User.ID, m.ID, err)
	}
	return nil
}

// alert posts e to the mod log, pinging role unless it is zero. Once posted, the case (if
// caseID isn't zero) records the alert as its log message.
func (s *Module) alert(ctx context.Context, channelID snowflake.ID, e discord.Embed, role snowflake.ID, caseID int64) {
	p := logpost.Post{Embeds: []discord.Embed{e}}
	if role != 0 {
		p.Content = fmt.Sprintf("<@&%d>", role)
		p.AllowedMentions = &discord.AllowedMentions{Roles: []snowflake.ID{role}}
	}
	if caseID != 0 {
		p.OnPosted = func(ctx context.Context, messageID snowflake.ID) {
			if err := s.cases.SetLogMessage(ctx, s.db, caseID, channelID, messageID); err != nil {
				s.log.ErrorContext(ctx, "record case log message", slog.Int64("case", caseID), slog.Any("err", err))
			}
		}
	}
	s.posts.Enqueue(ctx, channelID, p)
}
