// Scenario tests for the node agent's collection lifecycle: they drive the real
// agent and collector through an in-memory control plane (internal/clusterfake),
// so the collection scenarios run as unit tests without a kube-apiserver. The
// TC number in a comment is traceability only; the test names carry the scenario
// and its observable result.
package agent_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tsic404/kos-node/internal/agent"
	"github.com/tsic404/kos-node/internal/clusterfake"
	"github.com/tsic404/kos-node/internal/collector"
	"github.com/tsic404/kosd/api/v1beta1"
	"github.com/tsic404/kosd/pkg/device"
)

// stoppedCollection is collection that has stopped: every round fails.
type stoppedCollection struct{}

// Devices reports the collection failure.
func (stoppedCollection) Devices(context.Context) ([]v1beta1.DeviceFact, error) {
	return nil, errors.New("device tree unavailable")
}

// TestCollectionStops__RoundFailsAndViewMarksFactStale covers NODE-AC-88 /
// NODE-TC-173's isolated rule: a stopped collection reports the failed round and
// the device view marks the unrefreshed fact stale rather than hiding the gap.
// The fact the node last proved stays readable.
func TestCollectionStops__RoundFailsAndViewMarksFactStale(t *testing.T) {
	writer, fake := clusterfake.New()
	ctx := context.Background()
	start := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	// The first (healthy) write and the failed round observe different times, so
	// the test can tell a fact the failed round wrongly refreshed from one that
	// stayed at the last healthy observation.
	firstWrite := start
	failedRound := start.Add(10 * time.Minute)
	now := firstWrite
	clock := func() time.Time { return now }

	node := &collector.Collector{Writer: writer, Node: "node-a", Now: clock}
	if _, err := node.Collect(ctx, collector.Report{Devices: []v1beta1.DeviceFact{{
		Name: "sda", Serial: "DISK-1", Model: "X", Kind: "disk", IsPresent: true, IsRecognized: true,
	}}}); err != nil {
		t.Fatalf("write the device fact: %v", err)
	}
	stored, err := clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read the stored fact after the first write: %v", err)
	}
	observedAt := storedSpecObservedAt(t, stored)
	if !observedAt.Equal(firstWrite) {
		t.Fatalf("the first write stamped the fact %v, want %v", observedAt, firstWrite)
	}

	// Collection stops: the round fails and says so.
	now = failedRound
	loop := &agent.Agent{Collector: node, Source: stoppedCollection{}, Interval: time.Minute}
	if err := loop.Round(ctx); err == nil {
		t.Fatal("a failed collection round was reported as success")
	}
	// The failed round left the fact at the last healthy observation: the error
	// came from the source, so nothing was written over it.
	stored, err = clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read the stored fact after the failed round: %v", err)
	}
	if refreshed := storedSpecObservedAt(t, stored); !refreshed.Equal(firstWrite) {
		t.Fatalf("the failed round refreshed the fact to %v, want it to stay at %v", refreshed, firstWrite)
	}

	// The device view marks the unrefreshed fact stale rather than hiding it.
	now = start.Add(device.StaleAfter + time.Hour)
	items, err := clusterfake.List(fake)
	if err != nil {
		t.Fatalf("list device facts: %v", err)
	}
	view := device.BuildView(items, now)
	if len(view.Warnings) == 0 {
		t.Fatal("the device view does not mark the unrefreshed fact")
	}
	if len(view.Devices) != 1 || !view.Devices[0].IsStale {
		t.Fatalf("the device view does not present the fact as stale: %+v", view.Devices)
	}
}

// storedSpecObservedAt reads the spec.observedAt a stored NodeDevice carries, the
// stamp a round refreshes. A fact the failed round did not write keeps the stamp
// of the last healthy observation.
func storedSpecObservedAt(t *testing.T, object *unstructured.Unstructured) time.Time {
	t.Helper()
	value, found, err := unstructured.NestedString(object.Object, "spec", "observedAt")
	if err != nil || !found {
		t.Fatalf("read the stored observation time: found=%v err=%v", found, err)
	}
	stamp, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse the stored observation time %q: %v", value, err)
	}
	return stamp.UTC()
}
