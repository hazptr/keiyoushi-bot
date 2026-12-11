package core

import (
	"context"
	"reflect"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/snowflake/v2"
)

// Subscriptions collects a Listener's event handlers. The host hands one to Listen and reads
// it back with List.
type Subscriptions struct {
	subs []Subscription
}

// Subscription is one handler registered with On, with the event type erased.
type Subscription struct {
	// Event is the event's type, *events.X.
	Event reflect.Type
	// Key orders events: same non-zero key, gateway order, one at a time. Nil spreads them.
	Key func(bot.Event) snowflake.ID
	// Handle runs the handler; the event is always of type Event.
	Handle func(ctx context.Context, e bot.Event) error
}

// On subscribes h to events of type E. Events with the same non-zero key reach h in gateway
// order, one at a time; a nil key (or a zero key) spreads them over the shards. Keys are
// snowflakes, unique across kinds, so a module may key some events by channel and others by
// user. Key functions run on the gateway loop: keep them fast and pure (read a field of the
// event, nothing else).
func On[E bot.Event](s *Subscriptions,
	key func(E) snowflake.ID,
	h func(ctx context.Context, e E) error,
) {
	sub := Subscription{Event: reflect.TypeFor[E]()}
	if key != nil {
		sub.Key = func(e bot.Event) snowflake.ID {
			ev, _ := e.(E) // the host only passes events of type E
			return key(ev)
		}
	}
	if h != nil {
		sub.Handle = func(ctx context.Context, e bot.Event) error {
			ev, _ := e.(E) // the host only passes events of type E
			return h(ctx, ev)
		}
	}
	s.subs = append(s.subs, sub)
}

// List returns the handlers registered with On, in order.
func (s *Subscriptions) List() []Subscription {
	out := make([]Subscription, len(s.subs))
	copy(out, s.subs)
	return out
}
