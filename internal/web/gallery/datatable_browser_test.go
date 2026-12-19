package gallery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

// locateLongCellScript finds the one <td> on /g/data whose title is
// exactly 200 characters (DataTable/long-cell's pinned fixture) and
// stashes it on window for the rest of the test to reuse without
// re-querying, returning whether it was found.
// It also scrolls the cell to the viewport's centre, since the gallery
// page renders many entries above it and a coordinate outside the
// viewport cannot receive a real mouse-move event.
const locateLongCellScript = `(() => {
	const td = [...document.querySelectorAll(".data-table td")].find(el => el.title.length === 200);
	if (!td) { return false; }
	window.__longCell = td;
	window.__longRow = td.closest("tr");
	td.scrollIntoView({block: "center", inline: "center", behavior: "instant"});
	return true;
})()`

// cellCenterScript returns the stashed long cell's centre point in
// viewport coordinates, for a real mouse-move event.
const cellCenterScript = `(() => {
	const r = window.__longCell.getBoundingClientRect();
	return JSON.stringify({x: r.x + r.width / 2, y: r.y + r.height / 2});
})()`

// rowHeightScript reads the stashed long row's current rendered height.
const rowHeightScript = `window.__longRow.getBoundingClientRect().height`

// normalRowHeightScript reads a body row's rendered height from the
// DataTable/normal entry, the first ".data-table" on /g/data per the
// pinned registry order (DataTable/normal before DataTable/long-cell),
// so the long row's height can be compared against an ordinary row's.
const normalRowHeightScript = `document.querySelectorAll(".data-table")[0].querySelector("tbody tr").getBoundingClientRect().height`

// tabToStashedLongCell presses Tab (via input.DispatchKeyEvent, never
// chromedp.Click) until document.activeElement is the stashed long cell
// itself, or fails after maxTabStops presses. A CSS selector cannot
// single out this cell (its 200-character title is not expressible as a
// selector), so this checks object identity against window.__longCell
// instead of reusing tabToElement directly.
func tabToStashedLongCell(ctx context.Context) error {
	for i := 0; i < maxTabStops; i++ {
		if err := chromedp.Do(ctx, chromedp.KeyEvent("\t")); err != nil {
			return fmt.Errorf("press Tab: %w", err)
		}
		matches, err := evalBool(ctx, `document.activeElement === window.__longCell`)
		if err != nil {
			return fmt.Errorf("evaluate active element: %w", err)
		}
		if matches {
			return nil
		}
	}
	return fmt.Errorf("stashed long cell not reachable within %d Tab presses", maxTabStops)
}

// cellTextMetrics is everything the test needs to know about the stashed
// long cell's .cell-text span at a given moment (resting, hovered or
// focused).
type cellTextMetrics struct {
	Position     string  `json:"position"`
	WhiteSpace   string  `json:"whiteSpace"`
	Overflow     string  `json:"overflow"`
	TextOverflow string  `json:"textOverflow"`
	Text         string  `json:"text"`
	ScrollWidth  float64 `json:"scrollWidth"`
	ClientWidth  float64 `json:"clientWidth"`
	ScrollHeight float64 `json:"scrollHeight"`
	ClientHeight float64 `json:"clientHeight"`
	RectTop      float64 `json:"rectTop"`
	RectLeft     float64 `json:"rectLeft"`
	RectRight    float64 `json:"rectRight"`
	RectBottom   float64 `json:"rectBottom"`
	ViewportW    float64 `json:"viewportW"`
	ViewportH    float64 `json:"viewportH"`
	IsOnTop      bool    `json:"isOnTop"`
	BGColor      string  `json:"bgColor"`
}

const cellTextMetricsScript = `(() => {
	const span = window.__longCell.querySelector(".cell-text");
	const cs = getComputedStyle(span);
	const rect = span.getBoundingClientRect();
	const cx = rect.left + rect.width / 2;
	const cy = rect.top + rect.height / 2;
	const topEl = document.elementFromPoint(cx, cy);
	const isOnTop = topEl === span || span.contains(topEl);
	return JSON.stringify({
		position: cs.position,
		whiteSpace: cs.whiteSpace,
		overflow: cs.overflow,
		textOverflow: cs.textOverflow,
		text: span.textContent,
		scrollWidth: span.scrollWidth,
		clientWidth: span.clientWidth,
		scrollHeight: span.scrollHeight,
		clientHeight: span.clientHeight,
		rectTop: rect.top,
		rectLeft: rect.left,
		rectRight: rect.right,
		rectBottom: rect.bottom,
		viewportW: window.innerWidth,
		viewportH: window.innerHeight,
		isOnTop: isOnTop,
		bgColor: cs.backgroundColor,
	});
})()`

// bgColorIsOpaque reports whether a CSS computed colour string has alpha
// exactly 1, across every syntax getComputedStyle may hand back: the
// literal "transparent" keyword, legacy comma syntax (rgb(), rgba()),
// modern space/slash syntax (e.g. "rgb(0 0 0 / 50%)"), and any other
// function notation (oklch(), oklab(), lab(), lch(), color(), ...) that
// carries its alpha after a trailing "/". A colour with no alpha
// component at all is fully opaque by definition.
func bgColorIsOpaque(color string) bool {
	color = strings.TrimSpace(color)
	if color == "transparent" {
		return false
	}

	if idx := strings.LastIndex(color, "/"); idx != -1 {
		alpha := strings.TrimSpace(strings.TrimSuffix(color[idx+1:], ")"))
		return alphaIsOne(alpha)
	}

	open := strings.Index(color, "(")
	closeParen := strings.LastIndex(color, ")")
	if open == -1 || closeParen == -1 || closeParen < open {
		return true
	}
	parts := strings.Split(color[open+1:closeParen], ",")
	if len(parts) < 4 {
		return true
	}
	return alphaIsOne(strings.TrimSpace(parts[len(parts)-1]))
}

// alphaIsOne parses a single alpha component, as either a bare number
// (0-1) or a percentage (0%-100%), and reports whether it is fully
// opaque.
func alphaIsOne(raw string) bool {
	if pct, ok := strings.CutSuffix(raw, "%"); ok {
		v, err := strconv.ParseFloat(strings.TrimSpace(pct), 64)
		return err == nil && v == 100
	}
	v, err := strconv.ParseFloat(raw, 64)
	return err == nil && v == 1
}

func readCellTextMetrics(ctx context.Context) (cellTextMetrics, error) {
	raw, err := evalString(ctx, cellTextMetricsScript)
	if err != nil {
		return cellTextMetrics{}, err
	}
	var m cellTextMetrics
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return cellTextMetrics{}, err
	}
	return m, nil
}

func assertRevealed(t *testing.T, when string, m cellTextMetrics, wantText string) {
	t.Helper()
	if m.Position != "absolute" {
		t.Errorf("%s: .cell-text position = %q, want \"absolute\"", when, m.Position)
	}
	if m.Text != wantText {
		t.Errorf("%s: .cell-text textContent length = %d, want %d (full 200-char value)", when, len(m.Text), len(wantText))
	}
	if m.ScrollWidth > m.ClientWidth {
		t.Errorf("%s: .cell-text scrollWidth %v > clientWidth %v (text is clipped)", when, m.ScrollWidth, m.ClientWidth)
	}
	if m.ScrollHeight > m.ClientHeight {
		t.Errorf("%s: .cell-text scrollHeight %v > clientHeight %v (text is clipped)", when, m.ScrollHeight, m.ClientHeight)
	}
	if m.RectTop < 0 || m.RectLeft < 0 || m.RectRight > m.ViewportW || m.RectBottom > m.ViewportH {
		t.Errorf("%s: .cell-text bounding rect (%v,%v)-(%v,%v) is outside the viewport (%v x %v)", when, m.RectLeft, m.RectTop, m.RectRight, m.RectBottom, m.ViewportW, m.ViewportH)
	}
	if !m.IsOnTop {
		t.Errorf("%s: .cell-text is not the topmost element at its own centre point", when)
	}
	if !bgColorIsOpaque(m.BGColor) {
		t.Errorf("%s: .cell-text background-color %q is not fully opaque", when, m.BGColor)
	}
}

func assertResting(t *testing.T, when string, m cellTextMetrics) {
	t.Helper()
	if m.Position != "static" {
		t.Errorf("%s: .cell-text position = %q, want \"static\"", when, m.Position)
	}
	if m.WhiteSpace != "nowrap" {
		t.Errorf("%s: .cell-text white-space = %q, want \"nowrap\"", when, m.WhiteSpace)
	}
	if m.Overflow != "hidden" {
		t.Errorf("%s: .cell-text overflow = %q, want \"hidden\"", when, m.Overflow)
	}
	if m.TextOverflow != "ellipsis" {
		t.Errorf("%s: .cell-text text-overflow = %q, want \"ellipsis\"", when, m.TextOverflow)
	}
	if m.ScrollWidth <= m.ClientWidth {
		t.Errorf("%s: .cell-text scrollWidth %v <= clientWidth %v (not actually truncated)", when, m.ScrollWidth, m.ClientWidth)
	}
}

func TestDataTable_TruncatedCellRevealsWithoutChangingRowHeight(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	dataURL := srv.URL + "/g/data"
	if err := chromedp.Do(ctx, chromedp.Navigate(dataURL)); err != nil {
		t.Fatalf("navigate to %s: %v", dataURL, err)
	}

	found, err := evalBool(ctx, locateLongCellScript)
	if err != nil {
		t.Fatalf("locate long cell: %v", err)
	}
	if !found {
		t.Fatal("no 200-character cell found on /g/data")
	}

	baselineHeight, err := chromedp.Run(ctx, chromedp.Evaluate[float64](rowHeightScript))
	if err != nil {
		t.Fatalf("read baseline row height: %v", err)
	}
	if baselineHeight != 32 {
		t.Errorf("long row height at rest = %v, want exactly 32px", baselineHeight)
	}

	normalHeight, err := chromedp.Run(ctx, chromedp.Evaluate[float64](normalRowHeightScript))
	if err != nil {
		t.Fatalf("read DataTable/normal row height: %v", err)
	}
	if normalHeight != baselineHeight {
		t.Errorf("long row height %v does not equal DataTable/normal's body row height %v", baselineHeight, normalHeight)
	}

	resting, err := readCellTextMetrics(ctx)
	if err != nil {
		t.Fatalf("read resting metrics: %v", err)
	}
	assertResting(t, "before hover", resting)

	centerRaw, err := evalString(ctx, cellCenterScript)
	if err != nil {
		t.Fatalf("read cell centre: %v", err)
	}
	var center struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	if err := json.Unmarshal([]byte(centerRaw), &center); err != nil {
		t.Fatalf("parse cell centre: %v", err)
	}

	// Real mouse movement, not a synthetic mouseover: only this triggers
	// the :hover pseudo-class in Chrome.
	if err := chromedp.Do(ctx, chromedp.MouseEvent(input.DispatchMouseEventTypeMouseMoved, center.X, center.Y)); err != nil {
		t.Fatalf("move mouse to cell centre: %v", err)
	}

	hoverHeight, err := chromedp.Run(ctx, chromedp.Evaluate[float64](rowHeightScript))
	if err != nil {
		t.Fatalf("read row height during hover: %v", err)
	}
	if hoverHeight != baselineHeight {
		t.Errorf("row height changed on hover: before=%v, during=%v", baselineHeight, hoverHeight)
	}

	hovered, err := readCellTextMetrics(ctx)
	if err != nil {
		t.Fatalf("read hovered metrics: %v", err)
	}
	assertRevealed(t, "during hover", hovered, resting.Text)
	if len(hovered.Text) != 200 {
		t.Errorf("during hover: .cell-text textContent is %d characters, want 200", len(hovered.Text))
	}

	// Move the mouse far away to clear :hover.
	if err := chromedp.Do(ctx, chromedp.MouseEvent(input.DispatchMouseEventTypeMouseMoved, 0, 0)); err != nil {
		t.Fatalf("move mouse away: %v", err)
	}

	afterHoverHeight, err := chromedp.Run(ctx, chromedp.Evaluate[float64](rowHeightScript))
	if err != nil {
		t.Fatalf("read row height after hover: %v", err)
	}
	if afterHoverHeight != baselineHeight {
		t.Errorf("row height changed after un-hovering: before=%v, after=%v", baselineHeight, afterHoverHeight)
	}

	afterHover, err := readCellTextMetrics(ctx)
	if err != nil {
		t.Fatalf("read post-hover metrics: %v", err)
	}
	assertResting(t, "after mouse-out", afterHover)

	// Keyboard focus, via real Tab key presses (never a .focus() call),
	// so this exercises the same tab order a real keyboard user drives.
	if err := tabToStashedLongCell(ctx); err != nil {
		t.Fatalf("tab to long cell: %v", err)
	}
	isActive, err := evalBool(ctx, `document.activeElement === window.__longCell`)
	if err != nil {
		t.Fatalf("read active element: %v", err)
	}
	if !isActive {
		t.Fatal("after tabbing to the long cell, document.activeElement is not the long cell")
	}

	focusHeight, err := chromedp.Run(ctx, chromedp.Evaluate[float64](rowHeightScript))
	if err != nil {
		t.Fatalf("read row height during focus: %v", err)
	}
	if focusHeight != baselineHeight {
		t.Errorf("row height changed on focus: before=%v, during=%v", baselineHeight, focusHeight)
	}

	focused, err := readCellTextMetrics(ctx)
	if err != nil {
		t.Fatalf("read focused metrics: %v", err)
	}
	assertRevealed(t, "during focus", focused, resting.Text)

	// Press Tab again to move focus away, clearing :focus the same way a
	// real keyboard user would.
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\t")); err != nil {
		t.Fatalf("press Tab to move focus away: %v", err)
	}
	stillActive, err := evalBool(ctx, `document.activeElement === window.__longCell`)
	if err != nil {
		t.Fatalf("read active element after tabbing away: %v", err)
	}
	if stillActive {
		t.Fatal("after pressing Tab again, the long cell is still document.activeElement")
	}

	afterBlurHeight, err := chromedp.Run(ctx, chromedp.Evaluate[float64](rowHeightScript))
	if err != nil {
		t.Fatalf("read row height after blur: %v", err)
	}
	if afterBlurHeight != baselineHeight {
		t.Errorf("row height changed after blur: before=%v, after=%v", baselineHeight, afterBlurHeight)
	}

	afterBlur, err := readCellTextMetrics(ctx)
	if err != nil {
		t.Fatalf("read post-blur metrics: %v", err)
	}
	assertResting(t, "after blur", afterBlur)
}
