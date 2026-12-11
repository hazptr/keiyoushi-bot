package antispam

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/discordtest"
)

const (
	appID   = snowflake.ID(1215000000000000090)
	clicker = snowflake.ID(1215000000000000021) // another member, using a button on userID's app message
)

type owners = map[discord.ApplicationIntegrationType]snowflake.ID

// userInstalled are the owners of an app userID installed on their account.
func userInstalled() owners {
	return owners{discord.ApplicationIntegrationTypeUserInstall: userID}
}

// appMessage is a message an app posted in answer to by's command or click, authorised by owners.
func appMessage(n int, channelID snowflake.ID, content string, by snowflake.ID, own owners) discord.Message {
	app, name := appID, "someone"
	if by == userID {
		name = username
	}
	return discord.Message{
		ID:        messageID(n),
		ChannelID: channelID,
		Content:   content,
		Type:      discord.MessageTypeSlashCommand,
		Author:    discord.User{ID: app, Username: "some_app", Bot: true},
		WebhookID: &app,
		InteractionMetadata: &discord.InteractionMetadata{
			ID: snowflake.ID(1215000000000000091), Type: discord.InteractionTypeApplicationCommand,
			User: discord.User{ID: by, Username: name}, AuthorizingIntegrationOwners: own,
		},
	}
}

// TestUserInstalledApps: what a user-installed app posts counts as the installing user's
// message, whoever clicked; the app's message is deleted since the ban doesn't remove it. Their
// roles come from the cache, else from Discord; when neither answers, nothing is done. A
// guild-installed app's messages stay exempt like any bot's.
func TestUserInstalledApps(t *testing.T) {
	t.Parallel()
	member := func(roles ...snowflake.ID) *discord.Member {
		return &discord.Member{User: discord.User{ID: userID, Username: username}, RoleIDs: roles}
	}
	banned := []string{"AddBan", "DeleteMessage", "CreateMessage"}
	tests := []struct {
		name      string
		by        snowflake.ID
		owners    owners
		cached    *discord.Member
		fetched   *discord.Member // nil: the fetch fails
		wantCalls []string
		wantWarns int
	}{
		{name: "cached member", by: userID, owners: userInstalled(), cached: member(plainRole), wantCalls: banned},
		{name: "clicked by another member", by: clicker, owners: userInstalled(), cached: member(plainRole), wantCalls: banned},
		{name: "cached staff", by: userID, owners: userInstalled(), cached: member(staffRole)},
		{
			name: "uncached, not staff", by: clicker, owners: userInstalled(), fetched: member(plainRole),
			wantCalls: append([]string{"GetMember"}, banned...),
		},
		{name: "uncached staff", by: userID, owners: userInstalled(), fetched: member(modPermRole), wantCalls: []string{"GetMember"}},
		{name: "uncached, fetch fails", by: userID, owners: userInstalled(), wantCalls: []string{"GetMember"}, wantWarns: 1},
		{name: "guild-installed", by: userID, owners: owners{discord.ApplicationIntegrationTypeGuildInstall: guildID}},
		{
			name: "installed both ways", by: userID, cached: member(plainRole),
			owners: owners{discord.ApplicationIntegrationTypeGuildInstall: guildID, discord.ApplicationIntegrationTypeUserInstall: userID},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, baseConfig())
			if tt.cached != nil {
				m := *tt.cached
				m.GuildID = guildID
				h.client.Caches.AddMember(m)
			}
			if tt.fetched != nil {
				h.rest.SetMember(*tt.fetched)
			}
			msg := appMessage(1, honeypotCh, spamText, tt.by, tt.owners)

			h.send(msg)

			if got := h.rest.Methods(); !slices.Equal(got, tt.wantCalls) {
				t.Fatalf("REST calls = %v, want %v", got, tt.wantCalls)
			}
			for _, c := range h.rest.Calls() {
				switch c.Method {
				case discordtest.MethodAddBan, discordtest.MethodGetMember:
					if c.UserID != userID {
						t.Errorf("%s of %d, want the installing user %d", c.Method, c.UserID, userID)
					}
				case discordtest.MethodDeleteMessage:
					if c.ChannelID != honeypotCh || c.MessageID != msg.ID || c.Reason != honeypotReason {
						t.Errorf("delete = %+v, want the app's message", c)
					}
				}
			}
			if n := h.logs.count(slog.LevelWarn); n != tt.wantWarns {
				t.Errorf("warnings = %d, want %d", n, tt.wantWarns)
			}
			if n := h.logs.errors(); n != 0 {
				t.Errorf("error logs = %d, want none", n)
			}
			if len(tt.wantCalls) == 0 || tt.wantCalls[len(tt.wantCalls)-1] != "CreateMessage" {
				return
			}
			embed := h.rest.Created()[0].Message.Embeds[0]
			wantDesc := fmt.Sprintf("<@%d> spam\\_bot (`%d`) in <#%d>", userID, userID, honeypotCh)
			if embed.Description[:len(wantDesc)] != wantDesc {
				t.Errorf("description = %q, want it to name the installing user", embed.Description)
			}
			if len(embed.Fields) == 0 || embed.Fields[0].Name != "Via app" || embed.Fields[0].Value != fmt.Sprintf("<@%d>", appID) {
				t.Errorf("fields = %+v, want Via app first", embed.Fields)
			}
		})
	}
}

// TestUserInstalledAppDeleteFails: a failed delete of the app's message is in the alert and
// logged; the ban stands.
func TestUserInstalledAppDeleteFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	h.client.Caches.AddMember(discord.Member{GuildID: guildID, User: discord.User{ID: userID, Username: username}})
	errRest := errors.New("403 Forbidden: Missing Permissions")
	h.rest.Fail(discordtest.MethodDeleteMessage, errRest)
	msg := appMessage(1, honeypotCh, spamText, userID, userInstalled())

	h.send(msg)

	if n := h.logs.errors(); n != 1 {
		t.Errorf("error logs = %d, want 1", n)
	}
	embed := h.rest.Created()[0].Message.Embeds[0]
	if embed.Title != "Honeypot: banned" {
		t.Errorf("title = %q", embed.Title)
	}
	want := fmt.Sprintf("delete %d: %v", msg.ID, errRest)
	if f := embed.Fields[len(embed.Fields)-1]; f.Name != "Error" || f.Value != want {
		t.Errorf("last field = %+v, want Error %q", f, want)
	}
	if hits := h.hits(t); len(hits) != 1 || hits[0].Error != nil {
		t.Errorf("hits = %+v, want one without a ban error", hits)
	}
}

// TestUserInstalledAppDuplicates: copies posted through the user's app, whoever clicked, count
// towards the installing user's run, and the app's copies are deleted.
func TestUserInstalledAppDuplicates(t *testing.T) {
	t.Parallel()
	h := newHarness(t, baseConfig())
	h.client.Caches.AddMember(discord.Member{GuildID: guildID, User: discord.User{ID: userID, Username: username}})
	h.send(message(1, chanA, dupText))
	h.send(appMessage(2, chanB, dupText, clicker, userInstalled()))
	h.send(appMessage(3, chanC, dupText, userID, userInstalled()))

	var timedOut []snowflake.ID
	for _, c := range h.rest.Calls() {
		if c.Method == discordtest.MethodUpdateMember {
			timedOut = append(timedOut, c.UserID)
		}
	}
	if !slices.Equal(timedOut, []snowflake.ID{userID}) {
		t.Errorf("timed out %v, want the installing user", timedOut)
	}
	if want := []snowflake.ID{messageID(1), messageID(2), messageID(3)}; !slices.Equal(deletedIDs(h), want) {
		t.Errorf("deleted %v, want %v", deletedIDs(h), want)
	}
}
