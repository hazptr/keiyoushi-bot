package cases

import (
	"fmt"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/discordfmt"
)

// Every member-facing string of the case embed, kept here so they can move to message IDs.

// Field names of the case embed.
const (
	fieldMember       = "Member"
	fieldModerator    = "Moderator"
	fieldSource       = "Source"
	fieldExpires      = "Expires"
	fieldActive       = "Active"
	fieldReason       = "Reason"
	fieldReasonEdited = "Reason edited"
	valueInactive     = "No"
	valueNoReason     = "None"
	sourceAntispam    = "Anti-spam"
	sourceAuditLog    = "Audit log"
)

// actionLabels names each action for people; an action not listed is shown as stored.
func actionLabels() map[string]string {
	return map[string]string{
		"warn": "warning", "note": "note", "timeout": "timeout", "untimeout": "timeout removed", "kick": "kick",
		"ban": "ban", "tempban": "temporary ban", "unban": "unban", "softban": "softban",
	}
}

// msgTitle is a case's title: "Case 42: warning".
func msgTitle(number int, actionLabel string) string {
	return fmt.Sprintf("Case %d: %s", number, actionLabel)
}

// msgExpires is the Expires field: the date and the relative time.
func msgExpires(at time.Time) string {
	return fmt.Sprintf("%s (%s)", discordfmt.Full(at), discordfmt.Relative(at))
}

// msgReasonEdited is the Reason edited field: who and when.
func msgReasonEdited(by snowflake.ID, at time.Time) string {
	return fmt.Sprintf("<@%d> %s", by, discordfmt.Full(at))
}
