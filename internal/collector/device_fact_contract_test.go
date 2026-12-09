// Scenario tests migrated from tests/acceptance: they drive the real collector,
// agent and device view through an in-memory control plane (internal/clusterfake),
// so each NODE-AC/NODE-TC runs as a unit test without a kube-apiserver. The TC
// number in a comment is traceability only; the test names carry the scenario
// and its observable result.
package collector_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tsic404/kos-node/internal/clusterfake"
	"github.com/tsic404/kos-node/internal/collector"
	"github.com/tsic404/kosd/api/v1beta1"
	"github.com/tsic404/kosd/pkg/device"
	"github.com/tsic404/kosd/pkg/markers"
	"github.com/tsic404/kosd/pkg/write"
)

// collectorAt builds a collector whose observation time is fixed, so a scenario
// controls staleness deterministically.
func collectorAt(writer *write.Writer, node string, now time.Time) *collector.Collector {
	return &collector.Collector{Writer: writer, Node: node, Now: func() time.Time { return now }}
}

// specDevices reads the device entries a stored NodeDevice carries.
func specDevices(t *testing.T, object *unstructured.Unstructured) []map[string]any {
	t.Helper()
	entries, found, err := unstructured.NestedSlice(object.Object, "spec", "devices")
	if err != nil || !found {
		t.Fatalf("read the stored device entries: found=%v err=%v", found, err)
	}
	devices := make([]map[string]any, 0, len(entries))
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		devices = append(devices, entry)
	}
	return devices
}

// TestOutOfBoundsWrite__MarksObjectInvalidAndExcludesItFromScheduling covers
// NODE-AC-41 / NODE-TC-81: a collector may only write the object named after its
// own hostname. The refused write is reported, the addressed object is marked
// invalid, its facts stay unchanged and take no part in scheduling, and the
// device view warns.
func TestOutOfBoundsWrite__MarksObjectInvalidAndExcludesItFromScheduling(t *testing.T) {
	writer, fake := clusterfake.New()
	ctx := context.Background()
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

	gpu := v1beta1.DeviceFact{
		Name: "gpu0", Serial: "GPU-1", Model: "A100", Kind: "gpu",
		IsPresent: true, IsRecognized: true, IsDriverReady: true, IsPublished: true,
	}
	// node-b writes its own object legally.
	if _, err := collectorAt(writer, "node-b", now).Collect(ctx, collector.Report{
		Object: "node-b", Node: "node-b", Devices: []v1beta1.DeviceFact{gpu},
	}); err != nil {
		t.Fatalf("write the legal fact of node-b: %v", err)
	}
	before, err := clusterfake.Get(writer, "node-b")
	if err != nil {
		t.Fatalf("read node-b before the intruder round: %v", err)
	}
	// Before the intruder round node-b's fact is schedulable: the out-of-bounds
	// write is what takes a real allocatable device out of the derivation.
	beforeView := device.BuildView([]*unstructured.Unstructured{before}, now)
	if free := beforeView.Allocatable(); len(free) != 1 || free[0].Name != "gpu0" {
		t.Fatalf("node-b's legal fact was not schedulable before the out-of-bounds write: %+v", free)
	}

	// node-a tries to rewrite node-b's object.
	_, err = collectorAt(writer, "node-a", now).Collect(ctx, collector.Report{
		Object:  "node-b",
		Node:    "node-b",
		Devices: []v1beta1.DeviceFact{{Name: "gpu0", Serial: "GPU-1", Model: "A100", Kind: "gpu", IsPresent: true}},
	})
	var outOfBounds *collector.OutOfBounds
	if !errors.As(err, &outOfBounds) {
		t.Fatalf("a write outside the collector hostname was accepted: %v", err)
	}

	after, err := clusterfake.Get(writer, "node-b")
	if err != nil {
		t.Fatalf("read node-b after the intruder round: %v", err)
	}
	if after.GetLabels()[markers.Invalid] == "" {
		t.Fatalf("the out-of-bounds object carries no invalid marker: %v", after.GetLabels())
	}
	beforeSpec, _, _ := unstructured.NestedMap(before.Object, "spec")
	afterSpec, _, _ := unstructured.NestedMap(after.Object, "spec")
	if !reflect.DeepEqual(beforeSpec, afterSpec) {
		t.Fatalf("the refused write changed the facts: %v != %v", afterSpec, beforeSpec)
	}

	items, err := clusterfake.List(fake)
	if err != nil {
		t.Fatalf("list device facts: %v", err)
	}
	view := device.BuildView(items, now)
	if len(view.Warnings) == 0 {
		t.Fatal("the device view shows no warning for an invalid fact")
	}
	if !strings.Contains(strings.Join(view.Warnings, " "), "无效") {
		t.Fatalf("the device view warning does not name the invalid fact: %v", view.Warnings)
	}
	if len(view.Devices) != 1 || !view.Devices[0].IsInvalid {
		t.Fatalf("the invalid fact is not presented as invalid: %+v", view.Devices)
	}
	if free := view.Allocatable(); len(free) != 0 {
		t.Fatalf("an invalid fact took part in scheduling derivation: %+v", free)
	}
	// The refused round left no second device fact behind.
	if len(items) != 1 || items[0].GetName() != "node-b" {
		t.Fatalf("collection rounds wrote objects beyond the addressed fact: %v", itemNames(items))
	}
}

func itemNames(items []*unstructured.Unstructured) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.GetName())
	}
	return names
}

// TestNodeFieldMismatchWrite__RefusesAndMarksInvalid covers the other half of
// NODE-AC-41 / NODE-TC-81: a collector writing its own object still may not
// stamp a foreign node into the fact's node field. The round is refused, the
// object is marked invalid and left unchanged, and it stops being schedulable.
func TestNodeFieldMismatchWrite__RefusesAndMarksInvalid(t *testing.T) {
	writer, fake := clusterfake.New()
	ctx := context.Background()
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	if _, err := collectorAt(writer, "node-a", now).Collect(ctx, collector.Report{
		Object: "node-a", Node: "node-a",
		Devices: []v1beta1.DeviceFact{{Name: "gpu0", Serial: "GPU-1", Model: "A100", Kind: "gpu",
			IsPresent: true, IsRecognized: true, IsDriverReady: true, IsPublished: true}},
	}); err != nil {
		t.Fatalf("write the legal fact of node-a: %v", err)
	}
	before, err := clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read node-a before the mismatched round: %v", err)
	}

	// The object is the collector's own, but the node field names another node.
	_, err = collectorAt(writer, "node-a", now).Collect(ctx, collector.Report{
		Object:  "node-a",
		Node:    "node-b",
		Devices: []v1beta1.DeviceFact{{Name: "gpu0", Serial: "GPU-1", Model: "A100", Kind: "gpu", IsPresent: true}},
	})
	var outOfBounds *collector.OutOfBounds
	if !errors.As(err, &outOfBounds) {
		t.Fatalf("a write naming a foreign node in its own object was accepted: %v", err)
	}

	after, err := clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read node-a after the mismatched round: %v", err)
	}
	if after.GetLabels()[markers.Invalid] == "" {
		t.Fatalf("the mismatched object carries no invalid marker: %v", after.GetLabels())
	}
	beforeSpec, _, _ := unstructured.NestedMap(before.Object, "spec")
	afterSpec, _, _ := unstructured.NestedMap(after.Object, "spec")
	if !reflect.DeepEqual(beforeSpec, afterSpec) {
		t.Fatalf("the refused write changed the facts: %v != %v", afterSpec, beforeSpec)
	}
	items, err := clusterfake.List(fake)
	if err != nil {
		t.Fatalf("list device facts: %v", err)
	}
	view := device.BuildView(items, now)
	if free := view.Allocatable(); len(free) != 0 {
		t.Fatalf("a fact naming a foreign node still took part in scheduling: %+v", free)
	}
}

// TestFourDeviceLayers__ReportIndependentlyWithoutDerivation covers
// NODE-AC-84 / NODE-TC-172: the four layers (present, recognised, driver ready,
// published) are reported as written and none is inferred from another,
// including a published device whose driver is not ready. The device view shows
// them per layer and only a device with every layer holds is allocatable.
func TestFourDeviceLayers__ReportIndependentlyWithoutDerivation(t *testing.T) {
	writer, fake := clusterfake.New()
	ctx := context.Background()
	now := time.Now().UTC()
	devices := []v1beta1.DeviceFact{
		// Present and recognised, driver not ready, not published.
		{Name: "gpu0", Serial: "GPU-1", Model: "A100", Kind: "gpu", IsPresent: true, IsRecognized: true},
		// Every layer holds except publication.
		{Name: "gpu1", Serial: "GPU-2", Model: "A100", Kind: "gpu", IsPresent: true, IsRecognized: true, IsDriverReady: true},
		// Every layer holds.
		{Name: "gpu2", Serial: "GPU-3", Model: "A100", Kind: "gpu", IsPresent: true, IsRecognized: true, IsDriverReady: true, IsPublished: true},
		// Present but not recognised: recognition is reported as written, not
		// derived from presence, so a device the kernel sees can still be one the
		// driver does not claim.
		{Name: "gpu3", Serial: "GPU-4", Model: "A100", Kind: "gpu", IsPresent: true},
		// Published while the driver is not ready: publication is its own layer,
		// not a consequence of the driver layer.
		{Name: "gpu4", Serial: "GPU-5", Model: "A100", Kind: "gpu", IsPresent: true, IsRecognized: true, IsPublished: true},
		// The presence and recognition layers do not hold: they are reported as
		// written rather than assumed, so a device can fail before the driver
		// layer is even reached.
		{Name: "sda", Serial: "DISK-1", Model: "X", Kind: "disk"},
	}
	wantCounts := countsByName(devices)
	if _, err := collectorAt(writer, "node-a", now).Collect(ctx, collector.Report{Devices: devices}); err != nil {
		t.Fatalf("write the device facts: %v", err)
	}

	stored, err := clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read node-a: %v", err)
	}
	want := map[string][4]bool{
		"gpu0": {true, true, false, false},
		"gpu1": {true, true, true, false},
		"gpu2": {true, true, true, true},
		// Present but not recognised: recognition is its own layer, not a copy of
		// presence.
		"gpu3": {true, false, false, false},
		// Published while the driver is not ready: publication is not derived from
		// the driver layer.
		"gpu4": {true, true, false, true},
		"sda":  {false, false, false, false},
	}
	entries := specDevices(t, stored)
	gotCounts := make(map[string]int, len(entries))
	for _, entry := range entries {
		name, _ := entry["name"].(string)
		gotCounts[name]++
		expected, known := want[name]
		if !known {
			t.Fatalf("unexpected device entry %q: %v", name, entry)
		}
		got := [4]bool{
			layerField(entry, "present"),
			layerField(entry, "recognized"),
			layerField(entry, "driverReady"),
			layerField(entry, "published"),
		}
		if got != expected {
			t.Fatalf("%s layers = %v, want %v", name, got, expected)
		}
	}
	// The object holds each input device exactly once: one device repeated and
	// another dropped keeps the entry count but not the input set.
	if !reflect.DeepEqual(gotCounts, wantCounts) {
		t.Fatalf("the object keeps devices %v, want exactly %v", gotCounts, wantCounts)
	}

	items, err := clusterfake.List(fake)
	if err != nil {
		t.Fatalf("list device facts: %v", err)
	}
	view := device.BuildView(items, now)
	viewCounts := make(map[string]int, len(view.Devices))
	for _, presented := range view.Devices {
		viewCounts[presented.Name]++
		expected, known := want[presented.Name]
		if !known {
			t.Fatalf("the view presents an unexpected device %q", presented.Name)
		}
		got := [4]bool{presented.IsPresent, presented.IsRecognized, presented.IsDriverReady, presented.IsPublished}
		if got != expected {
			t.Fatalf("the view presents %s layers as %v, want %v", presented.Name, got, expected)
		}
	}
	// The projection mirrors the input too: each device exactly once.
	if !reflect.DeepEqual(viewCounts, wantCounts) {
		t.Fatalf("the view presents devices %v, want exactly %v", viewCounts, wantCounts)
	}
	// Only the device whose four layers all hold is presented as free: gpu4 is
	// published but its driver is not ready, so it stays unavailable.
	allocatable := view.Allocatable()
	if len(allocatable) != 1 || allocatable[0].Name != "gpu2" {
		t.Fatalf("scheduling derivation = %+v, want only gpu2", allocatable)
	}
}

// layerField reads one stored layer. A layer that does not hold is left out of
// the wire form, so a missing field reads as false rather than unreported
// (NODE-C-70).
func layerField(entry map[string]any, field string) bool {
	value, _ := entry[field].(bool)
	return value
}

// countsByName counts how often each device name appears.
func countsByName(devices []v1beta1.DeviceFact) map[string]int {
	counts := make(map[string]int, len(devices))
	for _, fact := range devices {
		counts[fact.Name]++
	}
	return counts
}

// TestOccupiedAndFreeDevices__CarryAndOmitOccupancy covers NODE-AC-85 /
// NODE-TC-83: an occupied device is presented with its holding system and is not
// allocatable, an unused device of the same model is presented as free, both
// appear in the view, and the wire form agrees with the view (the free entry
// carries no occupancy structure).
func TestOccupiedAndFreeDevices__CarryAndOmitOccupancy(t *testing.T) {
	writer, fake := clusterfake.New()
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := collectorAt(writer, "node-a", now).Collect(ctx, collector.Report{Devices: []v1beta1.DeviceFact{
		{Name: "sda", Serial: "DISK-1", Model: "X", Kind: "disk",
			IsPresent: true, IsRecognized: true, IsDriverReady: true, IsPublished: true,
			Occupancy: &v1beta1.DeviceOccupancy{Source: "storage-pool", Reference: "pool-1"}},
		{Name: "sdb", Serial: "DISK-2", Model: "X", Kind: "disk",
			IsPresent: true, IsRecognized: true, IsDriverReady: true, IsPublished: true},
	}}); err != nil {
		t.Fatalf("write the device facts: %v", err)
	}

	items, err := clusterfake.List(fake)
	if err != nil {
		t.Fatalf("list device facts: %v", err)
	}
	view := device.BuildView(items, now)
	if len(view.Devices) != 2 {
		t.Fatalf("the device view shows %d devices, want 2", len(view.Devices))
	}
	occupied := presentedDevice(t, view, "sda")
	if !occupied.IsOccupied || occupied.OccupancySource != "storage-pool" {
		t.Fatalf("the pooled disk is not presented as occupied by its source: %+v", occupied)
	}
	if occupied.IsAllocatable {
		t.Fatalf("an occupied disk is presented as freely allocatable: %+v", occupied)
	}
	free := presentedDevice(t, view, "sdb")
	if free.IsOccupied || !free.IsAllocatable {
		t.Fatalf("the unused disk is not presented as free: %+v", free)
	}
	allocatable := view.Allocatable()
	if len(allocatable) != 1 || allocatable[0].Name != "sdb" {
		t.Fatalf("scheduling derivation = %+v, want only sdb", allocatable)
	}

	stored, err := clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read node-a: %v", err)
	}
	for _, entry := range specDevices(t, stored) {
		name, _ := entry["name"].(string)
		_, hasOccupancy := entry["occupancy"]
		switch name {
		case "sda":
			if !hasOccupancy {
				t.Fatalf("the pooled disk entry carries no occupancy: %v", entry)
			}
		case "sdb":
			if hasOccupancy {
				t.Fatalf("the unused disk entry carries an occupancy structure: %v", entry)
			}
		}
	}
}

func presentedDevice(t *testing.T, view device.View, name string) device.Device {
	t.Helper()
	for _, presented := range view.Devices {
		if presented.Name == name {
			return presented
		}
	}
	t.Fatalf("the device view does not show %s: %+v", name, view.Devices)
	return device.Device{}
}

// TestDuplicateSerial__KeepsOnlyTheNewestEntry covers NODE-AC-86 /
// NODE-TC-131: one serial number observed twice keeps only the newest entry in
// the stored object and in the device view. The newest entry is the one with the
// later observation time, not the one later in the report, so both orders must
// keep it: a rule that merely keeps the last entry in the list cannot pass.
func TestDuplicateSerial__KeepsOnlyTheNewestEntry(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	older := now.Add(-time.Hour)
	newer := now.Add(-time.Minute)
	oldEntry := v1beta1.DeviceFact{Name: "old", Serial: "DISK-1", Model: "X", Kind: "disk", IsPresent: true, ObservedAt: timeAt(older)}
	newEntry := v1beta1.DeviceFact{Name: "new", Serial: "DISK-1", Model: "X", Kind: "disk", IsPresent: true, ObservedAt: timeAt(newer)}

	for name, order := range map[string][]v1beta1.DeviceFact{
		"newest last":  {oldEntry, newEntry},
		"newest first": {newEntry, oldEntry},
	} {
		t.Run(name, func(t *testing.T) {
			// A fresh object per order, so each round keeps only what its own
			// report alone justifies.
			writer, fake := clusterfake.New()
			ctx := context.Background()
			if _, err := collectorAt(writer, "node-a", now).Collect(ctx, collector.Report{Devices: order}); err != nil {
				t.Fatalf("write the duplicate records: %v", err)
			}

			stored, err := clusterfake.Get(writer, "node-a")
			if err != nil {
				t.Fatalf("read node-a: %v", err)
			}
			entries := specDevices(t, stored)
			if len(entries) != 1 {
				t.Fatalf("the object keeps %d entries, want only the newest one", len(entries))
			}
			if entry, _ := entries[0]["name"].(string); entry != "new" {
				t.Fatalf("the object kept %q, want the entry observed last", entry)
			}
			// The kept entry is the one observed last, identified by its stamp.
			if stamp := entryObservedAt(t, entries[0]); !stamp.Equal(newer) {
				t.Fatalf("the kept entry was observed at %v, want %v", stamp, newer)
			}

			items, err := clusterfake.List(fake)
			if err != nil {
				t.Fatalf("list device facts: %v", err)
			}
			view := device.BuildView(items, now)
			if len(view.Devices) != 1 || view.Devices[0].Name != "new" {
				t.Fatalf("the device view = %+v, want only the entry observed last", view.Devices)
			}
		})
	}
}

// entryObservedAt reads the observation time one stored device entry carries.
func entryObservedAt(t *testing.T, entry map[string]any) time.Time {
	t.Helper()
	value, found, err := unstructured.NestedString(entry, "observedAt")
	if err != nil || !found {
		t.Fatalf("read the entry's observation time: found=%v err=%v", found, err)
	}
	stamp, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse the entry's observation time %q: %v", value, err)
	}
	return stamp.UTC()
}

func timeAt(value time.Time) *metav1.Time { return &metav1.Time{Time: value} }

// TestStaleAndReclaim__MarksUnrefreshedFactAndReclaimsAfterWindow covers
// NODE-AC-87 / NODE-TC-82: a fact unrefreshed past the freshness bound is marked
// stale, and the fact of a node gone for the reclaim window is removed. The
// window starts at the round that sees the absence, not at the stale observation.
func TestStaleAndReclaim__MarksUnrefreshedFactAndReclaimsAfterWindow(t *testing.T) {
	writer, _ := clusterfake.New()
	ctx := context.Background()
	start := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	now := start
	clock := func() time.Time { return now }

	if _, err := collectorAt(writer, "node-a", now).Collect(ctx, collector.Report{Devices: []v1beta1.DeviceFact{
		{Name: "sda", Serial: "DISK-1", Model: "X", Kind: "disk", IsPresent: true, IsRecognized: true, IsDriverReady: true, IsPublished: true},
	}}); err != nil {
		t.Fatalf("write the device fact: %v", err)
	}

	nodeGone := false
	observe := func(context.Context, string) (bool, error) { return !nodeGone, nil }
	maintainer := device.NewMaintainer(writer, observe)
	maintainer.Now = clock

	// The freshness bound is 24 hours, judged from the last observation. Both
	// sides of it are checked against that literal rather than a constant the
	// test imports, so a drifted bound fails here instead of passing by
	// construction.
	now = start.Add(23 * time.Hour)
	if err := maintainer.Run(ctx); err != nil {
		t.Fatalf("maintain just before the freshness bound: %v", err)
	}
	fresh, err := clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read the fresh fact: %v", err)
	}
	if fresh.GetLabels()[markers.Stale] != "" {
		t.Fatalf("a fact inside the freshness bound is marked stale: %v", fresh.GetLabels())
	}

	now = start.Add(25 * time.Hour)
	if err := maintainer.Run(ctx); err != nil {
		t.Fatalf("maintain after the freshness bound: %v", err)
	}
	stale, err := clusterfake.Get(writer, "node-a")
	if err != nil {
		t.Fatalf("read the stale fact: %v", err)
	}
	if stale.GetLabels()[markers.Stale] == "" {
		t.Fatalf("an unrefreshed fact carries no stale marker: %v", stale.GetLabels())
	}

	// A failure to observe the node is not a disappearance: a round whose node
	// read fails keeps the fact rather than starting the reclaim window on a
	// bad read.
	failing := device.NewMaintainer(writer, func(context.Context, string) (bool, error) {
		return false, errors.New("node read unavailable")
	})
	failing.Now = clock
	now = start.Add(8 * 24 * time.Hour)
	if err := failing.Run(ctx); err == nil {
		t.Fatal("a failed node read was reported as a clean round")
	}
	if _, err := clusterfake.Get(writer, "node-a"); err != nil {
		t.Fatalf("a failed node read reclaimed the fact: %v", err)
	}

	// The node disappears; the reclaim window starts at the round that sees it,
	// which is 7 days away from reclaiming, not from the stale observation.
	disappeared := start.Add(8 * 24 * time.Hour)
	now = disappeared
	nodeGone = true
	if err := maintainer.Run(ctx); err != nil {
		t.Fatalf("maintain after the node disappeared: %v", err)
	}
	if _, err := clusterfake.Get(writer, "node-a"); err != nil {
		t.Fatalf("the fact was reclaimed in the round the node disappeared: %v", err)
	}

	// One hour before the 7-day window ends the fact is still kept.
	now = disappeared.Add(7*24*time.Hour - time.Hour)
	if err := maintainer.Run(ctx); err != nil {
		t.Fatalf("maintain before the reclaim window ended: %v", err)
	}
	if _, err := clusterfake.Get(writer, "node-a"); err != nil {
		t.Fatalf("the fact was reclaimed before the window ended: %v", err)
	}

	// After the 7-day window the fact is reclaimed.
	now = disappeared.Add(7*24*time.Hour + time.Hour)
	if err := maintainer.Run(ctx); err != nil {
		t.Fatalf("maintain after the reclaim window: %v", err)
	}
	if _, err := clusterfake.Get(writer, "node-a"); !apierrors.IsNotFound(err) {
		t.Fatalf("the fact of a vanished node was not reclaimed: err=%v", err)
	}
}
