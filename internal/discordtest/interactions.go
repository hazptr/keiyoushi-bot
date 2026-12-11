package discordtest

import (
	"fmt"
	"sync"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

// Response is one recorded interaction response.
type Response struct {
	Type discord.InteractionResponseType
	Data discord.InteractionResponseData
	// HasDeadline and CtxDone describe the context the response was sent with, as in Call.
	HasDeadline bool
	CtxDone     bool
}

// Responses records what an interaction answered through its Respond function. It is safe
// for concurrent use.
type Responses struct {
	mu   sync.Mutex
	all  []Response
	fail error
}

// Fail makes every later response fail with err.
func (r *Responses) Fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = err
}

// All returns the recorded responses in order, failed ones included.
func (r *Responses) All() []Response {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Response, len(r.all))
	copy(out, r.all)
	return out
}

func (r *Responses) respond(t discord.InteractionResponseType, data discord.InteractionResponseData,
	opts ...rest.RequestOpt,
) error {
	var hasDeadline, ctxDone bool
	if _, ctx := inspect(opts); ctx != nil {
		_, hasDeadline = ctx.Deadline()
		ctxDone = ctx.Err() != nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, Response{Type: t, Data: data, HasDeadline: hasDeadline, CtxDone: ctxDone})
	return r.fail
}

// Interaction builds an INTERACTION_CREATE event from Discord's JSON for the interaction, with
// a Respond that records into the returned Responses. Interaction data types have unexported
// fields, so JSON is the only way to build them. A malformed payload panics: it is a bug in the
// test.
func Interaction(c *bot.Client, payload string) (*events.InteractionCreate, *Responses) {
	i, err := discord.UnmarshalInteraction([]byte(payload))
	if err != nil {
		panic(fmt.Sprintf("discordtest: interaction JSON: %v", err)) //nolint:forbidigo // a broken test fixture
	}
	got := &Responses{}
	return &events.InteractionCreate{
		GenericEvent: events.NewGenericEvent(c, 0, 0),
		Interaction:  i,
		Respond:      got.respond,
	}, got
}

// Slash is Interaction for a slash command; it panics unless payload is one.
func Slash(c *bot.Client, payload string) (*events.InteractionCreate, *Responses) {
	ev, got := Interaction(c, payload)
	ac, ok := ev.Interaction.(discord.ApplicationCommandInteraction)
	if !ok {
		panic("discordtest: Slash: not an application command") //nolint:forbidigo // a broken test fixture
	}
	if _, ok := ac.Data.(discord.SlashCommandInteractionData); !ok {
		panic("discordtest: Slash: not a slash command") //nolint:forbidigo // a broken test fixture
	}
	return ev, got
}
