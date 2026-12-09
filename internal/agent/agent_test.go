package agent

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/tsic404/kos-node/internal/clusterfake"
	"github.com/tsic404/kos-node/internal/collector"
	"github.com/tsic404/kosd/api/v1beta1"
)

// flakySource fails its first round and reports the host's fact on every later
// one, so a round after the failure proves the loop kept scheduling.
type flakySource struct {
	rounds   int
	failures int
	after    int
	// onAfterFailure ends the loop from a round that follows the failure, so a
	// test needs no timeout to stop it.
	onAfterFailure func()
}

// Devices fails the first round and succeeds afterwards.
func (s *flakySource) Devices(context.Context) ([]v1beta1.DeviceFact, error) {
	s.rounds++
	if s.rounds == 1 {
		s.failures++
		return nil, errors.New("device tree unavailable")
	}
	s.after++
	if s.onAfterFailure != nil {
		s.onAfterFailure()
	}
	return []v1beta1.DeviceFact{{Name: "sda", Serial: "SER", Kind: "disk", IsPresent: true}}, nil
}

// passingSource reports one device fact and counts how often it was asked.
type passingSource struct {
	rounds int
}

// Devices reports the host's own fact.
func (s *passingSource) Devices(context.Context) ([]v1beta1.DeviceFact, error) {
	s.rounds++
	return []v1beta1.DeviceFact{{Name: "sda", Serial: "SER", Kind: "disk", IsPresent: true}}, nil
}

// healthyLoop builds a loop wired to a real (in-memory) control plane, so a
// healthy round actually writes this host's fact rather than failing at the
// write guard. It also hands back the control plane, so a test can read what the
// rounds wrote.
func healthyLoop(t *testing.T, source collector.Source) (*Agent, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	writer, fake := clusterfake.New()
	loop := &Agent{
		Collector: &collector.Collector{Writer: writer, Node: "node-a"},
		Source:    source,
		Interval:  time.Millisecond,
	}
	return loop, fake
}

// TestRun__KeepsCollectingAfterAFailedRound covers the rule that collection
// failure never blocks another function: a failed round is reported and Run
// still schedules the next one (NODE-C-37). It counts only the rounds Run
// itself runs, and ends the loop from the round after the failure, so the count
// cannot come from a manual round or from a timeout.
func TestRun__KeepsCollectingAfterAFailedRound(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &flakySource{onAfterFailure: cancel}
	loop, _ := healthyLoop(t, source)
	if err := loop.Run(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if source.failures != 1 {
		t.Fatalf("the loop saw %d failures over %d rounds, want exactly the first round to fail", source.failures, source.rounds)
	}
	if source.after < 1 {
		t.Fatalf("the loop stopped after the failed round: %d rounds, none after the failure", source.rounds)
	}
}

// TestRun__KeepsCollectingOnAScheduleAndWritesEachRound covers the schedule the
// agent runs on: a healthy loop collects repeatedly until the context ends, and
// every round writes this host's fact through its collector rather than only
// asking the source. It counts the writes the control plane recorded, so a loop
// that wrote only its first round -- leaving one object behind -- would fail.
func TestRun__KeepsCollectingOnAScheduleAndWritesEachRound(t *testing.T) {
	source := &passingSource{}
	loop, fake := healthyLoop(t, source)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := loop.Run(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if source.rounds < 2 {
		t.Fatalf("ran %d rounds, want the loop to keep collecting on a schedule", source.rounds)
	}
	// Every round writes, not just the first: the control plane records one write
	// per round, so the count tracks the rounds the source was asked for. A loop
	// that skipped later rounds would leave fewer writes than rounds.
	var writes int
	for _, action := range fake.Actions() {
		if action.GetVerb() == "patch" && action.GetResource().Resource == "nodedevices" {
			writes++
		}
	}
	if writes != source.rounds {
		t.Fatalf("wrote %d times over %d rounds, want one write per round", writes, source.rounds)
	}
	// Every round wrote this host's fact, and only that one: the rounds converge
	// on one object named after the node, not a pile of objects.
	items, err := clusterfake.List(fake)
	if err != nil {
		t.Fatalf("list the facts the healthy rounds wrote: %v", err)
	}
	if len(items) != 1 || items[0].GetName() != "node-a" {
		t.Fatalf("the healthy rounds wrote %v, want only node-a's fact", items)
	}
}

// TestRound__RefusesToRunWithoutThePartsItCollectsThrough covers the wiring
// guards: an agent needs both a collector to write through and a source to read
// from, and a missing part is reported rather than run.
func TestRound__RefusesToRunWithoutThePartsItCollectsThrough(t *testing.T) {
	writer, _ := clusterfake.New()
	withoutCollector := &Agent{}
	if err := withoutCollector.Round(context.Background()); err == nil {
		t.Fatal("an agent without a collector ran a round")
	}
	withoutSource := &Agent{Collector: &collector.Collector{Writer: writer, Node: "node-a"}}
	if err := withoutSource.Round(context.Background()); err == nil {
		t.Fatal("an agent without a device source ran a round")
	}
}

// TestLogger__DiscardsRoundsItWasNotGivenALoggerFor covers the logger rounds
// report through: an agent built without one still runs and reports through a
// handler that discards, so a missing logger never stops collection nor leaks a
// failed round to the process default, while an agent given a logger reports
// through that one.
func TestLogger__DiscardsRoundsItWasNotGivenALoggerFor(t *testing.T) {
	loop := &Agent{}
	discard := loop.logger()
	if discard == nil {
		t.Fatal("an agent without a logger reports through nil")
	}
	// An agent without a logger reports through its own discard logger, not the
	// process default: a failed round must not surface on stderr.
	if discard == slog.Default() {
		t.Fatal("an agent without a logger reports through the process default")
	}

	// An agent given a logger reports the failure through that one.
	var sink strings.Builder
	loop.Logger = slog.New(slog.NewTextHandler(&sink, nil))
	loop.logger().Error("collection round failed", "error", "boom")
	if !strings.Contains(sink.String(), "collection round failed") {
		t.Fatalf("an agent with a logger does not report through it: %q", sink.String())
	}
}
