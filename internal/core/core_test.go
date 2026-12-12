package core_test

import (
	"context"
	"errors"
	"reflect"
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
		{name: "zero role", s: core.Shared{StaffRoles: []snowflake.ID{0}}, want: "staff_roles: contains 0"},
		{name: "repeated role", s: core.Shared{StaffRoles: []snowflake.ID{1, 1}}, want: "staff_roles: lists 1 twice"},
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
		core.NewFieldError("exempt_roles", core.MsgContainsZero),
		core.NewFieldError("exempt_roles", core.MsgListedTwice, snowflake.ID(1)),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CheckRoles = %v, want %v", got, want)
	}
}

func TestFieldError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err       core.FieldError
		want, msg string
	}{
		{core.NewFieldError("dup_window", core.MsgAboveZero), "dup_window: must be above 0", "must be above 0"},
		{core.TextError("group-level"), "group-level", "group-level"},
		{core.TextError("100% as it is"), "100% as it is", "100% as it is"},
		{
			core.NewFieldError("delete", core.MsgAboveZeroWhen, core.KeyRef("action"), core.ValueRef("action", "softban")),
			"delete: must be above 0 when action is softban", "must be above 0 when action is softban",
		},
		{core.NewFieldError("mode", core.MsgNotChoice, core.ValueRef("mode", "a", "b")), "mode: must be one of a, b", "must be one of a, b"},
		{core.NewFieldError("ids", core.MsgListNotID, core.Quoted(`x"y`)), `ids: contains "x\"y", not an ID`, `contains "x\"y", not an ID`},
		{core.NewFieldError("span", core.MsgBetween, time.Duration(0), 7*core.Day), "span: must be between 0 and 1w", "must be between 0 and 1w"},
		{core.NewFieldError("n", core.MsgAtLeast, 2), "n: must be at least 2", "must be at least 2"},
		{core.NewFieldError("roles", core.MsgListedTwice, snowflake.ID(5)), "roles: lists 5 twice", "lists 5 twice"},
	}
	for _, tt := range tests {
		if got := tt.err.Error(); got != tt.want {
			t.Errorf("Error() = %q, want %q", got, tt.want)
		}
		if got := tt.err.Msg(); got != tt.msg {
			t.Errorf("Msg() = %q, want %q", got, tt.msg)
		}
	}
}

// TestFieldErrorRender: an editor gives its own Ref rendering and catalog; an ID the catalog
// lacks falls back to English.
func TestFieldErrorRender(t *testing.T) {
	t.Parallel()
	fe := core.NewFieldError("delete", core.MsgAboveZeroWhen, core.KeyRef("action"), core.ValueRef("action", "softban"))
	ref := func(r core.Ref) string {
		if len(r.Values) == 0 {
			return "<" + r.Key + ">"
		}
		return "[" + strings.Join(r.Values, "|") + "]"
	}
	if got, want := fe.Render(nil, ref), "must be above 0 when <action> is [softban]"; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
	// A catalog may reorder the arguments.
	other := func(id core.MsgID) string {
		if id == core.MsgAboveZeroWhen {
			return "if %[1]s = %[2]s: above 0"
		}
		return ""
	}
	if got, want := fe.Render(other, ref), "if <action> = [softban]: above 0"; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
	if got, want := core.NewFieldError("x", core.MsgAboveZero).Render(other, ref), "must be above 0"; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
}

// TestEnglishCatalog: every message is terse text to follow a setting's name, with only %s
// verbs (an editor fills them with rendered args).
func TestEnglishCatalog(t *testing.T) {
	t.Parallel()
	for id, text := range core.EnglishCatalog() {
		stripped := strings.ReplaceAll(text, "%s", "")
		if text == "" || strings.Contains(stripped, "%") || strings.HasSuffix(text, ".") ||
			strings.ToLower(text[:1]) != text[:1] {
			t.Errorf("%s: %q", id, text)
		}
		if core.English(id) != text {
			t.Errorf("English(%s) = %q", id, core.English(id))
		}
	}
	for _, id := range []core.MsgID{
		core.MsgText, core.MsgUnset, core.MsgNotBool, core.MsgNotInt, core.MsgNotDuration, core.MsgNotString,
		core.MsgNotIDOrNull, core.MsgNotIDList, core.MsgBlank, core.MsgPadded, core.MsgControl, core.MsgTooLong,
		core.MsgNotChoice, core.MsgNotID, core.MsgListNotID, core.MsgContainsZero, core.MsgListedTwice,
		core.MsgAboveZero, core.MsgAtLeast, core.MsgBetween, core.MsgAboveZeroWhen,
	} {
		if core.English(id) == "" {
			t.Errorf("%s: no English text", id)
		}
	}
	if core.English("nope") != "" {
		t.Error("English of an unknown ID isn't empty")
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
