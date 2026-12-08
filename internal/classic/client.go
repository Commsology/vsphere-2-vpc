package classic

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Kind says which Classic service a server belongs to.
type Kind string

// The two kinds of Classic server.
const (
	VirtualServer Kind = "vsi"
	BareMetal     Kind = "bm"
)

// PowerState is a server's power state, in the words the plan shows.
type PowerState string

// The power states. PowerOther is any state that is neither running nor off, such as paused.
const (
	PowerOn    PowerState = "on"
	PowerOff   PowerState = "off"
	PowerOther PowerState = "other"
)

// Disk is one disk of a server, in Classic's device order.
type Disk struct {
	// Device is Classic's device number: "0" is the boot disk of a virtual server.
	Device string
	Name   string
	// SizeBytes is the capacity. A virtual server's GB are read as 2^30 bytes; a bare metal server's are decimal (10^9 bytes),
	// as the drive makers count them and as the operating system shows them.
	SizeBytes int64
	// Drives is the number of physical drives behind a bare metal disk: more than 1 for a hardware RAID volume. 0 is not known.
	Drives int
	// Raid is the level of a hardware RAID volume, worked out from its size and its drives ("RAID 1"), or "" when it is not
	// one or the level cannot be told.
	Raid string
	// Metadata is true for the 64 MB disk Classic adds to a virtual server to hold its configuration; VPC makes its own.
	Metadata bool
	// Swap is true for the swap disk Classic adds to a virtual server (its description says SWAP). An image capture holds no
	// data of it, so a plan that reads by image leaves it out.
	Swap bool
}

// NIC is one network card of a server.
type NIC struct {
	// Port is Classic's port number on the server.
	Port int
	MAC  string
	// IP is the card's primary address.
	IP string
	// Private is true for the card on the private network, which holds the server's private address.
	Private bool
}

// StorageKind is the kind of an attached Classic network volume.
type StorageKind string

// The kinds of attached storage the tool names.
const (
	StorageBlock StorageKind = "block"
	StorageFile  StorageKind = "file"
)

// Storage is one Classic Block or File Storage volume that the server may reach.
type Storage struct {
	Kind       StorageKind
	ID         int
	Name       string
	CapacityGB int
	// Address is the volume's address on the private network.
	Address string
}

// Server is what the Classic API says about one virtual server or bare metal server. It holds no password.
type Server struct {
	ID       int
	Kind     Kind
	Hostname string
	Domain   string
	// Datacenter is Classic's datacenter name, such as fra02.
	Datacenter string
	Cores      int
	MemoryMB   int
	// OS is Classic's description of the operating system and OSCode its reference code.
	OS     string
	OSCode string
	// PrivateIP and PublicIP are the primary addresses; PrivateVLAN and PublicVLAN the VLAN numbers.
	PrivateIP   string
	PublicIP    string
	PrivateVLAN int
	PublicVLAN  int
	// PortRedundancy is true when the server's private side has more than one network port (a bond).
	PortRedundancy bool
	// Disks are the disks the operating system sees. On a bare metal server they come from Classic's storage groups, so a
	// hardware RAID volume is one disk; when Classic lists no storage group they are the drives and LayoutKnown is false.
	Disks []Disk
	// Drives are the physical drives of a bare metal server, in Classic's order.
	Drives []Disk
	// LayoutKnown is true when Disks come from Classic's storage groups (bare metal only).
	LayoutKnown bool
	// CDDevices are the device numbers of block devices mounted as a CD, such as the rescue ISO that stays mounted after a
	// rescue. They are not disks and Disks leaves them out.
	CDDevices  []string
	NICs       []NIC
	Storage    []Storage
	PowerState PowerState
	// TransactionActive is true when a transaction of Classic's (a capture or a rescue) is working on a virtual
	// server. It is not read for a bare metal server.
	TransactionActive bool
	// RootPasswordRecorded is true when Classic lists a root or Administrator password for the server. It says only that
	// one is recorded: the describe never reads the password, and Server holds none.
	RootPasswordRecorded bool
}

// Client talks to the Classic REST API of one account.
type Client struct {
	http   *http.Client
	base   string
	host   string
	apiKey string
}

// New connects to the API in cfg. It does not contact it. The certificate is checked against the system's authorities,
// or against cfg.CAPEM when that is set.
func New(cfg Config) (*Client, error) {
	if cfg.URL == "" {
		cfg.URL = DefaultURL
	}
	if err := checkURL(cfg.URL); err != nil {
		return nil, err
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.CAPEM)) {
			return nil, help.Errorf("classic-url-invalid", "the source's caPem holds no certificate")
		}
		tc.RootCAs = pool
	}
	u, _ := url.Parse(cfg.URL)
	return &Client{
		http: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: tc},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		base:   strings.TrimRight(cfg.URL, "/"),
		host:   u.Host,
		apiKey: cfg.APIKey,
	}, nil
}

// redact removes the key from a text.
func (c *Client) redact(s string) string {
	if c.apiKey != "" {
		s = strings.ReplaceAll(s, c.apiKey, "[key]")
	}
	return s
}

// service is the Classic service and the account listing of a kind.
func (k Kind) service() string {
	if k == BareMetal {
		return "SoftLayer_Hardware_Server"
	}
	return "SoftLayer_Virtual_Guest"
}

// vsiMask and hardwareMask are the object masks of a describe. They ask for the user names that have a password recorded
// and never for a password: the tool does not read one here.
const (
	vsiMask = "mask[id,hostname,domain,fullyQualifiedDomainName,maxCpu,maxMemory,datacenter[name],powerState[keyName],activeTransaction[id]," +
		"operatingSystem[softwareLicense[softwareDescription[referenceCode,longDescription]],passwords[username]]," +
		"blockDevices[device,mountType,diskImage[name,capacity,units,description]],primaryIpAddress,primaryBackendIpAddress," +
		"networkComponents[port,macAddress,primaryIpAddress],networkVlans[vlanNumber,networkSpace]," +
		"allowedNetworkStorage[id,nasType,username,capacityGb,serviceResourceBackendIpAddress]]"
	hardwareMask = "mask[id,hostname,domain,fullyQualifiedDomainName,processorPhysicalCoreAmount,memoryCapacity,datacenter[name]," +
		"operatingSystem[softwareLicense[softwareDescription[referenceCode,longDescription]],passwords[username]]," +
		"hardDrives[capacity],storageGroups[diskSpace,units,hardDrives[id]],primaryIpAddress,primaryBackendIpAddress,networkComponents[port,macAddress,primaryIpAddress]," +
		"backendNetworkComponents[port],networkVlans[vlanNumber,networkSpace]," +
		"allowedNetworkStorage[id,nasType,username,capacityGb,serviceResourceBackendIpAddress]]"
)

type apiServer struct {
	ID                int    `json:"id"`
	Hostname          string `json:"hostname"`
	Domain            string `json:"domain"`
	MaxCPU            int    `json:"maxCpu"`
	MaxMemory         int    `json:"maxMemory"`
	PhysicalCores     int    `json:"processorPhysicalCoreAmount"`
	MemoryCapacity    int    `json:"memoryCapacity"`
	Datacenter        struct{ Name string }
	PowerState        struct{ KeyName string }
	ActiveTransaction *struct{ ID int }
	OperatingSystem   struct {
		Passwords       []struct{ Username string }
		SoftwareLicense struct {
			SoftwareDescription struct {
				ReferenceCode   string
				LongDescription string
			}
		}
	}
	BlockDevices []struct {
		Device    string
		MountType string
		DiskImage struct {
			Name        string
			Capacity    float64
			Units       string
			Description string
		}
	}
	HardDrives    []struct{ Capacity json.Number }
	StorageGroups []struct {
		DiskSpace  json.Number
		Units      string
		HardDrives []struct{ ID int }
	}
	PrimaryIPAddress        string `json:"primaryIpAddress"`
	PrimaryBackendIPAddress string `json:"primaryBackendIpAddress"`
	NetworkComponents       []struct {
		Port             int
		MacAddress       string
		PrimaryIPAddress string `json:"primaryIpAddress"`
	}
	BackendNetworkComponents []struct{ Port int }
	NetworkVlans             []struct {
		VlanNumber   int
		NetworkSpace string
	}
	AllowedNetworkStorage []struct {
		ID                              int
		NasType                         string
		Username                        string
		CapacityGb                      int
		ServiceResourceBackendIPAddress string `json:"serviceResourceBackendIpAddress"`
	}
}

// Describe reads one server by its Classic id: its place, size, disks, system, addresses, VLANs, port redundancy,
// attached storage and power state.
func (c *Client) Describe(ctx context.Context, kind Kind, id int) (Server, error) {
	mask := vsiMask
	if kind == BareMetal {
		mask = hardwareMask
	}
	var a apiServer
	path := "/" + kind.service() + "/" + strconv.Itoa(id) + "/getObject"
	if err := c.get(ctx, path, url.Values{"objectMask": {mask}}, &a); err != nil {
		return Server{}, err
	}
	s := Server{ID: a.ID, Kind: kind, Hostname: a.Hostname, Domain: a.Domain, Datacenter: a.Datacenter.Name,
		OS:        a.OperatingSystem.SoftwareLicense.SoftwareDescription.LongDescription,
		OSCode:    a.OperatingSystem.SoftwareLicense.SoftwareDescription.ReferenceCode,
		PrivateIP: a.PrimaryBackendIPAddress, PublicIP: a.PrimaryIPAddress}
	if s.ID == 0 {
		s.ID = id
	}
	for _, p := range a.OperatingSystem.Passwords {
		if u := strings.ToLower(p.Username); u == "root" || u == "administrator" {
			s.RootPasswordRecorded = true
		}
	}
	if kind == BareMetal {
		s.Cores, s.MemoryMB = a.PhysicalCores, a.MemoryCapacity*1024
		for i, d := range a.HardDrives {
			s.Drives = append(s.Drives, Disk{Device: strconv.Itoa(i), Name: "drive " + strconv.Itoa(i), SizeBytes: driveBytes(d.Capacity)})
		}
		s.Disks = s.Drives
		if len(a.StorageGroups) > 0 && len(s.Drives) > 0 {
			s.Disks, s.LayoutKnown = nil, true
			for i, g := range a.StorageGroups {
				size := decimalBytes(g.DiskSpace, g.Units)
				s.Disks = append(s.Disks, Disk{Device: strconv.Itoa(i), Name: "volume " + strconv.Itoa(i), SizeBytes: size,
					Drives: len(g.HardDrives), Raid: raidLevel(len(g.HardDrives), size, s.Drives[0].SizeBytes)})
			}
		}
		ports := map[int]bool{}
		for _, n := range a.BackendNetworkComponents {
			ports[n.Port] = true
		}
		s.PortRedundancy = len(ports) > 1
		var state string
		if err := c.get(ctx, "/SoftLayer_Hardware_Server/"+strconv.Itoa(id)+"/getServerPowerState", nil, &state); err != nil {
			return Server{}, err
		}
		s.PowerState = powerOf(state)
	} else {
		s.Cores, s.MemoryMB = a.MaxCPU, a.MaxMemory
		for _, b := range a.BlockDevices {
			if strings.EqualFold(b.MountType, "CD") {
				s.CDDevices = append(s.CDDevices, b.Device)
				continue
			}
			size := bytesOf(b.DiskImage.Capacity, b.DiskImage.Units)
			s.Disks = append(s.Disks, Disk{Device: b.Device, Name: b.DiskImage.Name, SizeBytes: size,
				Metadata: isConfigDisk(b.Device, b.DiskImage.Name, b.DiskImage.Description, size),
				Swap:     strings.Contains(strings.ToUpper(b.DiskImage.Description), "SWAP")})
		}
		sort.SliceStable(s.Disks, func(i, j int) bool { return deviceNumber(s.Disks[i].Device) < deviceNumber(s.Disks[j].Device) })
		s.PowerState = powerOf(a.PowerState.KeyName)
		s.TransactionActive = a.ActiveTransaction != nil
	}
	for _, n := range a.NetworkComponents {
		s.NICs = append(s.NICs, NIC{Port: n.Port, MAC: strings.ToLower(n.MacAddress), IP: n.PrimaryIPAddress,
			Private: n.PrimaryIPAddress != "" && n.PrimaryIPAddress == a.PrimaryBackendIPAddress})
	}
	for _, v := range a.NetworkVlans {
		switch strings.ToUpper(v.NetworkSpace) {
		case "PRIVATE":
			s.PrivateVLAN = v.VlanNumber
		case "PUBLIC":
			s.PublicVLAN = v.VlanNumber
		}
	}
	for _, st := range a.AllowedNetworkStorage {
		s.Storage = append(s.Storage, Storage{Kind: storageKind(st.NasType), ID: st.ID, Name: st.Username, CapacityGB: st.CapacityGb, Address: st.ServiceResourceBackendIPAddress})
	}
	return s, nil
}

// driveBytes is the size in bytes of a hardware drive whose capacity in GB the API sends as a string ("4000") or a number.
func driveBytes(capacity json.Number) int64 { return decimalBytes(capacity, "GB") }

// decimalBytes is a bare metal capacity in bytes. The API's GB and TB are decimal: the two "4000" drives of a lab server
// show as one disk of 4,000,225,165,312 bytes in the operating system, not 4000 x 2^30.
func decimalBytes(capacity json.Number, units string) int64 {
	n, err := capacity.Float64()
	if err != nil {
		return 0
	}
	switch strings.ToUpper(units) {
	case "MB":
		return int64(n * 1e6)
	case "TB":
		return int64(n * 1e12)
	}
	return int64(n * 1e9)
}

// raidLevel names the RAID level of a volume of the given size over drives of one size each, from the size alone, because
// Classic's API gives the size of the logical volume but not its level. RAID 6 and RAID 10 over four drives have the same
// size; it is called RAID 10. "" when the size fits no level or there is one drive.
func raidLevel(drives int, volume, drive int64) string {
	if drives < 2 || drive <= 0 {
		return ""
	}
	near := func(k int) bool {
		want := int64(k) * drive
		return k >= 1 && volume > want-want/100 && volume < want+want/100
	}
	switch {
	case near(drives):
		return "RAID 0"
	case drives == 2 && near(1):
		return "RAID 1"
	case drives >= 4 && drives%2 == 0 && near(drives/2):
		return "RAID 10"
	case drives >= 3 && near(drives-1):
		return "RAID 5"
	case drives >= 4 && near(drives-2):
		return "RAID 6"
	}
	return ""
}

// configDiskBytes is the size of the configuration disk Classic adds to a virtual server.
const configDiskBytes = 64 << 20

// isConfigDisk says whether a disk is the configuration disk. Classic gives it no device number that can be relied on (it
// was device 7 in the lab) and no fixed name, and the API answer carries no flag for it. A disk is the configuration disk when
// its name ends in "-metadata" or its description says metadata, or, failing both, when it is exactly 64 MB. The boot disk,
// device 0, is never it. Classic offers no data disk that small, so the size is the last test, not the first.
func isConfigDisk(device, name, description string, sizeBytes int64) bool {
	if device == "0" {
		return false
	}
	return strings.HasSuffix(name, "-metadata") || strings.Contains(strings.ToLower(description), "metadata") || sizeBytes == configDiskBytes
}

func deviceNumber(d string) int {
	n, err := strconv.Atoi(d)
	if err != nil {
		return 1 << 20
	}
	return n
}

func bytesOf(capacity float64, units string) int64 {
	switch strings.ToUpper(units) {
	case "MB":
		return int64(capacity) << 20
	case "TB":
		return int64(capacity) << 40
	}
	return int64(capacity) << 30
}

func powerOf(state string) PowerState {
	switch strings.ToUpper(state) {
	case "RUNNING", "ON":
		return PowerOn
	case "HALTED", "OFF":
		return PowerOff
	}
	return PowerOther
}

func storageKind(nasType string) StorageKind {
	switch strings.ToUpper(nasType) {
	case "ISCSI":
		return StorageBlock
	case "NAS":
		return StorageFile
	}
	return StorageKind(strings.ToLower(nasType))
}

// safeName is a host name or a full name: letters, digits, dots, hyphens and underscores.
var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)

// ResolveID is the Classic id a reference names. A number is the id itself and costs no call. Anything else is a host
// name or a full name (host name, a dot and domain); it is looked up in the account and must match exactly one server.
func (c *Client) ResolveID(ctx context.Context, kind Kind, ref string) (int, error) {
	ref = strings.TrimSpace(ref)
	if n, err := strconv.Atoi(ref); err == nil && n > 0 {
		return n, nil
	}
	if !safeName.MatchString(ref) {
		return 0, help.Errorf("classic-name-invalid", ref)
	}
	host, domain, hasDomain := strings.Cut(ref, ".")
	field, call := "virtualGuests", "/SoftLayer_Account/getVirtualGuests"
	if kind == BareMetal {
		field, call = "hardware", "/SoftLayer_Account/getHardware"
	}
	filter, _ := json.Marshal(map[string]any{field: map[string]any{"hostname": map[string]string{"operation": host}}})
	var found []struct {
		ID       int    `json:"id"`
		Hostname string `json:"hostname"`
		Domain   string `json:"domain"`
	}
	if err := c.get(ctx, call, url.Values{"objectFilter": {string(filter)}, "objectMask": {"mask[id,hostname,domain]"}}, &found); err != nil {
		return 0, err
	}
	var ids []int
	for _, f := range found {
		if strings.EqualFold(f.Hostname, host) && (!hasDomain || strings.EqualFold(f.Domain, domain)) {
			ids = append(ids, f.ID)
		}
	}
	switch len(ids) {
	case 0:
		return 0, help.Errorf("classic-not-found", ref)
	case 1:
		return ids[0], nil
	}
	var text []string
	for _, id := range ids {
		text = append(text, strconv.Itoa(id))
	}
	return 0, help.Errorf("classic-server-ambiguous", ref, strings.Join(text, ", "))
}

// get sends one GET to path below the API address and decodes the JSON answer into out. A 404 is classic-not-found; every
// other failure is a coded error with the key removed.
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.send(ctx, http.MethodGet, path, query, "", out)
}

// send sends one request to path below the API address, with body when it is not empty, and decodes the JSON answer into
// out. Only get and the calls of control.go use it.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, body string, out any) error {
	target := c.base + path + ".json"
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reqBody io.Reader
	if body != "" {
		reqBody = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reqBody)
	if err != nil {
		return help.Errorf("classic-request-failed", c.host, c.redact(err.Error()))
	}
	req.SetBasicAuth("apikey", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return help.Errorf("classic-request-failed", c.host, c.redact(err.Error()))
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return help.Errorf("classic-request-failed", c.host, c.redact(err.Error()))
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return help.Errorf("classic-not-found", strings.TrimPrefix(path, "/"))
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return help.Errorf("classic-access-denied", c.host, resp.StatusCode, path)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return help.Errorf("classic-request-failed", c.host, c.redact("HTTP "+strconv.Itoa(resp.StatusCode)+" for "+path+": "+errorText(answer)))
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return help.Errorf("classic-output-unreadable", path)
	}
	return nil
}

// errorText is the error message of a Classic error answer, cut short; empty when the body is anything else.
func errorText(body []byte) string {
	var e struct{ Error string }
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	if len(e.Error) > 300 {
		e.Error = e.Error[:300]
	}
	return e.Error
}
