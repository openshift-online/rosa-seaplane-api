/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/util/uuid"
)

// Each Cluster tries every free slot once. With a few free slots left in one block on an
// otherwise full MC, concurrent Clusters must still spread over all of them instead of
// all trying the first one.
func TestHCPSlotScanOrder(t *testing.T) {
	free := []int32{40, 41, 42, 43, 44}
	const clusters = 1000
	firstChoices := map[int32]int{}
	for range clusters {
		order := hcpSlotScanOrder(uuid.NewUUID(), free)
		if !slices.Equal(slices.Sorted(slices.Values(order)), free) {
			t.Fatalf("order %v must try each free slot %v exactly once", order, free)
		}
		firstChoices[order[0]]++
	}
	for _, slot := range free {
		// About 200 each is expected; under 100 is far outside random variation.
		if firstChoices[slot] < clusters/len(free)/2 {
			t.Fatalf("first choices are uneven: %v", firstChoices)
		}
	}

	if order := hcpSlotScanOrder("any", nil); order != nil {
		t.Errorf("order with no free slots = %v, want nil", order)
	}
}
