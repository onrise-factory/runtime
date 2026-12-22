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

func TestParseRequireLevels(t *testing.T) {
	cases := []struct {
		name       string
		in         string
		wantLevels []Level
		wantErrSub string
	}{
		{"rejects unknown level", "0,3", nil, "3"},
		{"rejects non-numeric", "0,x", nil, "x"},
		{"accepts empty", "", nil, ""},
		{"accepts all three", "0,1,2", []Level{Level0, Level1, Level2}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseRequireLevels(tc.in)
			if tc.wantErrSub != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErrSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseRequireLevels(%q): %v", tc.in, err)
			}
			if len(got) != len(tc.wantLevels) {
				t.Fatalf("got %v, want %v", got, tc.wantLevels)
			}
			for i := range tc.wantLevels {
				if got[i] != tc.wantLevels[i] {
					t.Fatalf("got %v, want %v", got, tc.wantLevels)
				}
			}
		})
	}
}

func TestCheckRequiredLevels(t *testing.T) {
	cases := []struct {
		name       string
		required   []Level
		skipped    map[Level]string
		wantErrSub string
	}{
		{"fails when a required level was skipped", []Level{Level1}, map[Level]string{Level1: "srt not found"}, "level 1 skipped: srt not found"},
		{"passes when none required", nil, map[Level]string{Level0: "anything", Level1: "anything"}, ""},
		{"passes when the required level ran", []Level{Level0}, map[Level]string{Level1: "srt not found"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkRequiredLevels(tc.required, tc.skipped)
			if tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("checkRequiredLevels: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErrSub)
			}
		})
	}
}
