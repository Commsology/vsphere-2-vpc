package engine

import (
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/worker"
)

// The worker session is what a bare metal move uses to reach the server's drives (plan Task 7).
func TestWorkerSessionIsRemoteDrives(t *testing.T) {
	var _ RemoteDrives = (*worker.Session)(nil)
}
