// Command galactus-winvm drives a Windows VM by hand: the same operations
// galactus-node performs on a Linux node that hosts one (requirement R7.6).
// It exists so the VM can be set up and debugged without a control plane.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"time"

	"github.com/megakuul/galactus/internal/winvm"
)

const usage = `usage: galactus-winvm -config vm.json <command>

commands:
  create              prepare disk, firmware variables and config drive
  start               boot the VM (the first boot installs Windows)
  status              print state as JSON
  stop                shut the guest down, power off after -grace
  destroy             stop the VM and delete its state
  set-cpus <cores>    change the share of cores of the running VM
  set-memory <bytes>  change the share of memory of the running VM

The config file is the JSON form of winvm.Config, see
docs/spikes/windows-vm.md. You supply the Windows ISO and, where the edition
needs one, your product key.
`

func main() {
	config := flag.String("config", "", "path of the VM configuration (JSON)")
	grace := flag.Duration("grace", 2*time.Minute, "how long stop waits for the guest to shut down")
	wait := flag.Duration("wait", time.Minute, "how long set-memory waits for the guest to release memory")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	if *config == "" || flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*config, flag.Args(), *grace, *wait); err != nil {
		fmt.Fprintln(os.Stderr, "galactus-winvm:", err)
		os.Exit(1)
	}
}

func run(configPath string, args []string, grace, wait time.Duration) error {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	var cfg winvm.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	vm, err := winvm.New(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	need := func(n int) error {
		if len(args) != n+1 {
			return fmt.Errorf("%s takes %d argument(s)", args[0], n)
		}
		return nil
	}
	switch args[0] {
	case "create":
		return vm.Create(ctx)
	case "start":
		return vm.Start(ctx)
	case "stop":
		return vm.Stop(ctx, grace)
	case "destroy":
		return vm.Destroy(ctx)
	case "status":
		st, err := vm.Status(ctx)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	case "set-cpus":
		if err := need(1); err != nil {
			return err
		}
		cores, err := strconv.ParseFloat(args[1], 64)
		if err != nil {
			return err
		}
		return vm.SetCPUs(ctx, cores)
	case "set-memory":
		if err := need(1); err != nil {
			return err
		}
		bytes, err := strconv.ParseUint(args[1], 10, 64)
		if err != nil {
			return err
		}
		return vm.SetMemory(ctx, bytes, wait)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
