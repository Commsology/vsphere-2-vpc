package moves

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestos"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// BareMetalLimit is how many bare metal servers VPC lets an account have in a region (spec 3.4, bm-account-limit).
const BareMetalLimit = 25

// ramProvedImages are the IBM image systems a bare metal server has been run from RAM on, which the copy needs. RHEL's
// image could not free its boot drive in finding S-354; the kexec start for it is built (issue #380, D141 to D147)
// and waits for a lab run. "rhel" is added here when that run passes, and nothing else changes.
var ramProvedImages = map[string]bool{"ubuntu": true}

// secureBootOnly matches an allowed-use expression that allows an image only with secure boot, which a bare metal
// plan refuses (bm-secure-boot-not-proved).
var secureBootOnly = regexp.MustCompile(`enable_secure_boot\s*==\s*true`)

// ReuseAllowUnownedSetting is the v2vd setting that lets a plan's confirmWipe take effect: without it no plan can wipe a
// bare metal server this tool did not make.
const ReuseAllowUnownedSetting = "V2V_REUSE_ALLOW_UNOWNED"

// allowUnownedReuse says whether v2vd's administrator allows a plan to reuse a server this tool did not make.
func (d Deps) allowUnownedReuse() bool {
	return strings.EqualFold(strings.TrimSpace(d.Getenv(ReuseAllowUnownedSetting)), "true")
}

// bareMetalCloud is the VPC client a bare metal plan is checked with.
type bareMetalCloud interface {
	vpc.BareMetal
	vpc.SSHRangeChecker
}

// bareMetalOf is the client's bare metal calls. A client without them cannot check a bare metal plan, so the plan is
// not passed unchecked.
func bareMetalOf(cloud VPC) (bareMetalCloud, error) {
	if bm, ok := cloud.(bareMetalCloud); ok {
		return bm, nil
	}
	return nil, help.Errorf("bm-not-available")
}

// bareMetalFacts is what the cloud says about a bare metal plan's profile and the images it can be ordered with.
type bareMetalFacts struct {
	profile vpc.BareMetalProfile
	// images are the available images VPC allows on a bare metal server without secure boot.
	images []vpc.BareMetalImage
}

// loadBareMetal reads the plan's profile and the images allowed on bare metal. A plan with no profile is refused with
// the profiles that have capacity in its zone; the tool never chooses one (D116).
func loadBareMetal(ctx context.Context, bm bareMetalCloud, p plan.Plan) (bareMetalFacts, error) {
	profiles, err := bm.BareMetalProfiles(ctx)
	if err != nil {
		return bareMetalFacts{}, help.Errorf("bm-cloud-check-failed", "list the bare metal profiles", err)
	}
	if p.Target.Profile == "" {
		have, err := bm.BareMetalCapacity(ctx, p.Target.Zone)
		if err != nil {
			return bareMetalFacts{}, help.Errorf("bm-cloud-check-failed", "read the bare metal capacity of zone "+p.Target.Zone, err)
		}
		var list []string
		for _, pr := range profiles {
			if slices.Contains(have, pr.Name) {
				list = append(list, describeProfile(pr, bm.BareMetalProfilePrice(ctx, pr.Name)))
			}
		}
		text := "none"
		if len(list) > 0 {
			text = strings.Join(list, "; ")
		}
		return bareMetalFacts{}, help.Refusals{help.New("bm-profile-required", p.Target.Zone, text)}
	}
	f := bareMetalFacts{}
	found := false
	var names []string
	for _, pr := range profiles {
		names = append(names, pr.Name)
		if pr.Name == p.Target.Profile {
			f.profile, found = pr, true
		}
	}
	if !found {
		return bareMetalFacts{}, help.Refusals{help.New("bm-profile-unknown", p.Target.Profile, p.Target.Region, strings.Join(names, ", "))}
	}
	images, err := bm.BareMetalImages(ctx)
	if err != nil {
		return bareMetalFacts{}, help.Errorf("bm-cloud-check-failed", "list the images allowed on bare metal", err)
	}
	for _, im := range images {
		if !secureBootOnly.MatchString(im.AllowedUse) {
			f.images = append(f.images, im)
		}
	}
	return f, nil
}

// profileDrives is the size in GB of each drive of a profile, by drive number. Drive 0 is the boot drive: the profile's
// first disk entry, since the API marks none (on a profile with one entry this is all it can be, finding S-354; on a
// profile with more, the worker finds the boot drive in the server's own system). Drives 1 on are the other entries,
// each counted out by its quantity.
func profileDrives(pr vpc.BareMetalProfile) []int {
	out := []int{pr.Boot.SizeGB}
	for _, g := range pr.Secondary {
		for range g.Count {
			out = append(out, g.SizeGB)
		}
	}
	return out
}

// fillDrives gives the boot disk the boot drive and each data disk the next secondary drive, in the source's order,
// with the drive's size from the profile. A disk the profile has no drive for gets none, which the plan check refuses.
func fillDrives(p *plan.Plan, pr vpc.BareMetalProfile) {
	drives := profileDrives(pr)
	var out []plan.BareMetalDisk
	next := 1
	for _, d := range p.Disks {
		drive := 0
		if d.Role != plan.RoleBoot {
			drive, next = next, next+1
		}
		if drive < len(drives) {
			out = append(out, plan.BareMetalDisk{Disk: d.Name, DiskKey: d.Key, Drive: drive, DriveGB: drives[drive]})
		}
	}
	p.Target.BareMetal.Disks = out
}

// sameDisk says whether two drive entries are for the same plan disk. Each is read as Maps reads it, so an entry that
// names the disk and one that gives its key only are the same when they point at the same disk.
func sameDisk(disks []plan.Disk, a, b plan.BareMetalDisk) bool {
	for _, d := range disks {
		if a.Maps(d) && b.Maps(d) {
			return true
		}
	}
	return false
}

// chooseDrives moves each disk the request names to the drive it chooses, with that drive's size from the profile. A
// disk the VM does not have is refused. A drive the profile does not have is left for the plan check to refuse.
func chooseDrives(p *plan.Plan, pr vpc.BareMetalProfile, choices []plan.BareMetalDisk) error {
	drives := profileDrives(pr)
	for _, c := range choices {
		found := false
		for i, m := range p.Target.BareMetal.Disks {
			if !sameDisk(p.Disks, m, c) {
				continue
			}
			found = true
			m.Drive, m.DriveGB = c.Drive, 0
			if c.Drive >= 0 && c.Drive < len(drives) {
				m.DriveGB = drives[c.Drive]
			}
			p.Target.BareMetal.Disks[i] = m
		}
		if !found {
			return help.Errorf("bm-too-few-drives", c.Label(), "the VM has no such disk")
		}
	}
	return nil
}

// bareMetalImageOf chooses the newest image of the system and major version the guest's server is ordered with (spec
// 3.3). With none, a guest that needs its own licensed image is left to bm-licence-no-image, and any other guest is
// refused here.
func bareMetalImageOf(f bareMetalFacts, g plan.Guest) (string, error) {
	want := plan.BareMetalOrderImage(g)
	names := make([]string, len(f.images))
	for i, im := range f.images {
		names[i] = im.Name
	}
	if n, ok := guestos.PickImage(names, want); ok {
		return n, nil
	}
	if want.System != "ubuntu" {
		return "", nil
	}
	return "", help.Errorf("plan-no-image-found", "the region has no "+want.String()+" image that VPC allows on a bare metal server without secure boot")
}

// checkBareMetalCloud applies the checks of spec 3.4 that ask the cloud: capacity in the subnet's zone, the account's
// server limit, the image and licence, each drive's size and SSH from the worker's subnet. It returns the plan's
// warnings, with its cost, or help.Refusals holding every reason.
func (d Deps) checkBareMetalCloud(ctx context.Context, cloud VPC, bm bareMetalCloud, p plan.Plan, f bareMetalFacts) ([]help.Message, error) {
	var r help.Refusals
	add := func(rs help.Refusals, err error) error {
		r = append(r, rs...)
		return err
	}
	var reuse help.Message
	if p.Target.ReusesServer() {
		// the server exists, so nothing is ordered: there is no capacity to find and no room to make
		note, rs, err := d.checkReuse(ctx, bm, p, f.profile)
		if err != nil {
			return nil, err
		}
		reuse, r = note, append(r, rs...)
	} else {
		if err := add(checkCapacity(ctx, bm, p, f.profile)); err != nil {
			return nil, err
		}
		if err := add(d.checkAccountLimit(ctx, bm, p.Target.Region)); err != nil {
			return nil, err
		}
	}
	r = append(r, checkBareMetalImage(p, f)...)
	r = append(r, checkDriveSizes(p, f.profile)...)
	warns, refused := d.checkServerSSH(ctx, cloud, bm, p)
	r = append(r, refused...)
	if len(r) > 0 {
		return nil, r
	}
	if p.Target.ReusesServer() {
		return append(warns, reuse), nil
	}
	return append(warns, costNote(ctx, bm, p)), nil
}

// driveSizes lists a server's drives as a person reads them: "1 x 480 GB, 2 x 3200 GB".
func driveSizes(disks []vpc.BareMetalDisk) string {
	count := map[int]int{}
	var sizes []int
	for _, d := range disks {
		if count[d.SizeGB] == 0 {
			sizes = append(sizes, d.SizeGB)
		}
		count[d.SizeGB]++
	}
	slices.Sort(sizes)
	var parts []string
	for _, sz := range sizes {
		parts = append(parts, fmt.Sprintf("%d x %d GB", count[sz], sz))
	}
	if len(parts) == 0 {
		return "none listed"
	}
	return strings.Join(parts, ", ")
}

// driveGBOf is the size the plan expects of a drive: the plan's own figure, or the profile's when it gives none.
func driveGBOf(m plan.BareMetalDisk, pr vpc.BareMetalProfile) int {
	if m.DriveGB > 0 {
		return m.DriveGB
	}
	if drives := profileDrives(pr); m.Drive >= 0 && m.Drive < len(drives) {
		return drives[m.Drive]
	}
	return 0
}

// checkReuse checks the existing server a plan names, with the cloud's own answers (spec 16.2). It returns the note that
// shows the server's name, profile, drives and cost, or the reasons the plan is refused.
func (d Deps) checkReuse(ctx context.Context, bm bareMetalCloud, p plan.Plan, pr vpc.BareMetalProfile) (help.Message, help.Refusals, error) {
	ref := p.Target.ReusedServer()
	srv, found, err := vpc.ResolveBareMetal(ctx, bm, ref)
	if err != nil {
		return help.Message{}, nil, help.Errorf("bm-cloud-check-failed", "read bare metal server "+ref, err)
	}
	if !found {
		return help.Message{}, help.Refusals{help.New("bm-reuse-not-found", ref, p.Target.Region)}, nil
	}
	var r help.Refusals
	if srv.Status != "stopped" && srv.Status != "running" {
		r = append(r, help.New("bm-reuse-busy", srv.Name, srv.Status))
	}
	if srv.Profile != p.Target.Profile {
		r = append(r, help.New("bm-reuse-wrong-profile", srv.Name, srv.Profile, p.Target.Profile, srv.Profile))
	}
	confirmed := false
	if id := p.Target.BareMetal.ReuseServerID; id != "" && id != srv.ID {
		r = append(r, help.New("bm-reuse-not-ours", srv.Name, "is not the server the plan was made for: the plan holds server id "+id+" and the name now names "+srv.ID,
			"propose the plan again"))
	} else if why := vpc.NotOurs(srv, p.Target.ResourceGroup); why != "" {
		switch allowed := d.allowUnownedReuse(); {
		case p.Target.BareMetal.ConfirmWipe && allowed:
			confirmed = true
		case allowed:
			r = append(r, help.New("bm-reuse-not-ours", srv.Name, why, "if you are sure, set target.bareMetal.confirmWipe to true (v2v plan --bm-confirm-wipe) to let the move wipe it"))
		default:
			r = append(r, help.New("bm-reuse-not-ours", srv.Name, why, "a plan cannot wipe a server this tool did not make unless v2vd's administrator sets "+ReuseAllowUnownedSetting+" to true and the plan has target.bareMetal.confirmWipe"))
		}
	}
	if p.Target.IP != srv.PrimaryIP {
		r = append(r, help.New("bm-reuse-ip-mismatch", p.Target.IP, srv.Name, srv.PrimaryIP, srv.PrimaryIP))
	}
	r = append(r, reuseDrivesFit(p, pr, srv)...)
	rs, err := d.reuseInUse(srv, ref, p.Target.Region)
	if err != nil {
		return help.Message{}, nil, err
	}
	r = append(r, rs...)
	extra := ""
	if confirmed {
		extra = "; this tool did not make that server, and confirmWipe lets the move wipe it"
	}
	price := bm.BareMetalProfilePrice(ctx, srv.Profile)
	return help.New("note-bm-reuse", srv.Name, srv.Profile, driveSizes(srv.Disks), priceText(price), extra), r, nil
}

// reuseDrivesFit refuses a server that lacks a drive of the size the plan puts a disk on. Each drive of the plan needs a
// drive of its own of that size on the server, whatever order the API lists them in.
func reuseDrivesFit(p plan.Plan, pr vpc.BareMetalProfile, srv vpc.BareMetalServer) help.Refusals {
	free := map[int]int{}
	for _, dk := range srv.Disks {
		free[dk.SizeGB]++
	}
	var r help.Refusals
	for _, m := range p.Target.BareMetal.Disks {
		name, want := m.Label(), driveGBOf(m, pr)
		for _, dk := range p.Disks {
			if m.Maps(dk) {
				name = dk.Name
			}
		}
		if free[want] == 0 {
			r = append(r, help.New("bm-reuse-drives-too-small", srv.Name, driveSizes(srv.Disks), name, want))
			continue
		}
		free[want]--
	}
	return r
}

// reuseInUse refuses a server another running move of this tool is using: it names the same server by name or id, or has
// recorded the server's id, as a move that ordered the server itself does.
func (d Deps) reuseInUse(srv vpc.BareMetalServer, ref, region string) (help.Refusals, error) {
	if d.Store == nil {
		return nil, nil
	}
	recs, err := d.Store.ListRecords()
	if err != nil {
		return nil, help.Errorf("bm-cloud-check-failed", "read the move records", err)
	}
	for _, rec := range recs {
		if rec.Outcome.Status != store.StatusRunning {
			continue
		}
		if rec.Plan.Target.Region != region {
			continue
		}
		other := rec.Plan.Target.ReusedServer()
		named := other != "" && (other == ref || other == srv.ID || other == srv.Name)
		if named || rec.BareMetal != nil && rec.BareMetal.ServerID == srv.ID {
			return help.Refusals{help.New("bm-reuse-in-use", rec.ID, srv.Name)}, nil
		}
	}
	return nil, nil
}

// checkCapacity refuses a profile without capacity in the subnet's zone, naming the zones that have it (spec 3.4).
func checkCapacity(ctx context.Context, bm bareMetalCloud, p plan.Plan, pr vpc.BareMetalProfile) (help.Refusals, error) {
	zone := p.Target.Zone
	zones := append([]string{zone}, pr.Zones...)
	var other []string
	inZone := false
	for i, z := range zones {
		if i > 0 && z == zone {
			continue
		}
		have, err := bm.BareMetalCapacity(ctx, z)
		if err != nil {
			return nil, help.Errorf("bm-cloud-check-failed", "read the bare metal capacity of zone "+z, err)
		}
		switch {
		case !slices.Contains(have, pr.Name):
		case z == zone:
			inZone = true
		default:
			other = append(other, z)
		}
	}
	if inZone {
		return nil, nil
	}
	where := "no zone of region " + p.Target.Region + " has capacity for it now"
	if len(other) > 0 {
		where = "it has capacity in " + strings.Join(other, ", ")
	}
	return help.Refusals{help.New("bm-no-capacity-in-zone", pr.Name, zone, p.Target.Subnet, where, zone)}, nil
}

// bareMetalCount is the bare metal servers VPC lists in the region, and the running bare metal moves of this tool in
// the region that have not ordered theirs yet, which VPC does not list.
func (d Deps) bareMetalCount(ctx context.Context, bm bareMetalCloud, region string) (listed, waiting int, err error) {
	if listed, err = bm.CountBareMetalServers(ctx); err != nil {
		return 0, 0, help.Errorf("bm-cloud-check-failed", "count the account's bare metal servers", err)
	}
	if d.Store == nil {
		return listed, 0, nil
	}
	recs, err := d.Store.ListRecords()
	if err != nil {
		return 0, 0, help.Errorf("bm-cloud-check-failed", "read the move records", err)
	}
	for _, rec := range recs {
		if rec.Outcome.Status == store.StatusRunning && rec.Plan.Target.IsBareMetal() && !rec.Plan.Target.ReusesServer() && rec.Plan.Target.Region == region && !ordered(rec) {
			waiting++
		}
	}
	return listed, waiting, nil
}

// ordered says whether a move has ordered its bare metal server: its ledger holds the server with an id.
func ordered(rec store.Record) bool {
	for _, e := range rec.Ledger.Entries {
		if e.Type == store.LedgerBareMetalServer && e.ID != "" {
			return true
		}
	}
	return false
}

// checkAccountLimit refuses a plan when the account has no room for one more bare metal server in the region.
func (d Deps) checkAccountLimit(ctx context.Context, bm bareMetalCloud, region string) (help.Refusals, error) {
	listed, waiting, err := d.bareMetalCount(ctx, bm, region)
	if err != nil {
		return nil, err
	}
	if listed+waiting < BareMetalLimit {
		return nil, nil
	}
	return help.Refusals{help.New("bm-account-limit", listed, region, waiting, BareMetalLimit)}, nil
}

// BareMetalRoom is how many more bare metal servers the account can have in a region: the limit, less the servers VPC
// lists and the moves of this tool that have not ordered theirs yet. A batch checks its bare metal entries against it
// all together, before any starts.
func (d Deps) BareMetalRoom(ctx context.Context, region string) (int, error) {
	cloud, err := d.vpcClient(region)
	if err != nil {
		return 0, err
	}
	bm, err := bareMetalOf(cloud)
	if err != nil {
		return 0, err
	}
	listed, waiting, err := d.bareMetalCount(ctx, bm, region)
	if err != nil {
		return 0, err
	}
	return BareMetalLimit - listed - waiting, nil
}

// checkBareMetalImage refuses a licence ibm guest whose own image the region does not allow on bare metal or that
// cannot yet run from RAM, and a stock image that cannot order the server.
func checkBareMetalImage(p plan.Plan, f bareMetalFacts) help.Refusals {
	guest := guestos.OS{System: p.Guest.OSSystem, Version: p.Guest.OSVersion}
	want := plan.BareMetalOrderImage(p.Guest)
	if want.System != "ubuntu" {
		var names []string
		for _, im := range f.images {
			names = append(names, im.Name)
		}
		switch _, ok := guestos.PickImage(names, want); {
		case !ok:
			return help.Refusals{help.New("bm-licence-no-image", guest, want, "the region has no image of it that VPC allows on a bare metal server")}
		case !ramProvedImages[want.System]:
			return help.Refusals{help.New("bm-licence-no-image", guest, want, "a server ordered with that image cannot yet run from RAM, which the copy needs (finding S-354)")}
		}
	}
	stock := p.Target.StockImage
	if stock == "" {
		return nil
	}
	if !slices.ContainsFunc(f.images, func(im vpc.BareMetalImage) bool { return im.Name == stock }) {
		return help.Refusals{help.New("bm-image-not-allowed", stock, "it is not an available image that VPC allows on a bare metal server without secure boot in region "+p.Target.Region)}
	}
	if os, ok := guestos.FromImage(stock); ok && !ramProvedImages[os.System] {
		return help.Refusals{help.New("bm-image-not-allowed", stock, "a server ordered with IBM's "+os.String()+" image cannot yet run from RAM, which the copy needs (finding S-354)")}
	}
	return nil
}

// checkDriveSizes refuses a drive the profile does not have, and a drive size that is not known or is not the
// profile's, so a plan written by hand cannot skip the size check.
func checkDriveSizes(p plan.Plan, pr vpc.BareMetalProfile) help.Refusals {
	if p.Target.BareMetal == nil {
		return nil
	}
	drives := profileDrives(pr)
	var r help.Refusals
	for _, m := range p.Target.BareMetal.Disks {
		name := m.Label()
		for _, d := range p.Disks {
			if m.Maps(d) {
				name = d.Name
			}
		}
		switch {
		case m.Drive < 0 || m.Drive >= len(drives):
			r = append(r, help.New("bm-too-few-drives", name, fmt.Sprintf("profile %s has no drive %d", pr.Name, m.Drive)))
		case m.DriveGB == 0:
			r = append(r, help.New("bm-drive-size-unknown", m.Drive, name, drives[m.Drive], pr.Name))
		case m.DriveGB != drives[m.Drive]:
			r = append(r, help.New("bm-drive-size-differs", m.Drive, name, m.DriveGB, pr.Name, drives[m.Drive], drives[m.Drive]))
		}
	}
	return r
}

// checkServerSSH refuses a plan whose server's security groups let no SSH in from the worker's subnet, the way the
// worker reaches the server's drives (D118). When the rules cannot settle it, the plan gets a warning instead.
func (d Deps) checkServerSSH(ctx context.Context, cloud VPC, bm bareMetalCloud, p plan.Plan) ([]help.Message, help.Refusals) {
	workersAt := p.Target.Subnet
	if sn := strings.TrimSpace(d.Getenv(WorkerSubnetSetting)); sn != "" {
		workersAt = sn
	}
	what := "the VPC's default security group"
	if g := p.Target.SecurityGroups; len(g) > 0 {
		what = "the server's security group " + strings.Join(g, " and ")
	}
	unconfirmed := func(cidr, why string) []help.Message {
		admits := cidr
		if cidr == "" {
			cidr, admits = "range not known", "subnet "+workersAt
		}
		return []help.Message{help.New("bm-ssh-from-worker-unconfirmed", what, workersAt, cidr, why, admits)}
	}
	addrs, err := cloud.SubnetAddresses(ctx, p.Target.VPC, workersAt)
	if err != nil {
		return unconfirmed("", err.Error()), nil
	}
	admit, err := bm.SSHAdmittedFromRange(ctx, p.Target.VPC, p.Target.SecurityGroups, addrs.CIDR)
	switch {
	case err != nil:
		return unconfirmed(addrs.CIDR, err.Error()), nil
	case admit == vpc.AdmitNo:
		return nil, help.Refusals{help.New("bm-ssh-from-worker-blocked", what, workersAt, addrs.CIDR, addrs.CIDR, what)}
	case admit == vpc.AdmitUnknown:
		return unconfirmed(addrs.CIDR, "a rule admits only part of the range, one address in it, or the members of another security group"), nil
	}
	return nil, nil
}

// costNote is the hourly price of the profile and of the image's licence line, and for a warm plan the cost per day of
// the copy period (D134). A price the catalog does not give is said to be unknown; the plan is not refused.
func costNote(ctx context.Context, bm bareMetalCloud, p plan.Plan) help.Message {
	total := bm.BareMetalProfilePrice(ctx, p.Target.Profile)
	parts := []string{"profile " + p.Target.Profile + " " + priceText(total)}
	if os, ok := guestos.FromImage(p.Target.StockImage); ok {
		if line := vpc.BareMetalLicenceLines[os.System]; line != "" {
			lp := bm.BareMetalLicencePrice(ctx, p.Target.Profile, line)
			parts = append(parts, "licence line "+line+" "+priceText(lp))
			total.USDPerHour += lp.USDPerHour
			total.Known = total.Known && lp.Known
			parts = append(parts, "together "+priceText(vpc.Price{USDPerHour: total.USDPerHour, Known: total.Known, Why: "a part of it is unknown"}))
		}
	}
	if p.Mode == plan.ModeWarm {
		day := "an unknown amount a day, since the price is unknown"
		if total.Known {
			day = usd(total.USDPerHour*24) + " a day"
		}
		parts = append(parts, "a warm move bills the server for the whole copy period, "+day+"; a cold move bills it only for the one copy")
	}
	return help.New("note-bm-cost", strings.Join(parts, "; "))
}

// describeProfile is a profile as a person chooses one: its cores, memory, drives and price.
func describeProfile(pr vpc.BareMetalProfile, price vpc.Price) string {
	drives := []string{fmt.Sprintf("%d x %d GB", max(pr.Boot.Count, 1), pr.Boot.SizeGB)}
	for _, g := range pr.Secondary {
		drives = append(drives, fmt.Sprintf("%d x %d GB", g.Count, g.SizeGB))
	}
	return fmt.Sprintf("%s (%d cores, %d GiB, drives %s, %s)", pr.Name, pr.Cores, pr.MemoryGB, strings.Join(drives, " + "), priceText(price))
}

func priceText(p vpc.Price) string {
	if !p.Known {
		return "price unknown: " + p.Reason()
	}
	return usd(p.USDPerHour) + " an hour"
}

// usd writes an amount in US dollars with at least two decimals, as the catalog gives it.
func usd(v float64) string {
	v = math.Round(v*1e5) / 1e5
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if i := strings.IndexByte(s, '.'); i < 0 || len(s)-i-1 < 2 {
		s = fmt.Sprintf("%.2f", v)
	}
	return "USD " + s
}

// canonicalReuse puts the reused server's name and id in the plan whether the request named it by name or by id, so two plans for
// one server compare equal (CheckFit). A server that is not found is left as typed: the plan check refuses it.
func canonicalReuse(ctx context.Context, bm bareMetalCloud, p *plan.Plan) error {
	ref := p.Target.ReusedServer()
	if ref == "" {
		return nil
	}
	srv, found, err := vpc.ResolveBareMetal(ctx, bm, ref)
	if err != nil {
		return help.Errorf("bm-cloud-check-failed", "read bare metal server "+ref, err)
	}
	if found {
		p.Target.BareMetal.ReuseServer, p.Target.BareMetal.ReuseServerID = srv.Name, srv.ID
	}
	return nil
}
