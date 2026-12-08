// Copied from veeam-vpc-restore@14e0e58 internal/plan/copyvolume.go; changed: import path.

package plan

import "github.com/neil1taylor/vsphere-2-vpc/internal/help"

// CopyVolume is how a target volume is made for the copy. A volume made on a faster profile during the copy is
// lowered to the plan's profile before it is detached (issue 75). Zero IOPS and bandwidth mean the profile's own.
type CopyVolume struct {
	Profile       string
	IOPS          int
	BandwidthMbps int
	Lower         bool // true when the volume must be lowered to the plan's profile after the copy
}

const (
	maxTieredCopyGB = 4800  // 10iops-tier holds volumes up to this size
	maxGen2IOPS     = 48000 // above this an sdp volume needs a third-generation instance, and the worker is not one
	sdpDefaultIOPS  = 3000
	sdpDefaultMbps  = 1000
)

// CopyVolumeFor chooses the profile a volume of the given plan profile and size is made with. Tiered volumes are copied
// on 10iops-tier (256 KB throughput multiplier, 3,000 IOPS floor), as long as the size fits it. An sdp volume gets the
// most IOPS and bandwidth its size allows. Anything else is made on the plan's profile and left alone.
func CopyVolumeFor(final string, capacityGB int) CopyVolume {
	switch final {
	case "general-purpose", "5iops-tier":
		if capacityGB <= maxTieredCopyGB {
			return CopyVolume{Profile: "10iops-tier", Lower: true}
		}
	case "sdp":
		iops, mbps := sdpCeiling(capacityGB)
		return CopyVolume{Profile: "sdp", IOPS: iops, BandwidthMbps: mbps, Lower: true}
	}
	return CopyVolume{Profile: final}
}

// SDPDefaults are the IOPS and bandwidth an sdp volume has after the copy, which are the profile's defaults.
func SDPDefaults() (iops, mbps int) { return sdpDefaultIOPS, sdpDefaultMbps }

// sdpCeiling is IBM's table of the most an sdp volume of a size can have (Block Storage profiles page).
func sdpCeiling(gb int) (iops, mbps int) {
	switch {
	case gb <= 20:
		iops, mbps = 3000, 1000
	case gb <= 50:
		iops, mbps = 5000, 4096
	case gb <= 80:
		iops, mbps = 20000, 6144
	case gb <= 100:
		iops, mbps = 30000, 8192
	case gb <= 130:
		iops, mbps = 45000, 8192
	case gb <= 150:
		iops, mbps = 60000, 8192
	default:
		iops, mbps = 64000, 8192
	}
	return min(iops, maxGen2IOPS), mbps
}

const (
	minShareMbps  = 500  // the least VPC gives to volumes or to the network
	maxVolumeMbps = 7500 // the most total_volume_bandwidth takes on a worker profile
	netShareMbps  = 2000 // what the worker keeps for the network: the iSCSI read needs about 1,000
)

// WorkerVolumeBandwidth is the volume share of a worker's bandwidth. With no override it is the total minus 2,000 Mbps
// for the network, at most 7,500; where that leaves under 500, half. An override must leave 500 for each side.
func WorkerVolumeBandwidth(totalMbps, override int) (int, error) {
	if override != 0 {
		if override < minShareMbps || override > maxVolumeMbps || totalMbps-override < minShareMbps {
			return 0, help.Errorf("worker-bandwidth-out-of-range", override, totalMbps)
		}
		return override, nil
	}
	v := totalMbps - netShareMbps
	if v < minShareMbps {
		v = max(totalMbps/2, minShareMbps)
	}
	return min(v, maxVolumeMbps), nil
}
