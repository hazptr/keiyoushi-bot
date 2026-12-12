package core_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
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

// TestIsStaff: the owner, Administrators and staff-role members are staff; moderator
// permissions and other roles (an exempt role included) are not.
func TestIsStaff(t *testing.T) {
	t.Parallel()
	const (
		owner      = snowflake.ID(10)
		user       = snowflake.ID(20)
		staffRole  = snowflake.ID(100)
		otherStaff = snowflake.ID(101)
		plainRole  = snowflake.ID(200)
		exemptRole = snowflake.ID(300)
	)
	shared := core.Shared{StaffRoles: []snowflake.ID{staffRole, otherStaff}}
	plain := discord.PermissionSendMessages | discord.PermissionViewChannel
	moderator := discord.PermissionManageGuild | discord.PermissionBanMembers | discord.PermissionKickMembers |
		discord.PermissionModerateMembers | discord.PermissionManageMessages
	tests := []struct {
		name   string
		shared core.Shared
		m      core.Member
		want   bool
	}{
		{"owner", shared, core.Member{UserID: owner, GuildOwnerID: owner, Permissions: plain}, true},
		{"owner, no staff roles set", core.Shared{}, core.Member{UserID: owner, GuildOwnerID: owner}, true},
		{"administrator", core.Shared{}, core.Member{UserID: user, GuildOwnerID: owner, Permissions: discord.PermissionAdministrator}, true},
		{"staff role", shared, core.Member{UserID: user, GuildOwnerID: owner, RoleIDs: []snowflake.ID{plainRole, otherStaff}, Permissions: plain}, true},
		{"plain member", shared, core.Member{UserID: user, GuildOwnerID: owner, RoleIDs: []snowflake.ID{plainRole}, Permissions: plain}, false},
		{"exempt role", shared, core.Member{UserID: user, GuildOwnerID: owner, RoleIDs: []snowflake.ID{exemptRole}, Permissions: plain}, false},
		{"moderator permissions", shared, core.Member{UserID: user, GuildOwnerID: owner, RoleIDs: []snowflake.ID{plainRole}, Permissions: moderator}, false},
		{"staff role not configured", core.Shared{}, core.Member{UserID: user, GuildOwnerID: owner, RoleIDs: []snowflake.ID{staffRole}}, false},
		{"owner unknown", shared, core.Member{}, false},
	}
	for _, tt := range tests {
		if got := tt.shared.IsStaff(tt.m); got != tt.want {
			t.Errorf("%s: IsStaff = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestMemberFromCache: the owner comes from the cached guild and permissions from the cached
// roles; a guild or role the cache lacks is an error, so callers don't guess.
func TestMemberFromCache(t *testing.T) {
	t.Parallel()
	const (
		guild     = snowflake.ID(1)
		owner     = snowflake.ID(10)
		user      = snowflake.ID(20)
		adminRole = snowflake.ID(100)
		modRole   = snowflake.ID(101)
		unknown   = snowflake.ID(102)
	)
	c := discordtest.Caches()
	c.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: guild, OwnerID: owner}})
	c.AddRole(discord.Role{ID: adminRole, GuildID: guild, Permissions: discord.PermissionAdministrator})
	c.AddRole(discord.Role{ID: modRole, GuildID: guild, Permissions: discord.PermissionBanMembers})
	tests := []struct {
		name    string
		guild   snowflake.ID
		user    snowflake.ID
		member  *discord.Member
		want    core.Member
		wantErr bool
	}{
		{"no member data", guild, user, nil, core.Member{UserID: user, GuildOwnerID: owner}, false},
		{
			"admin", guild, user, &discord.Member{RoleIDs: []snowflake.ID{adminRole}},
			core.Member{UserID: user, GuildOwnerID: owner, RoleIDs: []snowflake.ID{adminRole}, Permissions: discord.PermissionsAll},
			false,
		},
		{
			"moderator", guild, user, &discord.Member{RoleIDs: []snowflake.ID{modRole}},
			core.Member{UserID: user, GuildOwnerID: owner, RoleIDs: []snowflake.ID{modRole}, Permissions: discord.PermissionBanMembers},
			false,
		},
		{"guild not cached", 2, user, nil, core.Member{}, true},
		{"role not cached", guild, user, &discord.Member{RoleIDs: []snowflake.ID{modRole, unknown}}, core.Member{}, true},
	}
	for _, tt := range tests {
		got, err := core.MemberFromCache(c, tt.guild, tt.user, tt.member)
		if (err != nil) != tt.wantErr || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: MemberFromCache = %+v, %v; want %+v, error %v", tt.name, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestHasAnyRole(t *testing.T) {
	t.Parallel()
	tests := []struct {
		roles, list []snowflake.ID
		want        bool
	}{
		{[]snowflake.ID{1, 2}, []snowflake.ID{3, 2}, true},
		{[]snowflake.ID{1}, []snowflake.ID{2}, false},
		{nil, []snowflake.ID{1}, false},
		{[]snowflake.ID{1}, nil, false},
	}
	for _, tt := range tests {
		if got := core.HasAnyRole(tt.roles, tt.list); got != tt.want {
			t.Errorf("HasAnyRole(%v, %v) = %v, want %v", tt.roles, tt.list, got, tt.want)
		}
	}
}

func TestCheckRoles(t *testing.T) {
	t.Parallel()
	errs := core.CheckRoles("exempt_roles", []snowflake.ID{1, 0, 1, 2})
	got := make([]core.FieldError, 0, len(errs))
	for _, err := range errs {
		var fe core.FieldError
		if !errors.As(err, &fe) {
			t.Fatalf("%v is not a FieldError", err)
		}
		got = append(got, fe)
	}
	want := []core.FieldError{
		{Field: "exempt_roles", Msg: "zero role ID"},
		{Field: "exempt_roles", Msg: "1 listed twice"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("CheckRoles = %v, want %v", got, want)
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
