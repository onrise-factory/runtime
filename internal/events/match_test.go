package events

import "testing"

func TestMatchANDAndWildcard(t *testing.T) {
	fields := map[string]string{"label": "bug\nurgent", "title": "broken", "author": "alice"}
	for _, tc := range []struct {
		filter map[string]string
		want   bool
	}{
		{nil, true}, {map[string]string{"label": "urgent"}, true},
		{map[string]string{"label": "urgent", "author": "alice"}, true},
		{map[string]string{"label": "urgent", "author": "bob"}, false},
		{map[string]string{"label": "feature"}, false},
	} {
		if got := Match(Trigger{Event: IssueOpened, Filter: tc.filter}, fields); got != tc.want {
			t.Errorf("Match(%v)=%v, want %v", tc.filter, got, tc.want)
		}
	}
}
