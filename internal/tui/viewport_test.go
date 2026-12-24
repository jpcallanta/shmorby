package tui

import (
	"strings"
	"testing"
)

func TestNew(t *testing.T) {
	vp := NewViewport(80, 20)
	if vp.Width() != 80 {
		t.Errorf("want width 80, got %d", vp.Width())
	}
	if vp.Height() != 20 {
		t.Errorf("want height 20, got %d", vp.Height())
	}
	if !vp.FollowMode() {
		t.Error("follow mode should be enabled by default")
	}
}

func TestFollowMode_AutoScroll(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetContent("line 1\nline 2")
	if !vp.AtBottom() {
		t.Error("should be at bottom after SetContent with follow mode")
	}
}

func TestFollowMode_PauseOnScrollUp(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetContent(strings.Repeat("line\n", 100))
	vp.ScrollUp(1)
	if vp.FollowMode() {
		t.Error("follow mode should be disabled after scrolling up")
	}
}

func TestFollowMode_ReEnableOnGotoBottom(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetContent(strings.Repeat("line\n", 100))
	vp.ScrollUp(1)
	vp.GotoBottom()
	if !vp.FollowMode() {
		t.Error("follow mode should be re-enabled after GotoBottom")
	}
}

func TestNewContentIndicator(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetContent(strings.Repeat("line\n", 100))
	vp.ScrollUp(1)
	vp.NotifyContentAdded()
	if !vp.NewContent() {
		t.Error("new content indicator should be set when follow is paused")
	}
}

func TestNewContentIndicator_ClearedOnGotoBottom(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetContent("content")
	vp.ScrollUp(1)
	vp.NotifyContentAdded()
	vp.GotoBottom()
	if vp.NewContent() {
		t.Error("new content indicator should be cleared after GotoBottom")
	}
}

// Verifies setting and clearing the new-content flag directly.
func TestSetNewContent(t *testing.T) {
	vp := NewViewport(80, 20)

	vp.SetNewContent(true)
	if !vp.NewContent() {
		t.Error("want newContent true")
	}

	vp.SetNewContent(false)
	if vp.NewContent() {
		t.Error("want newContent false")
	}
}

func TestSelectionMode(t *testing.T) {
	vp := NewViewport(80, 20)
	if vp.SelectionMode() {
		t.Error("selection mode should be disabled by default")
	}
	vp.SetSelectionMode(true)
	if !vp.SelectionMode() {
		t.Error("selection mode should be enabled")
	}
}

func TestSelectionMode_Disable(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetSelectionMode(true)
	vp.selectionStart = 5
	vp.selectionEnd = 10
	vp.SetSelectionMode(false)
	if vp.SelectionMode() {
		t.Error("selection mode should be disabled")
	}
	if vp.SelectionStart() != 0 {
		t.Errorf("want selection start 0, got %d", vp.SelectionStart())
	}
	if vp.SelectionEnd() != 0 {
		t.Errorf("want selection end 0, got %d", vp.SelectionEnd())
	}
}

func TestGotoTop(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetContent(strings.Repeat("line\n", 100))
	vp.GotoTop()
	if vp.FollowMode() {
		t.Error("follow mode should be disabled after GotoTop")
	}
}

func TestScrollPercent(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetContent(strings.Repeat("line\n", 100))
	pct := vp.ScrollPercent()
	if pct < 0 || pct > 1.0 {
		t.Errorf("scroll percent out of range: %f", pct)
	}
}

func TestSetWidth(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetWidth(100)
	if vp.Width() != 100 {
		t.Errorf("want width 100, got %d", vp.Width())
	}
}

func TestSetHeight(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetHeight(30)
	if vp.Height() != 30 {
		t.Errorf("want height 30, got %d", vp.Height())
	}
}

// Verifies the drag line range resolves to the entries those lines cover.
func TestEntriesForLines_MultiLineEntries(t *testing.T) {
	vp := NewViewport(80, 20)
	// Two lines of header, then entries spanning 2, 5, and 3 lines.
	vp.SetLineSpans([]LineSpan{
		{Entry: 0, StartLine: 2, EndLine: 3},
		{Entry: 1, StartLine: 4, EndLine: 8},
		{Entry: 2, StartLine: 9, EndLine: 11},
	})

	start, end := vp.EntriesForLines(3, 8)
	if start != 0 || end != 2 {
		t.Errorf("want [0,2), got [%d,%d)", start, end)
	}
}

// Verifies drag direction does not affect the resolved entry range.
func TestEntriesForLines_ReverseOrderNormalised(t *testing.T) {
	vp := NewViewport(80, 20)
	vp.SetLineSpans([]LineSpan{
		{Entry: 0, StartLine: 2, EndLine: 3},
		{Entry: 1, StartLine: 4, EndLine: 8},
		{Entry: 2, StartLine: 9, EndLine: 11},
	})

	start, end := vp.EntriesForLines(8, 3)
	if start != 0 || end != 2 {
		t.Errorf("want [0,2), got [%d,%d)", start, end)
	}
}

// Verifies a drag with no rendered entries yields an empty range.
func TestEntriesForLines_Empty(t *testing.T) {
	vp := NewViewport(80, 20)

	start, end := vp.EntriesForLines(0, 5)
	if start != 0 || end != 0 {
		t.Errorf("want [0,0), got [%d,%d)", start, end)
	}
}

// Verifies AtBottom tracks the integer scroll offset, not a float ratio.
func TestAtBottom_AfterScrollUp(t *testing.T) {
	vp := NewViewport(80, 5)
	vp.SetContent(strings.Repeat("line\n", 50))
	vp.GotoBottom()
	if !vp.AtBottom() {
		t.Fatal("want AtBottom after GotoBottom")
	}
	vp.ScrollUp(1)
	if vp.AtBottom() {
		t.Error("want not AtBottom one line above the bottom")
	}
}

// Verifies scroll methods move exactly one line per call.
func TestScrollUpDown_MovesOneLinePerCall(t *testing.T) {
	vp := NewViewport(80, 5)
	vp.SetContent(strings.Repeat("line\n", 50))
	vp.GotoTop()

	before := vp.vp.YOffset
	vp.ScrollDown(1)
	if got := vp.vp.YOffset - before; got != 1 {
		t.Errorf("want delta 1 on ScrollDown, got %d", got)
	}

	before = vp.vp.YOffset
	vp.ScrollUp(1)
	if got := before - vp.vp.YOffset; got != 1 {
		t.Errorf("want delta 1 on ScrollUp, got %d", got)
	}
}
