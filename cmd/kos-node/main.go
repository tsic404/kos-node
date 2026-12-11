// Command kos-node is the per-node agent. It collects this host's device facts
// and writes the NodeDevice whose name is the hostname; one instance runs per
// node and it writes no other object (NODE-C-37).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tsic404/kos-node/internal/agent"
	"github.com/tsic404/kos-node/internal/collector"
	"github.com/tsic404/kosd/api"
	"github.com/tsic404/kosd/pkg/write"
)

// exit is the way the process stops; indirection keeps the usage-failure exit
// observable in tests without a real os.Exit ending the test binary.
var exit = os.Exit

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("kos-node stopped", "error", err)
		exit(1)
	}
}

// args is the command-line configuration of one agent process. help is set when
// the process only asked how to use it and must start no collection.
type args struct {
	kubeconfig string
	interval   time.Duration
	once       bool
	sysfs      string
	help       bool
}

// run parses the flags and collects until the process is asked to stop.
func run(argv []string) error {
	config, err := parseArgs(argv)
	if err != nil {
		// An unparsable invocation is a usage failure: the flag set already
		// printed the problem, so report the failure the process always gave.
		exit(2)
	}
	if config.help {
		// The process only asked how to use it: the flag set already printed
		// the usage, so succeed without resolving a hostname or building a
		// control-plane client.
		return nil
	}
	hostname, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("read hostname: %w", err)
	}
	if hostname == "" {
		return errors.New("the host has no name")
	}
	loop, _, err := wire(hostname, config)
	if err != nil {
		return err
	}
	if config.once {
		return loop.Round(context.Background())
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	slog.Info("kos-node started", "node", hostname, "interval", config.interval)
	return loop.Run(ctx)
}

// wire builds the collection loop for the named host from its control-plane
// client, so run() resolves the name and wire() only proves the client is real:
// a configuration that cannot reach a control plane is reported before any loop
// is built, and the failure names the client as its source.
func wire(hostname string, config args) (*agent.Agent, string, error) {
	client, err := clusterClient(config.kubeconfig)
	if err != nil {
		return nil, "", fmt.Errorf("build the control-plane client for %s: %w", hostname, err)
	}
	return buildLoop(hostname, client, config), hostname, nil
}

// parseArgs reads the flags the process was started with, from the argument
// list after the command name. Asking for help is not a collection request: it
// returns a request to print the usage and succeed, the same observable exit a
// caller got from the process before the command grew testable wiring. An
// unparsable flag returns that failure for the caller to turn into the usual
// non-zero exit. Neither path builds a client.
func parseArgs(argv []string) (args, error) {
	flags := flag.NewFlagSet("kos-node", flag.ContinueOnError)
	var config args
	flags.StringVar(&config.kubeconfig, "kubeconfig", "", "path to the kubeconfig; empty uses the in-cluster configuration")
	flags.DurationVar(&config.interval, "interval", agent.DefaultInterval, "pause between collection rounds")
	flags.BoolVar(&config.once, "once", false, "run one collection round and exit")
	flags.StringVar(&config.sysfs, "sysfs", "", "sysfs mount point; empty uses /sys")
	if err := flags.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			config.help = true
			return config, nil
		}
		return config, err
	}
	return config, nil
}

// buildLoop wires the collection loop: a collector that writes this host's fact
// object, a source that reads the host's block devices, and the round interval.
func buildLoop(hostname string, client dynamic.Interface, config args) *agent.Agent {
	node := &collector.Collector{
		Writer: &write.Writer{Dynamic: client, Resources: deviceResources()},
		Node:   hostname,
	}
	return &agent.Agent{
		Collector: node,
		Source:    collector.SysfsSource{Root: config.sysfs},
		Interval:  config.interval,
		Logger:    slog.Default(),
	}
}

// clusterClient builds the Kubernetes client from the kubeconfig path, or from
// the service account the node runs under when the path is empty.
func clusterClient(kubeconfig string) (dynamic.Interface, error) {
	config, err := clusterConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("build kubernetes client: %w", err)
	}
	return client, nil
}

// clusterConfig builds the client configuration: the given kubeconfig, or the
// service account the node runs under.
func clusterConfig(kubeconfig string) (*rest.Config, error) {
	if kubeconfig != "" {
		config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
		if err != nil {
			return nil, fmt.Errorf("read kubeconfig %s: %w", kubeconfig, err)
		}
		return config, nil
	}
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("read the in-cluster configuration: %w", err)
	}
	return config, nil
}

// deviceResources resolves the one class this agent writes, so the write path
// reaches the resource the object model declares.
func deviceResources() map[schema.GroupKind]string {
	name, ok := api.ResourceName("NodeDevice")
	if !ok {
		return nil
	}
	return map[schema.GroupKind]string{{Group: api.Group, Kind: "NodeDevice"}: name}
}
