// Command v2v-reader copies one disk from ESXi over NFC to a block device.
// It reads a JSON reader.Job from stdin, so the token is never in a process
// argument, and exits 0 only when the copy is complete and synced.
//
// "v2v-reader receive" is the receiver of an agent move: it reads a JSON guestrecv.Job from stdin and serves the
// agent's streams until it is told to stop. "v2v-reader ctl <verb>" gives that receiver an order over its unix socket;
// the verb's JSON argument is read from stdin and the answer is written to stdout.
//
// "v2v-reader classic-list SRC BOOT OUT" and "v2v-reader classic-copy SRC DST BOOT OUT PROGRESS BEFORE TOTAL" are the two halves
// of the fetch of a Classic server's disk (classic-fetch.sh): the first saves the extents of SRC that a copy must read, the
// second copies them onto DST. The exit code says what failed: 5 the source, 6 the target, 1 anything else.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestrecv"
	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"
	"github.com/neil1taylor/vsphere-2-vpc/internal/reader"
)

func main() {
	if err := dispatch(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "v2v-reader:", err)
		os.Exit(exitCode(err))
	}
}

func dispatch(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return run()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch args[0] {
	case "receive":
		var j guestrecv.Job
		if err := json.NewDecoder(in).Decode(&j); err != nil {
			return fmt.Errorf("read job from stdin: %w", err)
		}
		if j.Dir == "" {
			j.Dir = guestrecv.DefaultDir
		}
		return guestrecv.Run(ctx, j)
	case "ctl":
		if len(args) != 2 {
			return fmt.Errorf("ctl needs one verb")
		}
		return guestrecv.Ctl(ctx, guestrecv.DefaultDir, args[1], in, out)
	case "classic-list":
		return classicList(args[1:], out)
	case "classic-copy":
		return classicCopy(args[1:])
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func run() error {
	var j reader.Job
	if err := json.NewDecoder(os.Stdin).Decode(&j); err != nil {
		return fmt.Errorf("read job from stdin: %w", err)
	}
	if j.Device == "" {
		return fmt.Errorf("job has no Device")
	}
	mode := os.O_WRONLY
	if j.Compare {
		mode = os.O_RDONLY
	}
	dev, err := os.OpenFile(j.Device, mode, 0)
	if err != nil {
		return err
	}
	defer dev.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return reader.Run(ctx, j, nfc.Open, dev)
}
