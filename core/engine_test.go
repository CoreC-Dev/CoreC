package core

import (
	"strconv"
	"strings"
	"testing"
)

func TestQueueBudgetPreservesNormalCapacity(t *testing.T) {
	for _, tc := range []struct{ size, maxReserve int }{
		{0, DefaultDataBusSize / 2}, {1, 0}, {2, 1}, {9, 4}, {1025, 512},
	} {
		cfg := EngineConfig{DataBusSize: tc.size}
		for _, reserve := range []int{-1, 0, tc.maxReserve, tc.maxReserve + 1} {
			cfg.PriorityReserve = reserve
			err := cfg.ValidateQueueBudget()
			if reserve >= 0 && reserve <= tc.maxReserve {
				if err != nil {
					t.Errorf("size=%d reserve=%d: %v", tc.size, reserve, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), "priority-reserve") || !strings.Contains(err.Error(), strconv.Itoa(tc.maxReserve)) {
				t.Errorf("size=%d reserve=%d: expected limit %d, got %v", tc.size, reserve, tc.maxReserve, err)
			}
		}
	}
}
