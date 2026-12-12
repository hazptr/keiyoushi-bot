package mod

import (
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/hazptr/kei-kun/internal/cases"
	"github.com/hazptr/kei-kun/internal/discordfmt"
)

// historyReason bounds each case's reason in the /history list.
const historyReason = 100

// HistoryView is one page of /history: one embed and, when there is more than one page, the
// buttons to turn it.
type HistoryView struct {
	Embeds     []discord.Embed
	Components []discord.LayoutComponent
}

// History builds the /history message for page p of target's cases: a title with the count,
// the member, a line per case (number, action, date, reason on one line) and the page number,
// plus Previous and Next buttons (custom ID "/mod/history/<user>/<page>"), disabled at either
// end.
func History(target snowflake.ID, p cases.Page) HistoryView {
	page, last := p.Number, p.Pages
	lines := []string{msgHistoryMember(target)}
	if len(p.Cases) > 0 {
		lines = append(lines, "")
	}
	for i := range p.Cases {
		c := &p.Cases[i]
		oneLine := *c
		oneLine.Reason = strings.Join(strings.Fields(c.Reason), " ")
		lines = append(lines, msgHistoryLine(cases.Title(*c), c.CreatedAt.Unix(), cases.ReasonText(oneLine, historyReason)))
	}
	e := discord.NewEmbed().
		WithTitle(msgHistoryTitle(p.Total)).
		WithColor(discordfmt.ColorBlue).
		WithDescription(strings.Join(lines, "\n")).
		WithFooter(msgPage(page, last), "")
	v := HistoryView{Embeds: []discord.Embed{e}}
	if last > 1 {
		v.Components = []discord.LayoutComponent{discord.NewActionRow(
			discord.NewSecondaryButton(buttonPrevious, pageID(target, page-1)).WithDisabled(page <= 1),
			discord.NewSecondaryButton(buttonNext, pageID(target, page+1)).WithDisabled(page >= last),
		)}
	}
	return v
}

// pageID is the custom ID of the button that shows page of target's history.
func pageID(target snowflake.ID, page int) string {
	return fmt.Sprintf("/mod/history/%d/%d", target, page)
}
