package isolation

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// parseRequireLevels parses the -require-levels flag value: empty means
// no requirement at all (the default, nil/nil); otherwise a
// comma-separated list of levels, each 0, 1 or 2.
func parseRequireLevels(s string) ([]Level, error) {
	if s == "" {
		return nil, nil
	}
	var out []Level
	for _, tok := range strings.Split(s, ",") {
		tok = strings.TrimSpace(tok)
		n, err := strconv.Atoi(tok)
		if err != nil {
			return nil, fmt.Errorf("isolation: -require-levels: invalid level %q: %w", tok, err)
		}
		if n < 0 || n > 2 {
			return nil, fmt.Errorf("isolation: -require-levels: level %q is not one of 0, 1, 2", tok)
		}
		out = append(out, Level(n))
	}
	return out, nil
}

// checkRequiredLevels returns an error listing every level in required
// that also appears in skipped (keyed by its skip reason), or nil if
// none do.
func checkRequiredLevels(required []Level, skipped map[Level]string) error {
	var missing []string
	for _, level := range required {
		if reason, ok := skipped[level]; ok {
			missing = append(missing, fmt.Sprintf("level %d skipped: %s", level, reason))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("isolation: required level(s) skipped: %s", strings.Join(missing, "; "))
}

func TestParseRequireLevels_RejectsUnknownLevel(t *testing.T) {
	_, err := parseRequireLevels("0,3")
	if err == nil {
		t.Fatal("parseRequireLevels(\"0,3\"): want error, got nil")
	}
	if !strings.Contains(err.Error(), "3") {
		t.Fatalf("error %q does not name the bad token", err)
	}
}

func TestParseRequireLevels_RejectsNonNumeric(t *testing.T) {
	_, err := parseRequireLevels("0,x")
	if err == nil {
		t.Fatal("parseRequireLevels(\"0,x\"): want error, got nil")
	}
	if !strings.Contains(err.Error(), "x") {
		t.Fatalf("error %q does not name the bad token", err)
	}
}

func TestParseRequireLevels_AcceptsEmpty(t *testing.T) {
	got, err := parseRequireLevels("")
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("got %v, want nil", got)
	}
}

func TestParseRequireLevels_AcceptsAllThree(t *testing.T) {
	got, err := parseRequireLevels("0,1,2")
	if err != nil {
		t.Fatal(err)
	}
	want := []Level{Level0, Level1, Level2}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestCheckRequiredLevels_FailsWhenRequiredLevelSkipped(t *testing.T) {
	err := checkRequiredLevels([]Level{Level1}, map[Level]string{Level1: "srt not found"})
	if err == nil {
		t.Fatal("checkRequiredLevels: want error, got nil")
	}
	if !strings.Contains(err.Error(), "level 1") || !strings.Contains(err.Error(), "srt not found") {
		t.Fatalf("error %q does not name the level and reason", err)
	}
}

func TestCheckRequiredLevels_PassesWhenNoneRequired(t *testing.T) {
	if err := checkRequiredLevels(nil, map[Level]string{Level0: "anything", Level1: "anything"}); err != nil {
		t.Fatalf("checkRequiredLevels: %v", err)
	}
}

func TestCheckRequiredLevels_PassesWhenRequiredLevelRan(t *testing.T) {
	if err := checkRequiredLevels([]Level{Level0}, map[Level]string{Level1: "srt not found"}); err != nil {
		t.Fatalf("checkRequiredLevels: %v", err)
	}
}
