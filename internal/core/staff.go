package core

import (
	"fmt"
	"slices"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// Member is what the staff rule reads about a member of the guild.
type Member struct {
	UserID       snowflake.ID
	RoleIDs      []snowflake.ID
	Permissions  discord.Permissions // server-wide, from the member's roles
	GuildOwnerID snowflake.ID        // the guild's owner; 0 if unknown
}

// IsStaff is the bot's one staff rule: the guild's owner, a member with Administrator, or a
// member with a role in StaffRoles. Every module and editor asks it; other permissions don't
// make anyone staff.
func (s Shared) IsStaff(m Member) bool {
	if m.GuildOwnerID != 0 && m.UserID == m.GuildOwnerID {
		return true
	}
	return m.Permissions.Has(discord.PermissionAdministrator) || HasAnyRole(m.RoleIDs, s.StaffRoles)
}

// HasAnyRole reports whether any of roles is in list: a staff role, or a feature's exempt role.
func HasAnyRole(roles, list []snowflake.ID) bool {
	return slices.ContainsFunc(roles, func(r snowflake.ID) bool { return slices.Contains(list, r) })
}

// MemberCache is what MemberFromCache reads from the gateway caches (the client's Caches).
type MemberCache interface {
	Guild(guildID snowflake.ID) (discord.CacheGuild, bool)
	Role(guildID, roleID snowflake.ID) (discord.Role, bool)
	MemberPermissions(member discord.Member) discord.Permissions
}

// MemberFromCache is the staff rule's view of user userID in guildID: the guild's owner from
// the cache, and the member's roles and server-wide permissions (from the cached roles, channel
// overwrites aside). member may be nil when the caller has no member data: no roles then. An
// error means the guild or one of the member's roles isn't cached, so the rule can't be
// applied; callers treat the member as unknown and don't act.
func MemberFromCache(c MemberCache, guildID, userID snowflake.ID, member *discord.Member) (Member, error) {
	g, ok := c.Guild(guildID)
	if !ok {
		return Member{}, fmt.Errorf("guild %d not cached", guildID)
	}
	m := Member{UserID: userID, GuildOwnerID: g.OwnerID}
	if member == nil {
		return m, nil
	}
	for _, r := range member.RoleIDs {
		if _, ok := c.Role(guildID, r); !ok {
			return Member{}, fmt.Errorf("role %d of member %d not cached", r, userID)
		}
	}
	mem := *member
	mem.User.ID = userID
	mem.GuildID = guildID
	m.RoleIDs = mem.RoleIDs
	m.Permissions = c.MemberPermissions(mem)
	return m, nil
}
