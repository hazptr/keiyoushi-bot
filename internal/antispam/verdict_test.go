package antispam

import (
	"errors"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/discordtest"
)

// TestVerdict checks what the chain is told: a message acted on is dropped, so later steps
// (tags, levels) never see spam; shadow mode never drops.
func TestVerdict(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		shadow  bool
		failBan bool
		msgs    []discord.Message // the last one is checked
		want    core.Verdict
		wantErr bool
	}{
		{name: "plain message", msgs: []discord.Message{message(1, chanA, dupText)}, want: core.Pass},
		{name: "honeypot", msgs: []discord.Message{message(1, honeypotCh, spamText)}, want: core.Drop},
		{
			name: "honeypot, ban fails", failBan: true, msgs: []discord.Message{message(1, honeypotCh, spamText)},
			want: core.Drop, wantErr: true,
		},
		{name: "honeypot, shadow", shadow: true, msgs: []discord.Message{message(1, honeypotCh, spamText)}, want: core.Pass},
		{name: "duplicates", msgs: []discord.Message{
			message(1, chanA, dupText), message(2, chanB, dupText), message(3, chanC, dupText),
		}, want: core.Drop},
		{name: "duplicates, shadow", shadow: true, msgs: []discord.Message{
			message(1, chanA, dupText), message(2, chanB, dupText), message(3, chanC, dupText),
		}, want: core.Pass},
		{name: "staff", msgs: []discord.Message{func() discord.Message {
			m := message(1, honeypotCh, spamText)
			m.Member.RoleIDs = []snowflake.ID{staffRole}
			return m
		}()}, want: core.Pass},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			cfg.Shadow = tt.shadow
			h := newHarness(t, cfg)
			if tt.failBan {
				h.rest.Fail(discordtest.MethodAddBan, errors.New("403"))
			}
			var (
				v   core.Verdict
				err error
			)
			for _, m := range tt.msgs {
				v, err = h.svc.m.OnMessage(t.Context(), &core.Message{Event: discordtest.GuildMessage(h.client, m)})
			}
			if v != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("OnMessage = %v, %v; want %v, error %v", v, err, tt.want, tt.wantErr)
			}
		})
	}
}
