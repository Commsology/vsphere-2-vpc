package plan

import (
	"regexp"
	"sort"
	"strconv"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// maxNonSDPBootGB is the largest boot volume a profile other than sdp allows (spec section 9).
const maxNonSDPBootGB = 250

// BootVolumeFits is whether a boot volume of gb GB is allowed on the volume profile: up to 250 GB, or more on sdp.
func BootVolumeFits(profile string, gb int) bool { return gb <= maxNonSDPBootGB || profile == "sdp" }

// VolumeProfileFor is the volume profile the plan proposes: sdp for a boot disk over 250 GB, because the other
// profiles allow at most 250 GB for a boot volume, and general-purpose for everything else.
func VolumeProfileFor(role string, capacityGB int) string {
	if role == RoleBoot && capacityGB > maxNonSDPBootGB {
		return "sdp"
	}
	return "general-purpose"
}

// profileSizeRE reads the vCPU count and memory in GB from a profile name such as bx3d-4x20.
var profileSizeRE = regexp.MustCompile(`^[a-z]+[0-9]+[a-z]*-([0-9]+)x([0-9]+)$`)

type sized struct {
	name      string
	cpu, memG int
	gen3      bool
}

// ProposeProfile picks the smallest profile with at least cpu vCPUs and memoryMB of memory: the smallest third
// generation profile (bx3d and the like) if there is one. A BIOS source falls back to the smallest second generation
// profile. An EFI source cannot boot on one, so with no third generation profile it is an error. Smallest means
// fewest vCPUs, then least memory, then name. Only the balanced, compute and memory families are considered.
func ProposeProfile(profiles []vpc.Profile, cpu, memoryMB int, firmware string) (string, error) {
	return proposeProfile(profiles, cpu, memoryMB, firmware, false)
}

// ProposeBIOSProfile is ProposeProfile for a backup that boots by BIOS, where VBR cannot say whether its boot disk is
// a GPT disk with only a BIOS boot partition: a second-generation profile boots every BIOS layout and a third-generation
// one does not (helper finding P-05), so the smallest second-generation profile that fits is chosen, and a
// third-generation one only when none does.
func ProposeBIOSProfile(profiles []vpc.Profile, cpu, memoryMB int) (string, error) {
	return proposeProfile(profiles, cpu, memoryMB, "bios", true)
}

func proposeProfile(profiles []vpc.Profile, cpu, memoryMB int, firmware string, gen2First bool) (string, error) {
	var gen3, gen2 []sized
	for _, p := range profiles {
		switch p.Family {
		case "balanced", "compute", "memory":
		default:
			continue
		}
		m := profileSizeRE.FindStringSubmatch(p.Name)
		if m == nil {
			continue
		}
		c, _ := strconv.Atoi(m[1])
		g, _ := strconv.Atoi(m[2])
		if c < cpu || g*1024 < memoryMB {
			continue
		}
		s := sized{name: p.Name, cpu: c, memG: g, gen3: isGen3(p.Name)}
		if s.gen3 {
			gen3 = append(gen3, s)
		} else {
			gen2 = append(gen2, s)
		}
	}
	pool := gen3
	if gen2First && len(gen2) > 0 {
		pool = gen2
	}
	if len(pool) == 0 && firmware != "efi" {
		pool = gen2
	}
	if len(pool) == 0 {
		return "", help.Errorf("plan-no-profile-fits", cpu, memoryMB/1024, firmware)
	}
	sort.Slice(pool, func(i, j int) bool {
		a, b := pool[i], pool[j]
		if a.cpu != b.cpu {
			return a.cpu < b.cpu
		}
		if a.memG != b.memG {
			return a.memG < b.memG
		}
		return a.name < b.name
	})
	return pool[0].name, nil
}

// minVolumeGB is the smallest capacity VPC accepts per volume profile. The tiered profiles, general-purpose and
// custom start at 10 GB (tested: `ibmcloud is volume-profile general-purpose` gives 10 to 16000, finding B-3b);
// sdp starts at 1 GB (cited: IBM Cloud docs, "Block Storage for VPC profiles", SDP 1 to 32,000 GB; not checked live).
var minVolumeGB = map[string]int{"general-purpose": 10, "5iops-tier": 10, "10iops-tier": 10, "custom": 10, "sdp": 1}

// MinVolumeGB is the smallest capacity VPC accepts for a volume on a profile; 0 when the profile is not known.
func MinVolumeGB(profile string) int { return minVolumeGB[profile] }
