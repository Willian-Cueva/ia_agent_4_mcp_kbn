package config

import (
	"fmt"
	"slices"
	"strings"
)

func buildUnblockStates(tracker map[string]any) ([]string, error) {
	raw := mapVal(tracker, "unblock_states")
	if raw == nil {
		return nil, nil
	}
	if _, isList := raw.([]any); !isList {
		return nil, &ConfigError{Field: "tracker.unblock_states", Message: "must be a list of state names"}
	}
	states := extractStringSlice(raw)
	if slices.ContainsFunc(states, func(state string) bool { return strings.TrimSpace(state) == "" }) {
		return nil, &ConfigError{Field: "tracker.unblock_states", Message: "needs a state name in every entry"}
	}
	return states, nil
}

// validateUnblockStates rejects an active state: a blocker there still has
// work to do, so it cannot release the issues that depend on that work.
func validateUnblockStates(unblock, active []string) error {
	for _, state := range unblock {
		if slices.ContainsFunc(active, func(name string) bool { return strings.EqualFold(name, state) }) {
			return &ConfigError{
				Field:   "tracker.unblock_states",
				Message: fmt.Sprintf("%q is an active state: work on the blocker is not finished there", state),
			}
		}
	}
	return nil
}
