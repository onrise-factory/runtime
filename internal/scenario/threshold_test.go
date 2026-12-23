package scenario

import (
	"errors"
	"math"
	"testing"
)

func TestEffectiveThreshold_StageNilUsesSuiteDefault(t *testing.T) {
	got, err := effectiveThreshold(nil, 0.8)
	if err != nil {
		t.Fatalf("effectiveThreshold: %v", err)
	}
	if got != 0.8 {
		t.Errorf("got %v, want 0.8", got)
	}
}

func TestEffectiveThreshold_Table(t *testing.T) {
	zero := 0.0
	nan := math.NaN()
	tooLow := -0.1
	tooHigh := 1.1
	outOfRangeDefault := 1.5
	zeroPointZero := 0.0
	one := 1.0

	tests := []struct {
		name         string
		stage        *float64
		suiteDefault float64
		want         float64
		wantErr      bool
	}{
		{name: "stage zero wins over nonzero default", stage: &zero, suiteDefault: 0.9, want: 0.0},
		{name: "stage NaN is invalid", stage: &nan, suiteDefault: 0.5, wantErr: true},
		{name: "stage below zero is invalid", stage: &tooLow, suiteDefault: 0.5, wantErr: true},
		{name: "stage above one is invalid", stage: &tooHigh, suiteDefault: 0.5, wantErr: true},
		{name: "suite default out of range alone is invalid", stage: nil, suiteDefault: outOfRangeDefault, wantErr: true},
		{name: "boundary 0.0 accepted", stage: &zeroPointZero, suiteDefault: 0.5, want: 0.0},
		{name: "boundary 1.0 accepted", stage: &one, suiteDefault: 0.5, want: 1.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := effectiveThreshold(tt.stage, tt.suiteDefault)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidThreshold) {
					t.Errorf("error = %v, want ErrInvalidThreshold", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("effectiveThreshold: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
