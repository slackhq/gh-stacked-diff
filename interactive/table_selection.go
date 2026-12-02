package interactive

import (
	"slices"

	"github.com/charmbracelet/bubbles/table"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/slackhq/gh-stacked-diff/v2/util"
)

var highlightEnabledStyle = baseStyle.
	Foreground(lipgloss.Color("229")).
	Background(lipgloss.Color("57"))

var highlightDisabledStyle = baseStyle.
	Foreground(lipgloss.Color("240")).
	Background(lipgloss.Color("244"))

var enabledRowStyle = baseStyle

var disabledRowStyle = baseStyle.
	Foreground(lipgloss.Color("240"))

var selectedRowStyle = baseStyle.Bold(true)

var selectedHighlightRowStyle = highlightEnabledStyle.Bold(true)

type CommitSelector struct {
	table        table.Model
	SelectedRows []int
	multiselect  bool
	rowEnabled   func(row int) bool
	// rowGroups[row] is the group of the row, or -1 if not in a group. Selecting or unselecting a row
	// selects or unselects every enabled row of its group. Nil if there are no groups.
	rowGroups   []int
	completed   bool
	prompt      string
	footer      string
	windowWidth int
}

var _ tea.Model = CommitSelector{}

type updateCommitSelectorSummaryMsg struct {
	Index   int
	Summary string
}

var _ tea.Msg = updateCommitSelectorSummaryMsg{}

func (m CommitSelector) Init() tea.Cmd { return nil }

func (m CommitSelector) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		direction := 0
		switch msg.String() {
		case "esc", "q", "Q", "ctrl+c":
			m.SelectedRows = []int{}
			return m, tea.Quit
		case " ":
			if !m.multiselect || !m.rowEnabled(m.table.Cursor()) {
				break
			}
			cursorRows := m.rowsInGroupOf(m.table.Cursor())
			if slices.Contains(m.SelectedRows, m.table.Cursor()) {
				m.SelectedRows = slices.DeleteFunc(m.SelectedRows, func(row int) bool {
					return slices.Contains(cursorRows, row)
				})
			} else {
				m.selectRows(cursorRows)
			}
			return m, nil
		case "enter":
			if !m.rowEnabled(m.table.Cursor()) {
				break
			}
			if !slices.Contains(m.SelectedRows, m.table.Cursor()) {
				m.selectRows(m.rowsInGroupOf(m.table.Cursor()))
			}
			m.completed = true
			return m, tea.Quit
		case "up", "k":
			direction = -1
		case "down", "j":
			direction = 1
		}
		var cmd tea.Cmd
		m.table, cmd = m.table.Update(msg)
		if direction != 0 && !m.rowEnabled(m.table.Cursor()) {
			m.skipDisabledRows(direction)
		}
		return m, cmd
	case tea.WindowSizeMsg:
		prevWidth := m.windowWidth
		m.windowWidth = msg.Width
		m.table.SetHeight(min(max(msg.Height-10, 5), 20))
		if prevWidth > 0 && msg.Width < prevWidth {
			return m, tea.ClearScreen
		}
		return m, nil
	case updateCommitSelectorSummaryMsg:
		rows := m.table.Rows()
		rows[msg.Index][2] = msg.Summary
		m.table.SetRows(rows)
		return m, nil
	}
	var cmd tea.Cmd
	m.table, cmd = m.table.Update(msg)
	return m, cmd
}

// rowsInGroupOf returns the enabled rows that are selected together with row: its whole group,
// or just row if it is not in a group.
func (m CommitSelector) rowsInGroupOf(row int) []int {
	if m.rowGroups == nil || row >= len(m.rowGroups) || m.rowGroups[row] == -1 {
		return []int{row}
	}
	rows := []int{}
	for i, group := range m.rowGroups {
		if group == m.rowGroups[row] && m.rowEnabled(i) {
			rows = append(rows, i)
		}
	}
	return rows
}

func (m *CommitSelector) selectRows(rows []int) {
	for _, row := range rows {
		if !slices.Contains(m.SelectedRows, row) {
			m.SelectedRows = append(m.SelectedRows, row)
		}
	}
}

// WithRowGroups makes rows that have the same group number (rowGroups[row]) be selected and
// unselected together. Use -1 for rows that are not in a group.
func (m CommitSelector) WithRowGroups(rowGroups []int) CommitSelector {
	m.rowGroups = rowGroups
	return m
}

// skipDisabledRows moves the cursor by step (-1 or 1) until it lands on
// an enabled row or wraps back to the starting position.
func (m *CommitSelector) skipDisabledRows(step int) {
	rowCount := len(m.table.Rows())
	if rowCount == 0 {
		return
	}
	start := m.table.Cursor()
	next := start
	for {
		next = (next + step + rowCount) % rowCount
		if m.rowEnabled(next) || next == start {
			break
		}
	}
	m.table.SetCursor(next)
}

// This needs to be recreated everytime the model changes so that the model reference is updated.
func (m CommitSelector) createStyleFunc() func(tableModel table.Model, row int, col int) lipgloss.Style {
	return func(tableModel table.Model, row int, col int) lipgloss.Style {
		switch {
		case row < 0 || row >= len(tableModel.Rows()):
			// < 0 is the header row
			// >= len can happen on resize
			return baseStyle
		case row == tableModel.Cursor():
			if m.rowEnabled(row) {
				if slices.Contains(m.SelectedRows, row) {
					return selectedHighlightRowStyle
				} else {
					return highlightEnabledStyle
				}
			} else {
				return highlightDisabledStyle
			}
		case slices.Contains(m.SelectedRows, row):
			return selectedRowStyle
		default:
			if m.rowEnabled(row) {
				return enabledRowStyle
			} else {
				return disabledRowStyle
			}
		}
	}
}

func (m CommitSelector) View() string {
	if m.completed {
		return ""
	}
	m.table.SetStyleFunc(m.createStyleFunc())
	result := promptStyle.Render(m.prompt) + "\n" + m.table.View() + "\n"
	if m.footer != "" {
		result += m.footer + "\n"
	}
	if m.multiselect {
		if util.GetUserConfig().ShowTableMultiselectionLegend {
			countLegendShown(util.LegendTableMultiselection)
			result += "\n" +
				"Controls:\n" +
				"   [enter]    selects row and confirms selection\n" +
				"   [space]    adds/removes row to selected commits\n" +
				"   [up,k]     moves cursor up\n" +
				"   [down,j]   moves cursor down\n" +
				"   [q,esc]    cancels\n"
		}
	} else {
		if util.GetUserConfig().ShowTableSelectionLegend {
			countLegendShown(util.LegendTableSelection)
			result += "\n" +
				"Controls:\n" +
				"   [enter]    selects row and confirms selection\n" +
				"   [up,k]     moves cursor up\n" +
				"   [down,j]   moves cursor down\n" +
				"   [q,esc]    cancels\n"
		}
	}
	return result
}

func NewCommitSelector(
	prompt string,
	columns []string,
	rows [][]string,
	multiselect bool,
	rowEnabled func(row int) bool,
	footer string,
) CommitSelector {
	tableColumns := util.MapSlice(columns, func(columnName string) table.Column {
		return table.Column{Title: columnName}
	})

	tableRows := make([]table.Row, len(rows))
	firstEnabledRow := -1
	for i, rowData := range rows {
		tableRows[i] = rowData
		if firstEnabledRow == -1 && rowEnabled(i) {
			firstEnabledRow = i
		}
	}
	t := table.New(
		table.WithColumns(tableColumns),
		table.WithRows(tableRows),
		table.WithFocused(true),
		table.WithWrapCursor(true),
	)
	if firstEnabledRow != -1 {
		t.SetCursor(firstEnabledRow)
	}
	return CommitSelector{
		SelectedRows: []int{},
		table:        t,
		multiselect:  multiselect,
		rowEnabled:   rowEnabled,
		prompt:       prompt,
		footer:       footer,
	}
}
