package main

import "testing"

func TestTaskCancellationIsRestrictedToCommanderAndAdmin(t *testing.T) {
	for _, role := range []string{"commander", "COMMANDER", "admin", "Admin"} {
		if !canCancelTasks(Client{Role: role}) {
			t.Errorf("role %q should be allowed to cancel tasks", role)
		}
	}
	for _, role := range []string{"researcher", "coder", "reviewer", "", "worker"} {
		if canCancelTasks(Client{Role: role}) {
			t.Errorf("role %q must not be allowed to cancel tasks", role)
		}
	}
}
