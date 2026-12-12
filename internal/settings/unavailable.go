package settings

import (
	"context"
	"strings"

	"github.com/hazptr/kei-kun/internal/core"
)

// Unavailable stands in for a module whose settings are invalid, so it isn't built: same
// name, and a Reporter that is Down with the problems as its detail, one health field each.
func Unavailable(module string, problems []core.FieldError) core.Module {
	return unavailable{name: module, problems: append([]core.FieldError(nil), problems...)}
}

type unavailable struct {
	name     string
	problems []core.FieldError
}

var _ core.Reporter = unavailable{}

func (u unavailable) Name() string { return u.name }

// Health is Down, naming each problem.
func (u unavailable) Health(context.Context) core.Health {
	msgs := make([]string, len(u.problems))
	fields := make([]core.Field, len(u.problems))
	for i, p := range u.problems {
		msgs[i] = p.Error()
		name := p.Field
		if name == "" {
			name = "settings"
		}
		fields[i] = core.Field{Name: name, Value: p.Msg()}
	}
	return core.Health{
		State:  core.StateDown,
		Detail: "invalid settings: " + strings.Join(msgs, "; "),
		Fields: fields,
	}
}
