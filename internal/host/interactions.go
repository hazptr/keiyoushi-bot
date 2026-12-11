package host

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
)

// Text of the host's own interaction answers.
const (
	errorReply    = "Something went wrong; the error has been logged."
	notFoundReply = "This no longer works."
)

// ack is how far an interaction has been acknowledged.
type ack int32

const (
	ackNone ack = iota
	ackDeferredCreate
	ackDeferredUpdate
	ackAnswered
)

// setupMux gives the root router the host's error handler and a NotFound answer, so disgo's
// defaults (which log through the client and leave the user with "did not respond") never run.
func (h *Host) setupMux() {
	h.mux.DefaultContext(func() context.Context { return h.base })
	h.mux.Error(func(e *handler.InteractionEvent, err error) {
		kind, path := interactionPath(e.Interaction)
		h.log.ErrorContext(e.Ctx, "interaction routing failed", slog.String("kind", kind),
			slog.String("path", path), slog.Any("err", err))
	})
	h.mux.NotFound(func(e *handler.InteractionEvent) error {
		h.notFound.Add(1)
		kind, path := interactionPath(e.Interaction)
		h.log.InfoContext(e.Ctx, "interaction not found", slog.String("kind", kind), slog.String("path", path))
		ctx, cancel := h.withTimeout(e.Ctx, replyTimeout)
		defer cancel()
		e.Ctx = ctx
		return h.answer(e, ackNone, notFoundReply)
	})
}

// onInteraction runs an interaction through the router on a goroutine of its own, counted for
// Shutdown.
func (h *Host) onInteraction(ev *events.InteractionCreate) {
	if g := ev.GuildID(); g == nil || *g != h.cfg.GuildID {
		return
	}
	h.mu.RLock()
	if !h.started || h.stopping {
		h.mu.RUnlock()
		return
	}
	if h.cfg.Inline {
		h.mu.RUnlock()
		h.route(ev)
		return
	}
	h.active.Add(1)
	h.interactions.Go(func() {
		defer h.active.Add(-1)
		h.route(ev)
	})
	h.mu.RUnlock()
}

// route runs the router. The mount middleware recovers handler panics; this catches the rest
// (the router itself, NotFound), since a panic here would end the process.
func (h *Host) route(ev *events.InteractionCreate) {
	defer func() {
		if p := recover(); p != nil {
			kind, path := interactionPath(ev.Interaction)
			h.log.Error("interaction routing panicked", slog.String("kind", kind), slog.String("path", path),
				slog.Any("panic", p), slog.String("stack", string(debug.Stack())))
		}
	}()
	h.mux.OnEvent(ev)
}

// guard is the middleware of one Command or Interactive mount. It bounds the interaction with
// the module context and timeout (2 s for autocomplete), records the acknowledgement through
// Respond, recovers panics, and answers an error or panic so the user isn't left with "did not
// respond". It returns nil after answering: the error is logged once, here.
func (h *Host) guard(m *module, timeout time.Duration) handler.Middleware {
	return func(next handler.Handler) handler.Handler {
		return func(e *handler.InteractionEvent) error {
			kind, path := interactionPath(e.Interaction)
			d := timeout
			if e.Type() == discord.InteractionTypeAutocomplete {
				d = autocompleteTimeout
			}
			ctx, cancel := h.withTimeout(e.Ctx, d)
			defer cancel()
			e.Ctx = ctx

			var state atomic.Int32
			respond := e.Respond
			e.Respond = func(t discord.InteractionResponseType, data discord.InteractionResponseData,
				opts ...rest.RequestOpt,
			) error {
				err := respond(t, data, opts...)
				if err == nil {
					state.Store(int32(ackOf(t)))
				}
				return err
			}

			what := kind + " " + path
			defer h.running.add(call{module: m.name, what: what, since: h.now()})()
			defer m.c.handled.Add(1)
			if !h.run(ctx, m, kindInteraction, what, func(context.Context) error { return next(e) }) {
				return nil
			}
			h.replyError(e, m, ack(state.Load()), what)
			return nil
		}
	}
}

func ackOf(t discord.InteractionResponseType) ack {
	switch t {
	case discord.InteractionResponseTypeDeferredCreateMessage:
		return ackDeferredCreate
	case discord.InteractionResponseTypeDeferredUpdateMessage:
		return ackDeferredUpdate
	default:
		return ackAnswered
	}
}

// replyError tells the user a call failed, on a fresh 5 s context: the interaction's own may
// have expired, which is often why it failed.
func (h *Host) replyError(e *handler.InteractionEvent, m *module, state ack, what string) {
	ctx, cancel := h.withTimeout(context.WithoutCancel(e.Ctx), replyTimeout)
	defer cancel()
	e.Ctx = ctx
	if err := h.answer(e, state, errorReply); err != nil {
		m.log.ErrorContext(ctx, "error reply failed", slog.String("event", what), slog.Any("err", err))
	}
}

// answer sends text in the way the acknowledgement state allows: an ephemeral message when
// nothing was sent; an edit of the original response after DeferCreateMessage; an ephemeral
// follow-up after DeferUpdateMessage or an answer, since editing would overwrite the
// component's message. Autocomplete can only answer choices: none, if not answered yet.
func (h *Host) answer(e *handler.InteractionEvent, state ack, text string) error {
	var err error
	switch {
	case e.Type() == discord.InteractionTypeAutocomplete:
		if state == ackNone {
			err = e.AutocompleteResult([]discord.AutocompleteChoice{})
		}
	case state == ackNone:
		err = e.CreateMessage(discord.NewMessageCreate().WithContent(text).WithEphemeral(true))
	case state == ackDeferredCreate:
		_, err = e.UpdateInteractionResponse(discord.NewMessageUpdate().WithContent(text))
	default:
		_, err = e.CreateFollowupMessage(discord.NewMessageCreate().WithContent(text).WithEphemeral(true))
	}
	if err != nil {
		return fmt.Errorf("answer interaction: %w", err)
	}
	return nil
}

// interactionPath is the kind of an interaction and its router path, as handler.Mux computes
// it.
func interactionPath(i discord.Interaction) (kind, path string) {
	switch i := i.(type) {
	case discord.ApplicationCommandInteraction:
		if d, ok := i.Data.(discord.SlashCommandInteractionData); ok {
			return "slash", d.CommandPath()
		}
		return "command", "/" + i.Data.CommandName()
	case discord.AutocompleteInteraction:
		return "autocomplete", i.Data.CommandPath()
	case discord.ComponentInteraction:
		return "component", i.Data.CustomID()
	case discord.ModalSubmitInteraction:
		return "modal", i.Data.CustomID
	default:
		return "interaction", ""
	}
}
