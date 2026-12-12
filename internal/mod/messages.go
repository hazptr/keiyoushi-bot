package mod

import (
	"fmt"

	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/discordfmt"
)

// Every member-facing string of the commands, kept here so they can move to message IDs. Command
// and option names are also the interaction paths and data keys.

// Commands and their options.
const (
	cmdCase        = "case"
	cmdCaseDesc    = "One moderation case"
	optNumber      = "number"
	optNumberDesc  = "Case number"
	cmdHistory     = "history"
	cmdHistoryDesc = "A member's moderation cases"
	optMember      = "member"
	optMemberDesc  = "Member"
	buttonPrevious = "Previous"
	buttonNext     = "Next"
	msgNotStaff    = "Not staff."
)

// msgCaseNotFound answers /case for a number with no case.
func msgCaseNotFound(number int) string { return fmt.Sprintf("Case %d: not found.", number) }

// msgHistoryTitle is the /history title with the member's case count.
func msgHistoryTitle(total int) string {
	if total == 1 {
		return "History: 1 case"
	}
	return fmt.Sprintf("History: %d cases", total)
}

// msgHistoryMember is the /history line naming the member.
func msgHistoryMember(target snowflake.ID) string {
	return fmt.Sprintf("Member: %s", discordfmt.UserLine(target, ""))
}

// msgHistoryLine is one case in /history: its title, the date it was opened, its reason.
func msgHistoryLine(title string, openedUnix int64, reason string) string {
	return fmt.Sprintf("**%s** · <t:%d:d> · %s", title, openedUnix, reason)
}

// msgPage is the /history footer.
func msgPage(page, last int) string { return fmt.Sprintf("Page %d of %d", page, last) }
