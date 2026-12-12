// Package logpost posts to log channels on behalf of every feature.
//
// Features hand it a Post with Enqueue and return; posting happens later, on logpost's own
// senders, one per channel, so a busy log channel (Discord serialises each channel's bucket)
// never holds up a module. Each channel has a FIFO of up to 1000 posts; consecutive posts that
// are embeds only are coalesced into messages of up to 10 embeds. An edit of a message sent
// earlier (EnqueueEdit) waits in the same queue, so it follows the posts queued before it.
// Failures are logged and counted here, not returned.
//
// The Poster is a module: its job gives the senders their context, and its health shows what is
// queued, sent, failed and dropped. It keeps accepting posts after that job's context ends,
// because modules still post while the host drains them; Close, called after the host has shut
// down, sends what is left.
package logpost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

const (
	// maxEmbeds is how many embeds Discord accepts in one message.
	maxEmbeds = 10
	// maxEmbedChars is Discord's limit on the text of all embeds of one message together.
	// Coalescing stays under it; a single post is sent as it is.
	maxEmbedChars = 6000
	// maxQueue is how many posts wait per channel; more are dropped.
	maxQueue = 1000
	// sendTimeout bounds each message, including the wait for the channel's rate limit.
	sendTimeout = 30 * time.Second
	warnEvery   = time.Minute
)

// Post is one log entry. Its embeds are split over as many messages as Discord's limit needs;
// content, files and mentions go with the first.
type Post struct {
	Content string
	Embeds  []discord.Embed
	Files   []*discord.File
	// AllowedMentions nil means the post pings nobody.
	AllowedMentions *discord.AllowedMentions
	// OnPosted, if set, gets the ID of the first message sent for this post.
	OnPosted func(ctx context.Context, messageID snowflake.ID)

	edit *Edit // set for an edit queued by EnqueueEdit; the fields above are then unused
}

// Edit changes a message sent earlier in a log channel, such as a case's post after its reason
// changed.
type Edit struct {
	MessageID snowflake.ID
	// Update builds the change when the edit is sent rather than when it is queued, so when
	// several edits of one message are queued the last one sent shows the latest state,
	// whatever order they were queued in. An error skips the edit, counted as a failed message.
	Update func(ctx context.Context) (discord.MessageUpdate, error)
	// OnGone, if set, runs when Discord says the message no longer exists (deleted by hand).
	// That is logged, not counted as a failure: there is nothing left to edit.
	OnGone func(ctx context.Context)
}

func (p *Post) empty() bool {
	if p.edit != nil {
		return p.edit.MessageID == 0 || p.edit.Update == nil
	}
	return p.Content == "" && len(p.Embeds) == 0 && len(p.Files) == 0
}

// coalescable reports whether p may share a message with its neighbours: embeds only, no more
// than fit in one message, and nothing that needs its own message.
func (p *Post) coalescable() bool {
	return p.edit == nil && p.Content == "" && len(p.Files) == 0 && p.AllowedMentions == nil && p.OnPosted == nil &&
		len(p.Embeds) > 0 && len(p.Embeds) <= maxEmbeds
}

type sender interface {
	CreateMessage(channelID snowflake.ID, mc discord.MessageCreate, opts ...rest.RequestOpt) (*discord.Message, error)
	UpdateMessage(channelID, messageID snowflake.ID, mu discord.MessageUpdate, opts ...rest.RequestOpt) (*discord.Message, error)
}

// channel is one log channel's queue.
type channel struct {
	posts   []Post
	sending bool // a sender (or Flush) owns the queue
}

// Poster posts log entries.
type Poster struct {
	rest sender
	now  func() time.Time
	log  *slog.Logger

	mu       sync.Mutex
	chans    map[snowflake.ID]*channel
	order    []snowflake.ID // channels in the order first used, for Flush
	closed   bool
	sent     int64  // messages
	failed   int64  // messages
	lastFail string // error of the most recent message, "" once one succeeds
	dropped  int64  // posts
	lastDrop time.Time
	dropWhy  string // reason of the latest drop
	// abandoned counts posts taken for sending whose message failed because Close's deadline
	// cancelled the senders; Close reports them with the queued ones it discards.
	abandoned int
	warnedAt  time.Time
	unwarned  int64
	// dispatching is set once the dispatcher runs; stop cancels its context and the senders'.
	dispatching bool
	stop        context.CancelFunc
	wake        chan struct{} // tells the dispatcher to look at the queues again
	senders     sync.WaitGroup
}

var (
	_ core.Worker   = (*Poster)(nil)
	_ core.Reporter = (*Poster)(nil)
)

// New returns a Poster sending through r (the client's REST API); now is the clock.
func New(r sender, now func() time.Time, log *slog.Logger) *Poster {
	return &Poster{
		rest: r, now: now, log: log.With(slog.String("module", "logpost")),
		chans: make(map[snowflake.ID]*channel), wake: make(chan struct{}, 1),
	}
}

// Name implements core.Module.
func (p *Poster) Name() string { return "logpost" }

// Jobs implements core.Worker. The one job starts the dispatcher on its context, without the
// cancellation, and holds until shutdown; the dispatcher and senders outlive it, until Close.
func (p *Poster) Jobs() []core.Job {
	return []core.Job{{Name: "send", Run: p.run}}
}

func (p *Poster) run(ctx context.Context) error {
	p.startDispatch(context.WithoutCancel(ctx))
	<-ctx.Done()
	return nil
}

// startDispatch starts the dispatcher on ctx unless it runs already.
func (p *Poster) startDispatch(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dispatching {
		return
	}
	p.dispatching = true
	work, stop := context.WithCancel(ctx)
	p.stop = stop
	p.senders.Go(func() { p.dispatch(work) })
}

// dispatch starts a sender for every channel with posts and none running, each time it is
// woken, until ctx ends or the Poster is closed with nothing left to send.
func (p *Poster) dispatch(ctx context.Context) {
	for {
		p.mu.Lock()
		idle := true
		for _, id := range p.order {
			c := p.chans[id]
			if c.sending {
				idle = false
				continue
			}
			if len(c.posts) > 0 {
				c.sending, idle = true, false
				p.senders.Go(func() {
					p.drain(ctx, id)
					p.signal()
				})
			}
		}
		done := p.closed && idle
		p.mu.Unlock()
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
	}
}

// signal wakes the dispatcher without blocking; one pending wake-up is enough.
func (p *Poster) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Enqueue queues post for channelID and returns. A zero channel means that log is off, and an
// empty post is dropped. ctx bounds only the enqueue: a post offered after ctx was cancelled
// (shutdown) is not accepted, but one whose ctx only ran out of time is, so a handler whose call
// timed out (a ban stuck on a rate limit) still gets its alert out. A full queue (1000 posts) or a
// closed Poster drops the post, counted and warned about at most once a minute.
//
// After Close, a post for a channel whose sender is running is still accepted: a post's
// OnPosted may queue a follow-up (a case post's catch-up edit), and the drain sends it.
func (p *Poster) Enqueue(ctx context.Context, channelID snowflake.ID, post Post) {
	p.enqueue(ctx, channelID, post)
}

// EnqueueEdit queues e for channelID, behind the posts queued there before it, and returns. An
// edit of a zero message, or without Update, is dropped; otherwise it is accepted or dropped
// like a post (Enqueue). It is never coalesced, and its message counts as sent or failed; one
// Discord no longer has (Edit.OnGone) counts as neither.
func (p *Poster) EnqueueEdit(ctx context.Context, channelID snowflake.ID, e Edit) {
	p.enqueue(ctx, channelID, Post{edit: &e})
}

func (p *Poster) enqueue(ctx context.Context, channelID snowflake.ID, post Post) {
	if channelID == 0 || post.empty() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.chans[channelID]
	if c == nil {
		c = &channel{}
		p.chans[channelID] = c
		p.order = append(p.order, channelID)
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		p.dropLocked(ctx, "context cancelled")
		return
	case p.closed && !c.sending:
		p.dropLocked(ctx, "closed")
		return
	case len(c.posts) >= maxQueue:
		p.dropLocked(ctx, "queue full")
		return
	}
	c.posts = append(c.posts, post)
	p.signal()
}

func (p *Poster) dropLocked(ctx context.Context, why string) {
	now := p.now()
	p.dropped++
	p.unwarned++
	p.lastDrop = now
	p.dropWhy = why
	if now.Sub(p.warnedAt) >= warnEvery {
		p.warnDropsLocked(ctx, now)
	}
}

func (p *Poster) warnDropsLocked(ctx context.Context, now time.Time) {
	if p.unwarned == 0 {
		return
	}
	p.log.WarnContext(ctx, "log posts dropped", slog.Int64("dropped", p.unwarned), slog.String("reason", p.dropWhy))
	p.unwarned = 0
	p.warnedAt = now
}

// drain sends the channel's posts until its queue is empty or ctx ends, then gives the queue
// up. Posts left when ctx ends stay queued for Close to count.
func (p *Poster) drain(ctx context.Context, id snowflake.ID) {
	for {
		p.mu.Lock()
		c := p.chans[id]
		if ctx.Err() != nil || len(c.posts) == 0 {
			c.sending = false
			p.mu.Unlock()
			return
		}
		next, n := coalesce(c.posts)
		c.posts = slices.Delete(c.posts, 0, n)
		p.mu.Unlock()
		if !p.send(ctx, id, next) && ctx.Err() != nil {
			p.mu.Lock()
			p.abandoned += n
			p.mu.Unlock()
		}
	}
}

// coalesce returns the next post to send from the front of the queue and how many queued posts
// it stands for: consecutive coalescable posts merged while they fit in one message.
func coalesce(posts []Post) (Post, int) {
	first := posts[0]
	if !first.coalescable() {
		return first, 1
	}
	merged := Post{Embeds: slices.Clone(first.Embeds)}
	chars := embedChars(first.Embeds)
	n := 1
	for ; n < len(posts); n++ {
		next := &posts[n]
		c := embedChars(next.Embeds)
		if !next.coalescable() || len(merged.Embeds)+len(next.Embeds) > maxEmbeds || chars+c > maxEmbedChars {
			break
		}
		merged.Embeds = append(merged.Embeds, next.Embeds...)
		chars += c
	}
	return merged, n
}

// embedChars counts the embed text Discord's 6000-character limit covers.
func embedChars(embeds []discord.Embed) int {
	n := 0
	for i := range embeds {
		e := &embeds[i]
		n += utf8.RuneCountInString(e.Title) + utf8.RuneCountInString(e.Description)
		for _, f := range e.Fields {
			n += utf8.RuneCountInString(f.Name) + utf8.RuneCountInString(f.Value)
		}
		if e.Footer != nil {
			n += utf8.RuneCountInString(e.Footer.Text)
		}
		if e.Author != nil {
			n += utf8.RuneCountInString(e.Author.Name)
		}
	}
	return n
}

// send posts one Post, split into messages of 10 embeds. A failed message is logged and the
// rest of the post still goes out. It reports whether every message went out.
func (p *Poster) send(ctx context.Context, channelID snowflake.ID, post Post) bool {
	if post.edit != nil {
		return p.sendEdit(ctx, channelID, *post.edit)
	}
	mentions := post.AllowedMentions
	if mentions == nil {
		mentions = &discord.AllowedMentions{}
	}
	chunks := slices.Collect(slices.Chunk(post.Embeds, maxEmbeds))
	if len(chunks) == 0 {
		chunks = [][]discord.Embed{nil}
	}
	ok := true
	for i, embeds := range chunks {
		mc := discord.MessageCreate{Embeds: embeds, AllowedMentions: mentions}
		var onPosted func(context.Context, snowflake.ID)
		if i == 0 {
			mc.Content, mc.Files, onPosted = post.Content, post.Files, post.OnPosted
		}
		if !p.sendMessage(ctx, channelID, mc, onPosted) {
			ok = false
		}
	}
	return ok
}

// sendMessage sends one message and runs its OnPosted. A panic (in the REST client or
// OnPosted) counts as a failed message and is logged with its stack; the sender carries on.
func (p *Poster) sendMessage(ctx context.Context, channelID snowflake.ID, mc discord.MessageCreate,
	onPosted func(context.Context, snowflake.ID),
) (ok bool) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			p.record(fmt.Sprintf("panic: %v", r))
			p.log.ErrorContext(ctx, "post log panicked", slog.Uint64("channel", uint64(channelID)),
				slog.Any("panic", r), slog.String("stack", string(debug.Stack())))
			ok = false
		}
	}()
	msg, err := p.rest.CreateMessage(channelID, mc, rest.WithCtx(ctx))
	if err != nil {
		p.record(err.Error())
		p.log.ErrorContext(ctx, "post log", slog.Uint64("channel", uint64(channelID)), slog.Any("err", err))
		return false
	}
	if onPosted != nil {
		onPosted(ctx, msg.ID)
	}
	p.record("")
	return true
}

// sendEdit builds and sends one edit. A failure to build or send it is logged and counted like
// a failed message, as is a panic.
func (p *Poster) sendEdit(ctx context.Context, channelID snowflake.ID, e Edit) (ok bool) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			p.record(fmt.Sprintf("panic: %v", r))
			p.log.ErrorContext(ctx, "edit log panicked", slog.Uint64("channel", uint64(channelID)),
				slog.Uint64("message", uint64(e.MessageID)), slog.Any("panic", r), slog.String("stack", string(debug.Stack())))
			ok = false
		}
	}()
	mu, err := e.Update(ctx)
	if err != nil {
		p.record(err.Error())
		p.log.ErrorContext(ctx, "build log edit", slog.Uint64("channel", uint64(channelID)),
			slog.Uint64("message", uint64(e.MessageID)), slog.Any("err", err))
		return false
	}
	if mu.AllowedMentions == nil {
		mu.AllowedMentions = &discord.AllowedMentions{}
	}
	_, err = p.rest.UpdateMessage(channelID, e.MessageID, mu, rest.WithCtx(ctx))
	var re *rest.Error
	if errors.As(err, &re) && re.Code == rest.JSONErrorCodeUnknownMessage {
		p.log.WarnContext(ctx, "edit log: message gone", slog.Uint64("channel", uint64(channelID)),
			slog.Uint64("message", uint64(e.MessageID)))
		if e.OnGone != nil {
			e.OnGone(ctx)
		}
		return true
	}
	if err != nil {
		p.record(err.Error())
		p.log.ErrorContext(ctx, "edit log", slog.Uint64("channel", uint64(channelID)),
			slog.Uint64("message", uint64(e.MessageID)), slog.Any("err", err))
		return false
	}
	p.record("")
	return true
}

// record counts a sent message, or a failed one with its error text.
func (p *Poster) record(failure string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastFail = failure
	if failure != "" {
		p.failed++
	} else {
		p.sent++
	}
}

// Flush sends everything queued now on the caller's goroutine, channel by channel in the order
// they were first used, and returns once those queues are empty. It is for tests, which run
// without the send job; a channel whose sender is running is left to it.
func (p *Poster) Flush(ctx context.Context) {
	p.mu.Lock()
	var ids []snowflake.ID
	for _, id := range p.order {
		if c := p.chans[id]; !c.sending && len(c.posts) > 0 {
			c.sending = true
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	for _, id := range ids {
		p.drain(ctx, id)
	}
}

// Close drains the queues within ctx and stops: Enqueue drops from then on. Call it after the
// host has shut down, so no module posts any more; without the job having run, the queues are
// sent on ctx. If ctx ends first it cancels the sends, discards what is still queued (counted
// and logged) and returns an error.
func (p *Poster) Close(ctx context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	p.startDispatch(ctx)
	p.signal()

	done := make(chan struct{})
	go func() {
		p.senders.Wait()
		close(done)
	}()
	p.mu.Lock()
	stop := p.stop
	p.mu.Unlock()
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		stop()
		<-done
		if n := p.discard(); n > 0 { // queued, plus taken by a sender whose message the deadline cut
			p.log.WarnContext(ctx, "shutdown discarded log posts", slog.Int("discarded", n))
			err = fmt.Errorf("close: %w; %d log posts discarded", ctx.Err(), n)
		}
	}
	stop()
	p.mu.Lock()
	p.warnDropsLocked(ctx, p.now())
	p.mu.Unlock()
	return err
}

// discard empties every queue and returns how many posts it threw away.
func (p *Poster) discard() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.abandoned
	p.abandoned = 0
	for _, c := range p.chans {
		n += len(c.posts)
		c.posts = nil
	}
	return n
}

// Health implements core.Reporter: posts queued and dropped, messages sent and failed (a post
// can take several messages, several coalesced posts one; an edit counts as one, and queued
// and dropped edits count as posts). Degraded while posts were dropped in
// the last minute, with the latest reason, or the latest message failed.
func (p *Poster) Health(ctx context.Context) core.Health {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if now.Sub(p.warnedAt) >= warnEvery {
		p.warnDropsLocked(ctx, now)
	}
	queued := 0
	for _, c := range p.chans {
		queued += len(c.posts)
	}
	h := core.Health{Fields: []core.Field{
		{Name: "Queued posts", Value: strconv.Itoa(queued)},
		{Name: "Dropped posts", Value: strconv.FormatInt(p.dropped, 10)},
		{Name: "Sent messages", Value: strconv.FormatInt(p.sent, 10)},
		{Name: "Failed messages", Value: strconv.FormatInt(p.failed, 10)},
	}}
	switch {
	case !p.lastDrop.IsZero() && now.Sub(p.lastDrop) < warnEvery:
		h.State, h.Detail = core.StateDegraded, "dropping posts: "+p.dropWhy
	case p.lastFail != "":
		h.State, h.Detail = core.StateDegraded, "last message failed: "+p.lastFail
	}
	return h
}
