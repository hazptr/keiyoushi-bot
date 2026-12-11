package core

// State is a module's overall health.
type State int

const (
	// StateOK is working normally.
	StateOK State = iota
	// StateDegraded is working with losses: events dropped, a dependency slow.
	StateDegraded
	// StateDown is not working.
	StateDown
)

// String names the state for /status and logs.
func (s State) String() string {
	switch s {
	case StateOK:
		return "ok"
	case StateDegraded:
		return "degraded"
	case StateDown:
		return "down"
	default:
		return "unknown"
	}
}

// Health is what a Reporter says about itself.
type Health struct {
	State State
	// Detail is one line; "" when OK.
	Detail string
	Fields []Field
}

// Field is one name/value pair of a health report.
type Field struct {
	Name  string
	Value string
}

// HostStats is what the host measured for a module since start.
type HostStats struct {
	// Handled counts finished handler, chain step and interaction calls, failed ones too.
	Handled int64
	// Errors counts calls that returned an error.
	Errors int64
	// Panics counts calls that panicked.
	Panics int64
	// Queued is the number of events waiting in the module's shards now.
	Queued int64
	// Dropped counts events dropped because a shard's queue was full.
	Dropped int64
	// Discarded counts events still queued when shutdown ran out of time.
	Discarded int64
	// JobRestarts counts job restarts after an error or panic.
	JobRestarts int64
}

// ModuleHealth is a module's report plus what the host measured.
type ModuleHealth struct {
	Module string
	Health Health
	Host   HostStats
}
