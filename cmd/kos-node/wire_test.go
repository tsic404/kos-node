package main

import (
	"strings"
	"testing"
)

// TestWire__ReportsAClientFailureBeforeBuildingAnyLoop covers the wiring run()
// hands its schedule to: a configuration that cannot reach a control plane is
// reported as the client's failure before any loop is built, and the failure
// names the host it was trying to wire.
func TestWire__ReportsAClientFailureBeforeBuildingAnyLoop(t *testing.T) {
	loop, hostname, err := wire("host-1", args{kubeconfig: "/no/such/kubeconfig"})
	if err == nil {
		t.Fatal("a configuration that cannot reach a control plane produced a wired loop")
	}
	if loop != nil {
		t.Fatalf("a failed wire still returned a loop %v", loop)
	}
	if hostname != "" {
		t.Fatalf("a failed wire still returned a hostname %q", hostname)
	}
	// The failure names the client build as its source, not the host name read.
	if !strings.Contains(err.Error(), "client") {
		t.Fatalf("the wire failure does not name the client as its source: %v", err)
	}
}
