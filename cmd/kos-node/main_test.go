package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/tsic404/kos-node/internal/agent"
	"github.com/tsic404/kos-node/internal/clusterfake"
	"github.com/tsic404/kos-node/internal/collector"
	"github.com/tsic404/kosd/api"
)

// TestDeviceResources__ResolvesTheNodeDeviceClass covers the write-path wiring:
// the agent declares the one class it writes (NODE-C-37: it writes no other
// object), keyed by the kernel group so the write path reaches the served
// resource.
func TestDeviceResources__ResolvesTheNodeDeviceClass(t *testing.T) {
	resources := deviceResources()
	if resources == nil {
		t.Fatal("deviceResources() = nil, want the NodeDevice class resolved")
	}
	key := schema.GroupKind{Group: api.Group, Kind: "NodeDevice"}
	name, ok := resources[key]
	if !ok {
		t.Fatalf("deviceResources() = %v, want the NodeDevice class", resources)
	}
	want, _ := api.ResourceName("NodeDevice")
	if name != want {
		t.Fatalf("resource name = %q, want %q", name, want)
	}
}

// TestClusterConfig__ReportsAnUnreadableKubeconfig covers the configuration
// branch a node hits with an explicit kubeconfig: a path that cannot be read is
// reported rather than silently falling back to the in-cluster configuration.
func TestClusterConfig__ReportsAnUnreadableKubeconfig(t *testing.T) {
	if _, err := clusterConfig("/no/such/kubeconfig"); err == nil {
		t.Fatal("an unreadable kubeconfig was accepted")
	}
}

// TestParseArgs__ReadsTheDocumentedFlags covers the flags the node is started
// with: each flag reaches the configuration it belongs to, and an unset flag
// keeps its documented default (the default collection interval).
func TestParseArgs__ReadsTheDocumentedFlags(t *testing.T) {
	config, err := parseArgs([]string{"-kubeconfig", "/k", "-sysfs", "/s", "-once"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if config.kubeconfig != "/k" || config.sysfs != "/s" || !config.once {
		t.Fatalf("parseArgs() = %+v", config)
	}
	if config.interval != agent.DefaultInterval {
		t.Fatalf("interval = %v, want the default", config.interval)
	}

	// An explicit interval reaches the configuration it belongs to.
	config, err = parseArgs([]string{"-interval", "5m"})
	if err != nil || config.interval != 5*time.Minute {
		t.Fatalf("parseArgs(-interval 5m) = %+v, %v; want 5m", config, err)
	}
}

// TestClusterClient__ReportsAnUnusableConfiguration covers the client build: a
// configuration that cannot reach a control plane is reported rather than handed
// to the collector as a working client.
func TestClusterClient__ReportsAnUnusableConfiguration(t *testing.T) {
	if _, err := clusterClient("/no/such/kubeconfig"); err == nil {
		t.Fatal("an unusable configuration produced a client")
	}
}

// exitSentinel unwinds run() at the stand-in exit, so a test observes the code
// the process reports without the real os.Exit ending the test binary.
type exitSentinel struct{ code int }

func (s exitSentinel) Error() string { return fmt.Sprintf("exit %d", s.code) }

// TestRun__HelpSucceedsWithoutStartingCollection covers the process entry the
// flags drive: asking for help is not a collection request, so run() returns the
// success a caller got before the command grew testable wiring and never reaches
// the exit, while an unparsable invocation stops at the usage failure the
// process always reported. Neither path builds a control-plane client.
func TestRun__HelpSucceedsWithoutStartingCollection(t *testing.T) {
	originalExit := exit
	defer func() { exit = originalExit }()
	// The stand-in exit records the code and unwinds run(), standing in for the
	// real os.Exit so a misuse cannot end the test binary.
	exit = func(code int) { panic(exitSentinel{code}) }

	// Help is not a collection request: run() succeeds and does not exit.
	if err := run([]string{"-h"}); err != nil {
		t.Fatalf("run() with -h = %v; want the success exit the caller got before", err)
	}
	if err := run([]string{"--help"}); err != nil {
		t.Fatalf("run() with --help = %v; want the same success exit", err)
	}

	// An unparsable invocation is the usage failure the process always gave.
	usageFailure(t, 2, "-no-such-flag")
}

// usageFailure drives run() and asserts it stopped at the exit the process
// reports for an unparsable invocation.
func usageFailure(t *testing.T, want int, argv ...string) {
	t.Helper()
	defer func() {
		recovered := recover()
		stopped, ok := recovered.(exitSentinel)
		if !ok {
			t.Fatalf("run() did not stop at exit %d (recovered %v)", want, recovered)
		}
		if stopped.code != want {
			t.Fatalf("run() exited %d, want %d", stopped.code, want)
		}
	}()
	run(argv)
	t.Fatalf("run() returned without exiting %d", want)
}

// TestBuildLoop__WiresTheHostCollectorAndSysfsSource covers the agent wiring: the
// loop collects this host's facts through a sysfs source rooted where the flag
// points, on the interval the flag sets (NODE-C-37: it writes this host only).
func TestBuildLoop__WiresTheHostCollectorAndSysfsSource(t *testing.T) {
	// A working control-plane client, so the write path can be checked to reach
	// the client the loop was actually handed rather than a nil placeholder.
	writer, _ := clusterfake.New()
	client := writer.Dynamic
	loop := buildLoop("host-1", client, args{sysfs: "/custom/sys", interval: 3 * time.Minute})
	if loop == nil {
		t.Fatal("buildLoop() = nil")
	}
	if loop.Collector == nil || loop.Collector.Node != "host-1" {
		t.Fatalf("the loop does not collect for host-1: %+v", loop.Collector)
	}
	if loop.Collector.Writer == nil {
		t.Fatal("the collector has no write path")
	}
	// The write path is wired to the client the loop was handed and to the one
	// class this agent writes (NODE-C-37), not a default or a nil placeholder.
	if loop.Collector.Writer.Dynamic != dynamic.Interface(client) {
		t.Fatal("the collector's write path is not the control-plane client it was handed")
	}
	resources := loop.Collector.Writer.Resources
	if len(resources) != 1 {
		t.Fatalf("the write path resolves %d resources, want the single NodeDevice class: %v", len(resources), resources)
	}
	for got := range resources {
		if got != (schema.GroupKind{Group: api.Group, Kind: "NodeDevice"}) {
			t.Fatalf("the write path resolves %v, want the NodeDevice class", got)
		}
	}
	source, ok := loop.Source.(collector.SysfsSource)
	if !ok {
		t.Fatalf("the loop source is %T, want a sysfs source", loop.Source)
	}
	if source.Root != "/custom/sys" {
		t.Fatalf("sysfs root = %q, want /custom/sys", source.Root)
	}
	if loop.Interval != 3*time.Minute {
		t.Fatalf("interval = %v, want 3m", loop.Interval)
	}
}

func TestClusterConfig__FallsBackToTheInClusterConfiguration(t *testing.T) {
	// An explicit kubeconfig is used as given: a file that exists and parses
	// yields a config, so the flag reaches the client build rather than being
	// ignored in favour of the in-cluster fallback.
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	kube := clientcmdapi.NewConfig()
	kube.Clusters["c"] = &clientcmdapi.Cluster{Server: "https://example.invalid"}
	kube.AuthInfos["u"] = &clientcmdapi.AuthInfo{Token: "t"}
	kube.Contexts["ctx"] = &clientcmdapi.Context{Cluster: "c", AuthInfo: "u"}
	kube.CurrentContext = "ctx"
	if err := clientcmd.WriteToFile(*kube, kubeconfig); err != nil {
		t.Fatalf("write a kubeconfig: %v", err)
	}
	config, err := clusterConfig(kubeconfig)
	if err != nil {
		t.Fatalf("clusterConfig(%q) = %v; want the written config used", kubeconfig, err)
	}
	if config == nil || config.Host != "https://example.invalid" {
		t.Fatalf("clusterConfig(%q) host = %v; want the written server", kubeconfig, config.Host)
	}

	// With no kubeconfig the node falls back to its service account, which this
	// environment does not provide: the failure names the in-cluster source so a
	// missing service account is distinguishable from a bad flag path.
	_, err = clusterConfig("")
	if err == nil {
		t.Log("an in-cluster configuration was available here")
		return
	}
	if !strings.Contains(err.Error(), "in-cluster") {
		t.Fatalf("the empty-kubeconfig failure does not name the in-cluster source: %v", err)
	}
}
