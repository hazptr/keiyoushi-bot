package core

import "github.com/disgoorg/disgo/events"

// Message is a guild message passing through the chain.
type Message struct {
	Event *events.GuildMessageCreate
	// Claimed names the module that claimed the message; "" if none has.
	Claimed string
}

// Verdict is a chain step's decision about a message.
type Verdict int

const (
	// Pass leaves the message to later steps. A detection in shadow mode passes: shadow mode
	// never claims or drops.
	Pass Verdict = iota
	// Claim marks the message answered; later steps still run and see Claimed. The first
	// claim wins.
	Claim
	// Drop marks the message spam; the chain stops.
	Drop
)

// String names the verdict for logs.
func (v Verdict) String() string {
	switch v {
	case Pass:
		return "pass"
	case Claim:
		return "claim"
	case Drop:
		return "drop"
	default:
		return "unknown"
	}
}
