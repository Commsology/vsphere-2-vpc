// Command v2v moves a vSphere VM to an IBM Cloud VPC virtual server. With V2V_URL set it asks v2vd to plan and run the
// move; with --local it runs the move in this process.
package main

import (
	"context"
	"os"

	"github.com/neil1taylor/vsphere-2-vpc/internal/cli"
)

func main() {
	// With --local, SIGINT cancels a running move, which then removes what it made; move cancel sends SIGINT. SIGTERM
	// ends the process: a warm move that is copying is left running for move resume, and any other move is cancelled.
	// A client of v2vd only stops watching: the move is v2vd's and carries on.
	ctx, stop := cli.SignalContext(context.Background())
	code := cli.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr, cli.DefaultDeps())
	stop()
	os.Exit(code)
}
