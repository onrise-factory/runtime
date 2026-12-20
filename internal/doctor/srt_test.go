package doctor

import (
	"context"
	"runtime"
	"testing"
)

func TestCheckSRT(t *testing.T) {
	tests := []struct {
		name      string
		tools     []string
		wantLevel Level
	}{
		{"missing", nil, WARN},
		{"installed with node and bwrap", []string{"srt", "node", "bwrap"}, OK},
		{"installed, node missing", []string{"srt", "bwrap"}, WARN},
		{"installed, bwrap missing", []string{"srt", "node"}, WARN},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "installed, bwrap missing" && runtime.GOOS != "linux" {
				t.Skip("bwrap is only required on linux")
			}
			installFakeTools(t, tt.tools...)

			check := checkSRT(context.Background())

			if check.Level != tt.wantLevel {
				t.Errorf("Level = %v, want %v (detail: %s)", check.Level, tt.wantLevel, check.Detail)
			}
			if check.Level != OK && check.Detail == "" {
				t.Error("Detail = empty, want a hint")
			}
			if check.Name != "srt" {
				t.Errorf("Name = %q, want %q", check.Name, "srt")
			}
		})
	}
}
