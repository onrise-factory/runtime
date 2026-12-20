package events

import "strings"

// Match applies supplied filter keys with AND; absent keys are wildcards.
func Match(trigger Trigger, fields map[string]string) bool {
	allowed := FilterKeys(trigger.Event)
	if len(allowed) == 0 {
		return false
	}
	for key, want := range trigger.Filter {
		valid := false
		for _, k := range allowed {
			if key == k {
				valid = true
				break
			}
		}
		if !valid {
			return false
		}
		if key == "label" {
			found := false
			for _, label := range strings.Split(fields[key], "\n") {
				if label == want {
					found = true
					break
				}
			}
			if !found {
				return false
			}
			continue
		}
		if fields[key] != want {
			return false
		}
	}
	return true
}
