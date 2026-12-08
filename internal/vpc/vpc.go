// Copied from veeam-vpc-restore@14e0e58 internal/vpc/vpc.go; changed: none.

// Package vpc is the narrow interface the restore engine needs from IBM Cloud
// VPC, with a real implementation over the IBM VPC Go SDK (sdk.go).
package vpc

import (
	"context"
	"fmt"
	"time"
)

// Placement says where in the VPC a server goes. Names are accepted; the real
// client turns them into ids.
type Placement struct {
	Zone          string
	ResourceGroup string
	VPC           string
	Subnet        string
	// ReservedIPID is a reserved IP in the subnet that the server's primary interface binds by id, which fixes its
	// private address. Empty gives the server an automatic address.
	ReservedIPID   string
	SecurityGroups []string
}

// VolumeSpec is a volume to create with a stock-image server.
type VolumeSpec struct {
	Name       string
	CapacityGB int
	Profile    string
	// IOPS and BandwidthMbps are set only for an sdp volume; 0 leaves the profile's default.
	IOPS          int
	BandwidthMbps int
}

// VolumeState is a volume as VPC reports it now.
type VolumeState struct {
	Profile       string
	IOPS          int
	BandwidthMbps int
	Status        string
	CapacityGB    int
}

// Volume is a created volume.
type Volume struct {
	ID   string
	Name string
	// CRN is the volume's Cloud Resource Name, which the tagging service takes. Empty while VPC has not reported it.
	CRN string
}

// Instance is a server as the engine needs to see it.
type Instance struct {
	ID          string
	Name        string
	Status      string
	PrimaryIP   string
	BootVolume  Volume
	DataVolumes []Volume // in the order they were asked for
	// CRN is the server's Cloud Resource Name.
	CRN string
}

// StockSpec asks for a short-lived server made from a stock image, whose boot
// and data volumes survive its deletion. IBM bills an OS according to the image
// a boot volume came from, so the target's boot volume starts here (spec 5.2 step 4).
type StockSpec struct {
	Name      string
	Image     string
	Profile   string
	KeyID     string
	Placement Placement
	Boot      VolumeSpec
	Data      []VolumeSpec
}

// WorkerSpec asks for the worker server.
type WorkerSpec struct {
	Name      string
	Image     string
	Profile   string
	KeyID     string
	UserData  string
	BootGB    int
	Placement Placement
	// TotalVolumeBandwidthMbps is the worker's share of its bandwidth for volumes; 0 leaves VPC's default.
	TotalVolumeBandwidthMbps int
	// ScratchGB, when above zero, gives the worker a data volume of this many GB for an OVA to be downloaded onto. The
	// volume is deleted with the worker.
	ScratchGB int
}

// TargetSpec asks for the restored server, made from existing volumes.
type TargetSpec struct {
	Name          string
	Profile       string
	Placement     Placement
	BootVolumeID  string
	DataVolumeIDs []string
	KeyName       string // optional existing key to inject
	SecureBoot    bool
}

// Client is what the engine uses.
type Client interface {
	CreateKey(ctx context.Context, p Placement, name, publicKey string) (string, error)
	DeleteKey(ctx context.Context, id string) error
	FindKey(ctx context.Context, name string) (string, bool, error)
	// FindKeyType says the type of a key found by name: rsa or ed25519.
	FindKeyType(ctx context.Context, name string) (keyType string, found bool, err error)

	// ImageOS says the operating system VPC reports for an image given by name or id, family and name together,
	// such as "Windows Server windows-server-2022-amd64".
	ImageOS(ctx context.Context, image string) (string, error)

	// FindSecurityGroup says whether a security group, given by name or id, exists in the named VPC. Step 1 refuses a
	// plan that names one the VPC does not have.
	FindSecurityGroup(ctx context.Context, vpcName, group string) (found bool, err error)

	// ImageMinimumGB says the smallest boot volume, in GB, that VPC accepts for an image given by name or id.
	ImageMinimumGB(ctx context.Context, image string) (int, error)

	// FindImage says whether an image, given by name or id, exists in the region and what its status is. Step 1
	// refuses a stock or worker image that is missing or not available.
	FindImage(ctx context.Context, image string) (status string, found bool, err error)

	// SubnetAddresses reads a subnet's range and the reserved IPs in it. Step 1 checks a fixed address against it.
	SubnetAddresses(ctx context.Context, vpcName, subnet string) (SubnetAddresses, error)

	// ReserveIP reserves an address in the placement's subnet under a name, with auto delete off, and returns its id.
	// It is idempotent: a reserved IP with this name and address is returned as it is. An address or name another
	// reserved IP holds is an error.
	ReserveIP(ctx context.Context, p Placement, name, address string) (string, error)
	// FindReservedIP finds a reserved IP in the placement's subnet by name.
	FindReservedIP(ctx context.Context, p Placement, name string) (id string, found bool, err error)
	// SetReservedIPAutoDelete switches whether VPC deletes a reserved IP together with the server it is bound to.
	SetReservedIPAutoDelete(ctx context.Context, p Placement, id string, autoDelete bool) error
	// DeleteReservedIP deletes a reserved IP; one that is already gone is not an error.
	DeleteReservedIP(ctx context.Context, p Placement, id string) error

	CreateStockInstance(ctx context.Context, s StockSpec) (Instance, error)
	CreateWorker(ctx context.Context, s WorkerSpec) (Instance, error)
	CreateTarget(ctx context.Context, s TargetSpec) (Instance, error)
	GetInstance(ctx context.Context, id string) (Instance, error)
	FindInstance(ctx context.Context, name string) (string, bool, error)
	WaitRunning(ctx context.Context, id string, timeout time.Duration) (Instance, error)
	// StopInstance stops a server and waits until it is stopped. The server and its volumes are kept.
	StopInstance(ctx context.Context, id string, timeout time.Duration) error
	DeleteInstance(ctx context.Context, id string) error
	WaitInstanceGone(ctx context.Context, id string, timeout time.Duration) error

	AttachVolume(ctx context.Context, instanceID, volumeID, name string) (string, error)
	DetachVolume(ctx context.Context, instanceID, attachmentID string) error
	WaitVolumeFree(ctx context.Context, volumeID string, timeout time.Duration) error
	FindVolume(ctx context.Context, name string) (string, bool, error)
	DeleteVolume(ctx context.Context, id string) error

	// GetVolume reads a volume's profile, IOPS, bandwidth and status.
	GetVolume(ctx context.Context, id string) (VolumeState, error)
	// SetVolumeProfile changes a tiered volume to another tiered profile. VPC wants the volume attached to a running server.
	SetVolumeProfile(ctx context.Context, id, profile string) error
	// SetVolumeIOPS and SetVolumeBandwidth change an sdp volume; VPC takes them in separate requests.
	SetVolumeIOPS(ctx context.Context, id string, iops int) error
	SetVolumeBandwidth(ctx context.Context, id string, mbps int) error
	// ExpandVolume asks VPC to make a volume gb GB; it answers before the volume has grown, which GetVolume shows.
	ExpandVolume(ctx context.Context, id string, gb int) error
	// WaitVolumeAvailable waits until a volume's status is available, that is until a change has been applied.
	WaitVolumeAvailable(ctx context.Context, id string, timeout time.Duration) error
	// InstanceProfileBandwidth is the total bandwidth in Mbps of an instance profile.
	InstanceProfileBandwidth(ctx context.Context, profile string) (int, error)

	// KeyCRN reads the Cloud Resource Name of an SSH key.
	KeyCRN(ctx context.Context, id string) (string, error)
	// Tag attaches user tags to resources given by CRN, through the Global Tagging API.
	Tag(ctx context.Context, crns []string, tags []string) error

	// SerialConsole connects to the serial console, sends a return and reads for the given time.
	SerialConsole(ctx context.Context, instanceID string, listen time.Duration) (string, error)
	// TypeAtVNC opens a VNC console session, waits for the screen to settle, and types text (digits only) and Enter. The
	// text is a secret: no error, log or request holds it.
	TypeAtVNC(ctx context.Context, instanceID, text string) error
}

// TimeoutError says what a wait was waiting for.
type TimeoutError struct {
	What    string
	Timeout time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("timed out after %s waiting for %s", e.Timeout, e.What)
}

// WaitFor calls check every interval until it reports done, fails, the context ends or the timeout passes.
func WaitFor(ctx context.Context, timeout, interval time.Duration, what string, check func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, err := check()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if time.Now().After(deadline) {
			return &TimeoutError{What: what, Timeout: timeout}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// SerialOf returns the serial number a guest sees for a volume attachment: the
// first 20 characters of the attachment id (P-05). A volume has a new serial
// every time it is attached.
func SerialOf(attachmentID string) string {
	if len(attachmentID) > 20 {
		return attachmentID[:20]
	}
	return attachmentID
}
