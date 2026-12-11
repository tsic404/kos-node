package collector

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tsic404/kos-node/internal/clusterfake"
	"github.com/tsic404/kosd/api/v1beta1"
	"github.com/tsic404/kosd/pkg/write"
)

// TestOutOfBounds__NamesBothSidesOfTheBoundary covers the error the collector
// reports when a write lands outside its own hostname (KOSD-C-25): the message
// names the collector, the object, and the node the attempt carried.
func TestOutOfBounds__NamesBothSidesOfTheBoundary(t *testing.T) {
	violation := &OutOfBounds{Collector: "collector-a", Object: "nf-obj", Node: "node-b"}
	message := violation.Error()
	for _, part := range []string{"collector-a", "nf-obj", "node-b"} {
		if !strings.Contains(message, part) {
			t.Fatalf("the boundary error does not name %q: %q", part, message)
		}
	}
}

// TestCollectDefaults__UseTheNodeAndTheWallClock covers the collector's own
// defaults: with no explicit identity it records the node, and with no clock it
// stamps the fact with the wall-clock observation time.
func TestCollectDefaults__UseTheNodeAndTheWallClock(t *testing.T) {
	collector := &Collector{Node: "node-default"}
	if got := collector.identity(); got != "node-default" {
		t.Fatalf("identity = %q, want the node", got)
	}
	if got := collector.now(); got.IsZero() {
		t.Fatal("now() = the zero time, want the wall clock")
	}

	collector.Identity = "explicit"
	if got := collector.identity(); got != "explicit" {
		t.Fatalf("identity = %q, want the explicit identity", got)
	}
}

// TestObservedAt__ReadsTheStampedTimeAndDefaultsToZero covers the duplicate
// ordering input: a stamped fact reports its stamp, a missing one reports the
// zero time so it loses to every stamped entry.
func TestObservedAt__ReadsTheStampedTimeAndDefaultsToZero(t *testing.T) {
	if got := observedAt(v1beta1.DeviceFact{}); !got.IsZero() {
		t.Fatalf("observedAt(unstamped) = %v, want the zero time", got)
	}
	stamp := &metav1.Time{Time: time.Date(2024, 5, 5, 5, 5, 5, 0, time.UTC)}
	if got := observedAt(v1beta1.DeviceFact{ObservedAt: stamp}); !got.Equal(stamp.Time) {
		t.Fatalf("observedAt(stamped) = %v, want %v", got, stamp.Time)
	}
}

// TestCollect__RefusesToRunWithoutAWritePathOrAHost covers the collector's own
// wiring guards: a collector needs a write path and a hostname to write this
// host's fact object, and a missing part is reported rather than written.
func TestCollect__RefusesToRunWithoutAWritePathOrAHost(t *testing.T) {
	noWriter := &Collector{Node: "node-a"}
	if _, err := noWriter.Collect(context.Background(), Report{}); err == nil {
		t.Fatal("a collector without a write path collected")
	}
	noHost := &Collector{Writer: &write.Writer{}}
	if _, err := noHost.Collect(context.Background(), Report{}); err == nil {
		t.Fatal("a collector without a hostname collected")
	}
}

// TestCollect__RefusesAWriteOutsideItsOwnHostname covers the boundary guard
// (KOSD-C-25): a round that would write another node's fact is refused and the
// object it addressed, when present, is marked invalid instead of written.
func TestCollect__RefusesAWriteOutsideItsOwnHostname(t *testing.T) {
	writer, _ := clusterfake.New()
	collector := &Collector{Writer: writer, Node: "node-a"}
	_, err := collector.Collect(context.Background(), Report{Object: "node-b"})
	if err == nil {
		t.Fatal("a write outside the collector's hostname was accepted")
	}
	var boundary *OutOfBounds
	if !errors.As(err, &boundary) {
		t.Fatalf("the refusal is %v, want a boundary violation", err)
	}
	if boundary.Node != "node-b" || boundary.Collector != "node-a" {
		t.Fatalf("the boundary violation names the wrong sides: %+v", boundary)
	}
}
