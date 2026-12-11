// Package core is the contract between feature modules and the host that runs them
// (ADR 0003): the Module interface and its optional capabilities, the types they use, and
// settings sources. It holds no other logic.
//
// A module implements Name and any of the capabilities below, and asserts each one at
// compile time, because a capability whose method signature slips is silently skipped:
//
//	var _ core.Listener = (*Module)(nil)
package core

import (
	"context"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
)

// Module is one feature. Name is the only required method.
type Module interface {
	// Name is stable and unique, [a-z0-9-]: logger tag, settings key, health row, custom-ID
	// prefix.
	Name() string
}

// Commander owns top-level slash commands.
type Commander interface {
	Commands() []Command
}

// Command is one top-level slash command and the handlers for its paths.
type Command struct {
	Create discord.SlashCommandCreate
	// Timeout bounds each interaction; 0 means 30 s (autocomplete always gets 2 s).
	Timeout time.Duration
	// Mount registers one handler per full path of Create ("/tag", "/tag/create", …) and
	// its autocomplete, nothing else: components and modals go in Components. The host fails
	// registration unless each path reaches the handler registered for exactly that path, no
	// earlier command or module takes it, and no route takes a module's components. The host fails registration unless each path matches here and in no
	// earlier command or module.
	Mount func(r handler.Router)
}

// Interactive owns components and modals. The host mounts it under "/<name>", so its custom
// IDs are "/<name>/…" by construction and a pattern "/again" matches "/<name>/again".
type Interactive interface {
	Components(r handler.Router)
}

// Listener subscribes to gateway events with On. A module that is also a Trigger gets each
// guild message on both paths, concurrently: its GuildMessageCreate handler is an observer.
type Listener interface {
	Listen(s *Subscriptions)
}

// Trigger is a step in the message chain, which decides who answers a guild message. Every
// registered Trigger must be in the chain the host is given.
type Trigger interface {
	OnMessage(ctx context.Context, m *Message) (Verdict, error)
}

// Worker runs background jobs for the process lifetime.
type Worker interface {
	Jobs() []Job
}

// Limited sets a module's dispatch limits; without it the host's defaults apply.
type Limited interface {
	Limits() Limits
}

// Limits bound a module's calls. Zero values mean the host's defaults.
type Limits struct {
	// Timeout bounds each handler, chain step and component call, from when it starts (time
	// spent queued costs none); default 30 s. A Command's own Timeout wins for its
	// interactions.
	Timeout time.Duration
	// Shards is the number of goroutines for the module's subscriptions, overriding
	// host.Config.Shards.
	Shards int
}

// Reporter contributes to /status and the dashboard.
type Reporter interface {
	Health(ctx context.Context) Health
}
