// Package discordtest gives tests of Discord-facing code a recording REST fake, a real
// bot.Client around it with seeded caches, and builders for gateway events and interactions.
// Only tests import it.
package discordtest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// REST methods the fake implements, as recorded in Call.Method.
const (
	MethodCreateMessage = "CreateMessage"
	MethodUpdateMessage = "UpdateMessage"
	MethodDeleteMessage = "DeleteMessage"
	MethodAddBan        = "AddBan"
	MethodDeleteBan     = "DeleteBan"
	MethodUpdateMember  = "UpdateMember"
	MethodGetMember     = "GetMember"
	MethodGetUser       = "GetUser"
	// MethodUpdateInteractionResponse edits an interaction's original response.
	MethodUpdateInteractionResponse = "UpdateInteractionResponse"
	// MethodCreateFollowupMessage sends an interaction follow-up.
	MethodCreateFollowupMessage = "CreateFollowupMessage"
)

// Call is one recorded REST call. Only the fields the method takes are set.
type Call struct {
	Method     string
	GuildID    snowflake.ID
	ChannelID  snowflake.ID
	MessageID  snowflake.ID
	UserID     snowflake.ID
	DeleteSpan time.Duration
	// Reason is the decoded audit log reason (rest.WithReason); "" if none.
	Reason string
	// HasDeadline reports whether the call carried a context with a deadline (rest.WithCtx).
	HasDeadline bool
	// CtxDone reports whether the call's context (rest.WithCtx) had already ended.
	CtxDone bool
	// Message is set for CreateMessage and CreateFollowupMessage; its files are read into Files.
	Message *discord.MessageCreate
	Files   []File
	// Member is set for UpdateMember.
	Member *discord.MemberUpdate
}

// MessageEdit is a recorded UpdateMessage call and the update it sent.
type MessageEdit struct {
	Call
	Update discord.MessageUpdate
}

// File is an uploaded file as the REST call read it.
type File struct {
	Name    string
	Content string
}

// Rest is a recording fake of rest.Rest. It embeds a nil rest.Rest, so a method it doesn't
// implement panics: a test that reaches one shows the fake needs it. The zero value is ready to
// use and safe for concurrent use.
type Rest struct {
	rest.Rest

	mu      sync.Mutex
	calls   []Call
	edits   []discord.MessageUpdate
	updates []MessageEdit
	fails   []failure
	blocks  map[string]chan struct{}
	nextID  snowflake.ID
	members map[snowflake.ID]discord.Member
	users   map[snowflake.ID]discord.User
}

// ErrUnknownMember is what GetMember returns for a user SetMember didn't set.
var ErrUnknownMember = errors.New("404 Not Found: Unknown Member")

// SetMember makes GetMember return m for its user.
func (r *Rest) SetMember(m discord.Member) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.members == nil {
		r.members = make(map[snowflake.ID]discord.Member)
	}
	r.members[m.User.ID] = m
}

// ErrUnknownUser is what GetUser returns for a user SetUser didn't set.
var ErrUnknownUser = errors.New("404 Not Found: Unknown User")

// SetUser makes GetUser return u.
func (r *Rest) SetUser(u discord.User) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.users == nil {
		r.users = make(map[snowflake.ID]discord.User)
	}
	r.users[u.ID] = u
}

type failure struct {
	method string
	match  func(Call) bool
	err    error
}

// Fail makes every later call of method fail with err.
func (r *Rest) Fail(method string, err error) {
	r.FailWhere(method, err, nil)
}

// FailWhere makes later calls of method that match accepts fail with err; a nil match accepts
// all. The first matching rule wins.
func (r *Rest) FailWhere(method string, err error, match func(Call) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fails = append(r.fails, failure{method: method, match: match, err: err})
}

// Block makes later calls of method wait until their context (rest.WithCtx) ends and then
// fail with its error, like a request stuck on Discord's rate limit. Each call sends on the
// returned channel (buffered for 16) when it starts waiting.
func (r *Rest) Block(method string) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.blocks == nil {
		r.blocks = make(map[string]chan struct{})
	}
	ch := make(chan struct{}, 16)
	r.blocks[method] = ch
	return ch
}

// Calls returns the recorded calls in order, failed ones included.
func (r *Rest) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Call, len(r.calls))
	copy(out, r.calls)
	return out
}

// Methods returns the method names of the recorded calls in order.
func (r *Rest) Methods() []string {
	calls := r.Calls()
	out := make([]string, len(calls))
	for i := range calls {
		out[i] = calls[i].Method
	}
	return out
}

// Edits returns the successful UpdateInteractionResponse edits in order.
func (r *Rest) Edits() []discord.MessageUpdate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]discord.MessageUpdate(nil), r.edits...)
}

// Created returns the recorded CreateMessage calls in order.
func (r *Rest) Created() []Call {
	var out []Call
	for _, c := range r.Calls() {
		if c.Method == MethodCreateMessage {
			out = append(out, c)
		}
	}
	return out
}

// record stores c and returns the injected error for it, if any.
func (r *Rest) record(c Call, opts []rest.RequestOpt) error {
	var ctx context.Context
	c.Reason, ctx = inspect(opts)
	if ctx != nil {
		_, c.HasDeadline = ctx.Deadline()
		c.CtxDone = ctx.Err() != nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c)
	if started, ok := r.blocks[c.Method]; ok && ctx != nil {
		r.mu.Unlock()
		started <- struct{}{}
		<-ctx.Done()
		r.mu.Lock()
		return ctx.Err() //nolint:wrapcheck // a fake passing on the context's error, as disgo does
	}
	for _, f := range r.fails {
		if f.method == c.Method && (f.match == nil || f.match(c)) {
			return f.err
		}
	}
	return nil
}

// CreateMessage records the message and returns it with a new ID.
func (r *Rest) CreateMessage(channelID snowflake.ID, mc discord.MessageCreate, opts ...rest.RequestOpt,
) (*discord.Message, error) {
	c := Call{Method: MethodCreateMessage, ChannelID: channelID, Message: &mc}
	for _, f := range mc.Files {
		var b []byte
		if f.Reader != nil {
			var err error
			if b, err = io.ReadAll(f.Reader); err != nil {
				return nil, err //nolint:wrapcheck // a fake passing on what the reader said
			}
		}
		c.Files = append(c.Files, File{Name: f.Name, Content: string(b)})
	}
	if err := r.record(c, opts); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.nextID++
	id := r.nextID
	r.mu.Unlock()
	return &discord.Message{ID: id, ChannelID: channelID, Content: mc.Content, Embeds: mc.Embeds}, nil
}

// Updated returns the successful UpdateMessage calls in order, with their updates.
func (r *Rest) Updated() []MessageEdit {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]MessageEdit(nil), r.updates...)
}

// UpdateMessage records the edit and returns the message with the new embeds.
func (r *Rest) UpdateMessage(channelID, messageID snowflake.ID, mu discord.MessageUpdate, opts ...rest.RequestOpt,
) (*discord.Message, error) {
	c := Call{Method: MethodUpdateMessage, ChannelID: channelID, MessageID: messageID}
	if err := r.record(c, opts); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.updates = append(r.updates, MessageEdit{Call: r.calls[len(r.calls)-1], Update: mu})
	r.mu.Unlock()
	m := &discord.Message{ID: messageID, ChannelID: channelID}
	if mu.Embeds != nil {
		m.Embeds = *mu.Embeds
	}
	return m, nil
}

// DeleteMessage records the delete.
func (r *Rest) DeleteMessage(channelID, messageID snowflake.ID, opts ...rest.RequestOpt) error {
	return r.record(Call{Method: MethodDeleteMessage, ChannelID: channelID, MessageID: messageID}, opts)
}

// AddBan records the ban.
func (r *Rest) AddBan(guildID, userID snowflake.ID, deleteSpan time.Duration, opts ...rest.RequestOpt) error {
	return r.record(Call{Method: MethodAddBan, GuildID: guildID, UserID: userID, DeleteSpan: deleteSpan}, opts)
}

// DeleteBan records the unban.
func (r *Rest) DeleteBan(guildID, userID snowflake.ID, opts ...rest.RequestOpt) error {
	return r.record(Call{Method: MethodDeleteBan, GuildID: guildID, UserID: userID}, opts)
}

// UpdateMember records the update and returns a member with the user ID.
func (r *Rest) UpdateMember(guildID, userID snowflake.ID, mu discord.MemberUpdate, opts ...rest.RequestOpt,
) (*discord.Member, error) {
	if err := r.record(Call{Method: MethodUpdateMember, GuildID: guildID, UserID: userID, Member: &mu}, opts); err != nil {
		return nil, err
	}
	return &discord.Member{User: discord.User{ID: userID}, GuildID: guildID}, nil
}

// GetMember records the fetch and returns the member SetMember set, or ErrUnknownMember.
func (r *Rest) GetMember(guildID, userID snowflake.ID, opts ...rest.RequestOpt) (*discord.Member, error) {
	if err := r.record(Call{Method: MethodGetMember, GuildID: guildID, UserID: userID}, opts); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.members[userID]
	if !ok {
		return nil, ErrUnknownMember
	}
	m.GuildID = guildID
	return &m, nil
}

// GetUser records the fetch and returns the user SetUser set, or ErrUnknownUser.
func (r *Rest) GetUser(userID snowflake.ID, opts ...rest.RequestOpt) (*discord.User, error) {
	if err := r.record(Call{Method: MethodGetUser, UserID: userID}, opts); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[userID]
	if !ok {
		return nil, ErrUnknownUser
	}
	return &u, nil
}

// UpdateInteractionResponse records the edit of the original response.
func (r *Rest) UpdateInteractionResponse(_ snowflake.ID, _ string, mu discord.MessageUpdate,
	opts ...rest.RequestOpt,
) (*discord.Message, error) {
	if err := r.record(Call{Method: MethodUpdateInteractionResponse}, opts); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.edits = append(r.edits, mu)
	return &discord.Message{}, nil
}

// CreateFollowupMessage records the follow-up and returns it with a new ID.
func (r *Rest) CreateFollowupMessage(_ snowflake.ID, _ string, mc discord.MessageCreate,
	opts ...rest.RequestOpt,
) (*discord.Message, error) {
	if err := r.record(Call{Method: MethodCreateFollowupMessage, Message: &mc}, opts); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.nextID++
	id := r.nextID
	r.mu.Unlock()
	return &discord.Message{ID: id, Content: mc.Content}, nil
}

// inspect applies request options to a scratch request config and reads back the audit log
// reason and the context given (nil if none). disgo's config type is unexported, so this goes
// through reflection; if disgo changes it, this panics in every test that records a call, which
// is the loud failure wanted.
func inspect(opts []rest.RequestOpt) (reason string, ctx context.Context) {
	if len(opts) == 0 {
		return "", nil
	}
	cfg := reflect.New(reflect.TypeOf(opts[0]).In(0).Elem())
	rq := &http.Request{Header: http.Header{}, URL: &url.URL{}}
	cfg.Elem().FieldByName("Request").Set(reflect.ValueOf(rq))
	for _, opt := range opts {
		reflect.ValueOf(opt).Call([]reflect.Value{cfg})
	}
	if c, ok := cfg.Elem().FieldByName("Ctx").Interface().(context.Context); ok && c != nil {
		ctx = c
	}
	// WithReason query-escapes the reason and turns the escaped spaces back into spaces.
	raw := rq.Header.Get("X-Audit-Log-Reason")
	reason, err := url.QueryUnescape(strings.ReplaceAll(raw, " ", "+"))
	if err != nil {
		reason = raw
	}
	return reason, ctx
}
