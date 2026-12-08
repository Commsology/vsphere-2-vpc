package moves

import (
	"context"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// ReadConsole opens the serial console of a server in region and reads it for the given time, with the IBM Cloud
// client the move calls use, as opt says: it keeps only the last opt.Max bytes as it reads, and it types into the
// guest only with opt.Wake. The text is not filtered.
func (d Deps) ReadConsole(ctx context.Context, region, instanceID string, listen time.Duration, opt vpc.ConsoleRead) (string, error) {
	cloud, err := d.vpcClient(region)
	if err != nil {
		return "", err
	}
	return cloud.SerialConsoleTail(ctx, instanceID, listen, opt)
}

// bareMetalConsoleReader is a client that reads a bare metal server's serial console.
type bareMetalConsoleReader interface {
	BareMetalConsoleTail(ctx context.Context, id string, listen time.Duration, max int) (string, error)
}

// ReadBareMetalConsole opens the serial console of a bare metal server in region and reads it for the given time,
// keeping only the last max bytes. It takes the console from no other session and types only `console 1` at the
// controller prompt. The text is not filtered.
func (d Deps) ReadBareMetalConsole(ctx context.Context, region, serverID string, listen time.Duration, max int) (string, error) {
	cloud, err := d.vpcClient(region)
	if err != nil {
		return "", err
	}
	bm, ok := cloud.(bareMetalConsoleReader)
	if !ok {
		return "", help.Errorf("bm-not-available")
	}
	return bm.BareMetalConsoleTail(ctx, serverID, listen, max)
}
