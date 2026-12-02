package interactive

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/slackhq/gh-stacked-diff/v2/util"
	"github.com/stretchr/testify/assert"
)

func TestCommitSelector_MultiLineSummaryNotTruncated(t *testing.T) {
	util.SetUserConfig(util.UserConfig{})
	columns := []string{"Index", "Commit", "Summary"}
	rows := [][]string{
		{"1", "abc123", "Main commit subject"},
	}
	selector := NewCommitSelector("Select:", columns, rows, false, func(row int) bool { return true }, "")

	multiLineSummary := "Main commit subject\n- Fix review issues\n- Use domain types"
	updated, _ := selector.Update(updateCommitSelectorSummaryMsg{Index: 0, Summary: multiLineSummary})
	rendered := ansi.Strip(updated.(CommitSelector).View())

	for _, line := range strings.Split(multiLineSummary, "\n") {
		assert.Contains(t, rendered, line, "rendered table should contain line: %q", line)
	}
}

func TestCommitSelector_RowGroups_SelectAndUnselectTogether(t *testing.T) {
	util.SetUserConfig(util.UserConfig{})
	rows := [][]string{{"1", "a", "in group"}, {"2", "b", "ungrouped"}, {"3", "c", "in group"}}
	selector := NewCommitSelector("Select:", []string{"Index", "Commit", "Summary"}, rows, true,
		func(row int) bool { return true }, "").WithRowGroups([]int{0, -1, 0})
	space := tea.KeyMsg(tea.Key{Type: tea.KeySpace})
	down := tea.KeyMsg(tea.Key{Type: tea.KeyDown})

	model, _ := selector.Update(space)
	assert.ElementsMatch(t, []int{0, 2}, model.(CommitSelector).SelectedRows)

	model, _ = model.Update(down)
	model, _ = model.Update(space)
	assert.ElementsMatch(t, []int{0, 1, 2}, model.(CommitSelector).SelectedRows)

	model, _ = model.Update(space)
	assert.ElementsMatch(t, []int{0, 2}, model.(CommitSelector).SelectedRows, "ungrouped row unselects alone")

	model, _ = model.Update(down)
	model, _ = model.Update(space)
	assert.ElementsMatch(t, []int{}, model.(CommitSelector).SelectedRows, "unselecting one grouped row unselects the group")
}
