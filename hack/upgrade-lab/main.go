// upgrade-lab serves the interactive lab and starts disposable local storage.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/hack/upgrade-lab/internal/upgradelab"
)

func main() {
	port := flag.Int("port", 8086, "Loopback port for the lab UI (0 chooses a free port)")
	engine := flag.String("container-engine", "", "Podman or Docker executable")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, *port, *engine); err != nil {
		slog.Error("Upgrade lab stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, port int, engine string) error {
	if engine == "" {
		for _, name := range []string{"podman", "docker"} {
			if found, err := exec.LookPath(name); err == nil {
				engine = found
				break
			}
		}
		if engine == "" {
			return fmt.Errorf("install Podman or Docker to start local Postgres and DynamoDB")
		}
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	return upgradelab.Run(ctx, listener, engine, slog.Default())
}
