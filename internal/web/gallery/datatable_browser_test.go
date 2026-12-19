package gallery

import (
	"context"
	"encoding/json"
	"net/http/httptest"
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

// cellTextMetrics is everything the test needs to know about the stashed
// long cell's .cell-text span at a given moment (resting, hovered or
// focused).
type cellTextMetrics struct {
	Position     string  `json:"position"`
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

// bgColorIsOpaque reports whether a CSS computed background-color string
// (e.g. "rgb(255, 255, 255)" or "rgba(255, 255, 255, 0.5)") has alpha 1.
// A color without an alpha component (the "rgb(...)" 3-value form) is
// always fully opaque.
func bgColorIsOpaque(color string) bool {
	if !strings.HasPrefix(color, "rgba(") {
		return true
	}
	inside := strings.TrimSuffix(strings.TrimPrefix(color, "rgba("), ")")
	parts := strings.Split(inside, ",")
	if len(parts) != 4 {
		return false
	}
	return strings.TrimSpace(parts[3]) == "1"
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

	// Keyboard focus, via a direct .focus() call per the plan's allowed
	// alternative to tabToElement.
	if _, err := evalBool(ctx, `window.__longCell.focus(); document.activeElement === window.__longCell`); err != nil {
		t.Fatalf("focus long cell: %v", err)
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

	if _, err := evalBool(ctx, `window.__longCell.blur(); document.activeElement !== window.__longCell`); err != nil {
		t.Fatalf("blur long cell: %v", err)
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
