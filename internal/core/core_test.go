package core_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
)

func TestOn(t *testing.T) {
	t.Parallel()
	s := &core.Subscriptions{}
	var got snowflake.ID
	core.On(s, func(e *events.GuildMessageDelete) snowflake.ID { return e.ChannelID },
		func(_ context.Context, e *events.GuildMessageDelete) error {
			got = e.MessageID
			return nil
		})
	core.On(s, nil, func(context.Context, *events.GuildMemberJoin) error { return nil })

	subs := s.List()
	if len(subs) != 2 {
		t.Fatalf("%d subscriptions, want 2", len(subs))
	}
	if subs[0].Event != reflect.TypeFor[*events.GuildMessageDelete]() || subs[1].Key != nil {
		t.Errorf("subscriptions = %+v", subs)
	}
	ev := &events.GuildMessageDelete{GenericGuildMessage: &events.GenericGuildMessage{ChannelID: 7, MessageID: 9}}
	if k := subs[0].Key(ev); k != 7 {
		t.Errorf("key = %d, want the channel", k)
	}
	if err := subs[0].Handle(t.Context(), ev); err != nil || got != 9 {
		t.Errorf("handle: %v, got %d", err, got)
	}
}

func TestEvery(t *testing.T) {
	t.Parallel()
	errRun := errors.New("run failed")
	tests := []struct {
		name    string
		failOn  int // run that fails; 0 never
		wantErr error
		runs    int
	}{
		{name: "runs now and again until ctx ends", runs: 3},
		{name: "an error ends Run", failOn: 2, wantErr: errRun, runs: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runs := 0
			intervals := 0
			j := core.Every("tick", func() time.Duration {
				intervals++
				return time.Nanosecond
			}, func(context.Context) error {
				runs++
				if runs == tt.failOn {
					return errRun
				}
				if runs == 3 {
					cancel()
				}
				return nil
			})
			err := j.Run(ctx)
			if !errors.Is(err, tt.wantErr) || runs != tt.runs || j.Name != "tick" {
				t.Errorf("Run = %v after %d runs, want %v after %d", err, runs, tt.wantErr, tt.runs)
			}
			if intervals != tt.runs-1 {
				t.Errorf("interval read %d times for %d runs", intervals, runs)
			}
		})
	}
}

func TestEveryClampsInterval(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{}, 2)
	j := core.Every("tick", func() time.Duration { return 0 }, func(context.Context) error {
		ran <- struct{}{}
		return nil
	})
	done := make(chan error)
	go func() { done <- j.Run(ctx) }()
	<-ran
	cancel() // within the clamped second: a zero interval would have run again at once
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
	if len(ran) != 0 {
		t.Errorf("ran again with a zero interval, want it clamped to a second")
	}
}

type settings struct{ n int }

func (s settings) Validate() error { return nil }

func TestFixed(t *testing.T) {
	t.Parallel()
	src := core.Fixed(settings{n: 3})
	if got := src.Current(); got.n != 3 {
		t.Errorf("Current = %+v", got)
	}
}

func TestSharedValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		s    core.Shared
		want string // the FieldError's text; "" means valid
	}{
		{name: "empty", s: core.Shared{}},
		{name: "roles", s: core.Shared{StaffRoles: []snowflake.ID{1, 2}}},
		{name: "zero role", s: core.Shared{StaffRoles: []snowflake.ID{0}}, want: "staff_roles: zero role ID"},
		{name: "repeated role", s: core.Shared{StaffRoles: []snowflake.ID{1, 1}}, want: "staff_roles: 1 listed twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.s.Validate()
			var fe core.FieldError
			if tt.want == "" {
				if err != nil {
					t.Errorf("Validate = %v, want nil", err)
				}
				return
			}
			if !errors.As(err, &fe) || fe.Field != "staff_roles" || err.Error() != tt.want {
				t.Errorf("Validate = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestFieldError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err  core.FieldError
		want string
	}{
		{core.FieldError{Field: "dup_window", Msg: "must be above 0"}, "dup_window: must be above 0"},
		{core.FieldError{Msg: "group-level"}, "group-level"},
	}
	for _, tt := range tests {
		if got := tt.err.Error(); got != tt.want {
			t.Errorf("Error() = %q, want %q", got, tt.want)
		}
	}
}

func TestStrings(t *testing.T) {
	t.Parallel()
	got := []string{
		core.Pass.String(), core.Claim.String(), core.Drop.String(), core.Verdict(9).String(),
		core.StateOK.String(), core.StateDegraded.String(), core.StateDown.String(), core.State(9).String(),
	}
	want := "pass claim drop unknown ok degraded down unknown"
	if strings.Join(got, " ") != want {
		t.Errorf("strings = %v, want %s", got, want)
	}
}

func TestLogChannelsString(t *testing.T) {
	t.Parallel()
	c := core.LogChannels{Messages: 1, Members: 2, MemberUpdates: 3, Mod: 4}
	if got := c.String(); got != "messages=1 members=2 member_updates=3 mod=4" {
		t.Errorf("String() = %q", got)
	}
}
