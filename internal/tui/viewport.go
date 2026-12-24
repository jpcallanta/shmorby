package tui

// Viewport helpers add follow mode, new-content detection, and output
// selection to bubbles/viewport.

import (
	"sort"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
)

// LineSpan records the rendered line range an output entry occupies.
// StartLine and EndLine are inclusive.
type LineSpan struct {
	Entry     int
	StartLine int
	EndLine   int
}

// ViewportSelection tracks mouse drag selection boundaries.
type ViewportSelection struct {
	StartLine int
	EndLine   int
	Active    bool
	Dragging  bool
}

// ViewportModel wraps bubbles/viewport.Model with follow mode and output
// selection.
type ViewportModel struct {
	vp             viewport.Model
	followMode     bool
	newContent     bool
	selectionMode  bool
	selectionStart int
	selectionEnd   int
	sel            ViewportSelection
	spans          []LineSpan
}

// NewViewport creates a ViewportModel with the given dimensions.
func NewViewport(width, height int) ViewportModel {
	vp := viewport.New(width, height)
	return ViewportModel{
		vp:         vp,
		followMode: true,
	}
}

// Returns the viewport's rendered content.
func (m ViewportModel) View() string {
	return m.vp.View()
}

// Returns the viewport width.
func (m ViewportModel) Width() int {
	return m.vp.Width
}

// Updates the viewport width without recreating it.
func (m *ViewportModel) SetWidth(w int) {
	m.vp.Width = w
}

// Returns the viewport height.
func (m ViewportModel) Height() int {
	return m.vp.Height
}

// Updates the viewport height without recreating it.
func (m *ViewportModel) SetHeight(h int) {
	m.vp.Height = h
}

// Replaces the content and re-enables follow mode.
func (m *ViewportModel) SetContent(content string) {
	m.vp.SetContent(content)
	if m.followMode {
		m.vp.GotoBottom()
	}
}

// Returns the current scroll position as a percentage.
func (m ViewportModel) ScrollPercent() float64 {
	return m.vp.ScrollPercent()
}

// Reports whether the viewport is scrolled to the very bottom.
func (m ViewportModel) AtBottom() bool {
	return m.vp.AtBottom()
}

// Reports whether follow mode is enabled.
func (m ViewportModel) FollowMode() bool {
	return m.followMode
}

// Enables or disables follow mode.
func (m *ViewportModel) SetFollowMode(enabled bool) {
	m.followMode = enabled
	if enabled {
		m.vp.GotoBottom()
		m.newContent = false
	}
}

// Reports whether new content has arrived while paused.
func (m ViewportModel) NewContent() bool {
	return m.newContent
}

// Scrolls up by the given number of lines.
func (m *ViewportModel) ScrollUp(n int) {
	m.vp.ScrollUp(n)
	m.checkFollowMode()
}

// Scrolls down by the given number of lines.
// Re-enables follow mode if the user reaches the bottom.
func (m *ViewportModel) ScrollDown(n int) {
	m.vp.ScrollDown(n)
	if m.AtBottom() {
		m.SetFollowMode(true)
	}
}

// Scrolls up by half the viewport height.
func (m *ViewportModel) ScrollHalfPageUp() {
	m.vp.HalfPageUp()
	m.checkFollowMode()
}

// Scrolls down by half the viewport height.
// Re-enables follow mode if the user reaches the bottom.
func (m *ViewportModel) ScrollHalfPageDown() {
	m.vp.HalfPageDown()
	if m.AtBottom() {
		m.SetFollowMode(true)
	}
}

// Scrolls to the top of the content.
func (m *ViewportModel) GotoTop() {
	m.vp.GotoTop()
	m.followMode = false
}

// Scrolls to the bottom and re-enables follow mode.
func (m *ViewportModel) GotoBottom() {
	m.SetFollowMode(true)
}

// Turns off follow mode if user has scrolled away from bottom.
func (m *ViewportModel) checkFollowMode() {
	if m.followMode && !m.AtBottom() {
		m.followMode = false
	}
}

// Should be called after new content is appended.
// If follow mode is paused, it sets the new-content indicator.
func (m *ViewportModel) NotifyContentAdded() {
	if !m.followMode {
		m.newContent = true
	}
}

// Sets the new content indicator state.
func (m *ViewportModel) SetNewContent(hasNew bool) {
	m.newContent = hasNew
}

// Reports whether output selection is active.
func (m ViewportModel) SelectionMode() bool {
	return m.selectionMode
}

// Toggles selection mode.
func (m *ViewportModel) SetSelectionMode(enabled bool) {
	m.selectionMode = enabled
	if !enabled {
		m.selectionStart = 0
		m.selectionEnd = 0
		m.sel = ViewportSelection{}
	}
}

// Stores the rendered line spans used to resolve drag selections.
func (m *ViewportModel) SetLineSpans(spans []LineSpan) {
	m.spans = spans
}

// Resolves the inclusive drag line range to a half-open range of entry
// indices. Returns (0,0) when no entry intersects the drag.
func (m ViewportModel) EntriesForLines(start, end int) (int, int) {
	if len(m.spans) == 0 {
		return 0, 0
	}
	if start > end {
		start, end = end, start
	}

	first := sort.Search(len(m.spans), func(i int) bool {
		return m.spans[i].EndLine >= start
	})
	if first >= len(m.spans) {
		return 0, 0
	}
	last := sort.Search(len(m.spans), func(i int) bool {
		return m.spans[i].StartLine > end
	})
	if last <= first {
		return m.spans[first].Entry, m.spans[first].Entry
	}

	return m.spans[first].Entry, m.spans[last-1].Entry + 1
}

// Returns the start entry index of the selection.
func (m ViewportModel) SelectionStart() int {
	return m.selectionStart
}

// Returns the end entry index of the selection (exclusive).
func (m ViewportModel) SelectionEnd() int {
	return m.selectionEnd
}

// Handles mouse events for selection when mouse tracking is enabled.
func (m *ViewportModel) MouseMsg(msg tea.MouseMsg) {
	// Dragging in selection mode: track mouse position.
	if m.selectionMode && m.sel.Dragging {
		m.handleDrag(msg)
		return
	}

	// Click enters selection mode and starts a drag.
	if msg.Action == tea.MouseActionPress &&
		msg.Button == tea.MouseButtonLeft {
		if !m.selectionMode {
			m.selectionMode = true
		}
		line := msg.Y + m.vp.YOffset
		m.sel.StartLine = line
		m.sel.EndLine = line
		m.sel.Dragging = true
		return
	}

	// Delegate remaining mouse events to bubbles viewport.
	m.vp, _ = m.vp.Update(msg)
	m.checkFollowMode()
}

// Returns the selection boundaries from a mouse drag.
func (m *ViewportModel) DragSelection() (start, end int, active bool) {
	return m.sel.StartLine, m.sel.EndLine, m.sel.Active
}

// Reports whether a mouse drag is in progress.
func (m *ViewportModel) IsDragging() bool {
	return m.sel.Dragging
}

// Updates selection during mouse drag. The drag is tracked in screen
// lines; on release it resolves to entry indices.
func (m *ViewportModel) handleDrag(msg tea.MouseMsg) {
	if msg.Action == tea.MouseActionRelease &&
		msg.Button == tea.MouseButtonLeft {
		m.sel.EndLine = msg.Y + m.vp.YOffset
		m.sel.Dragging = false
		m.sel.Active = true
		// Whole entries are selected even when the drag starts or ends
		// mid-entry; line-accurate extraction is out of scope.
		m.selectionStart, m.selectionEnd =
			m.EntriesForLines(m.sel.StartLine, m.sel.EndLine)
		return
	}
	m.sel.EndLine = msg.Y + m.vp.YOffset
}
