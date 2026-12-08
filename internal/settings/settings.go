// Copied from veeam-vpc-restore@14e0e58 internal/settings/settings.go; changed: programs v2vd and v2v with V2V_ names, IC_API_KEY and GOVC_* variables for the vCenter and IBM Cloud, DefaultMaxMoves and DefaultDataDirName; the GOVC_*, VBR_*, HYPERV_* and OCPV_* variables are source groups, of which at least one must be complete; added the HYPERV_* and OCPV_* groups; removed the restore and default-page settings.

// Package settings is the one table of the environment variables that v2vd and v2v read. v2vd takes its
// defaults from here and the reference page for settings is generated from it, so the two cannot differ.
package settings

import (
	"regexp"
	"strings"
)

// Defaults v2vd applies when a variable is not set.
const (
	DefaultListen        = ":8443"
	DefaultMaxMoves      = 10
	DefaultIAMURL        = "https://iam.cloud.ibm.com"
	DefaultPrivateIAMURL = "https://private.iam.cloud.ibm.com"
	// DefaultDataDirName is the folder name inside the home directory of the user that runs v2vd. It is the
	// folder the v2v command uses too, so both find the same moves.
	DefaultDataDirName = ".v2v"
)

// The source groups: the variables that connect v2vd to one place a move reads from.
const (
	SourceVCenter = "vcenter"
	SourceVBR     = "vbr"
	SourceHyperV  = "hyperv"
	SourceOCPV    = "ocpv"
	SourceClassic = "classic"
)

// Var is one environment variable.
type Var struct {
	Name string
	// Default is shown on the reference page as written. Empty means the variable has no default.
	Default  string
	Required bool
	// Source names the source group the variable belongs to (SourceVCenter, SourceVBR, SourceHyperV, SourceOCPV or SourceClassic). A group is complete when all
	// of its required-in-group variables are set; v2vd needs at least one complete group, so none of them is Required.
	Source      string
	Secret      bool
	Description string
}

// NamePlaceholder stands, in a pattern row's name, for a source's name in upper case with hyphens as underscores.
const NamePlaceholder = "<NAME>"

var nameFamily = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_]*$`)

// Pattern gives the fixed parts of a pattern row's name, such as V2V_SRC_ and _PASSWORD for V2V_SRC_<NAME>_PASSWORD.
// ok is false for a row that names one variable.
func (v Var) Pattern() (prefix, suffix string, ok bool) {
	return strings.Cut(v.Name, NamePlaceholder)
}

// Matches says whether name is the row's variable, or one of its family for a pattern row.
func (v Var) Matches(name string) bool {
	prefix, suffix, ok := v.Pattern()
	if !ok {
		return name == v.Name
	}
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) || len(name) <= len(prefix)+len(suffix) {
		return false
	}
	return nameFamily.MatchString(name[len(prefix) : len(name)-len(suffix)])
}

// Group is the variables of one program.
type Group struct {
	Program string
	Intro   string
	Vars    []Var
}

// Groups lists every variable, by program. The source files that read them are checked against this table by a test.
var Groups = []Group{
	{
		Program: "v2vd",
		Intro:   "v2vd reads these when it starts. Change one, then restart `v2vd`.",
		Vars: []Var{
			{Name: "IC_API_KEY", Required: true, Secret: true, Description: "The IBM Cloud API key that v2vd uses. It creates and deletes the servers, workers and volumes of a move."},
			{Name: "GOVC_URL", Source: SourceVCenter, Description: "The address of the vCenter that holds the VMs to move, for example `https://vcenter.example.com`."},
			{Name: "GOVC_USERNAME", Source: SourceVCenter, Description: "The login v2vd uses on the vCenter."},
			{Name: "GOVC_PASSWORD", Source: SourceVCenter, Secret: true, Description: "The password of the vCenter login."},
			{Name: "GOVC_THUMBPRINT", Source: SourceVCenter, Description: "The SHA-256 fingerprint of the vCenter's certificate. v2vd trusts the vCenter only when its certificate matches."},
			{Name: "VBR_URL", Source: SourceVBR, Description: "The address of the Veeam Backup & Replication server whose backups v2vd moves, for example `https://vbr.example.com:9419`. Set the VBR variables to move backups; set the vCenter variables to move running VMs; set both to do either."},
			{Name: "VBR_USERNAME", Source: SourceVBR, Description: "The VBR login v2vd uses. It needs only the rights to read restore points and present them."},
			{Name: "VBR_PASSWORD", Source: SourceVBR, Secret: true, Description: "The password of the VBR login. It is read from the environment only and never shown, logged or recorded."},
			{Name: "VBR_CA_FILE", Source: SourceVBR, Description: "Path to a PEM file with the certificate of the VBR server, or the authority that signed it. Set this or `VBR_INSECURE_TLS`, not both. With neither, the system's certificate authorities are used."},
			{Name: "VBR_INSECURE_TLS", Source: SourceVBR, Default: "false", Description: "Set to `true` to accept any certificate from VBR. Use it only on a lab network. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value."},
			{Name: "HYPERV_URL", Source: SourceHyperV, Description: "The https address of the WinRM service of the Hyper-V host whose VMs v2vd moves, for example `https://hv.example.com:5986/wsman`. Only https is used. Set the Hyper-V variables to move Hyper-V VMs, as well as or instead of the others."},
			{Name: "HYPERV_USERNAME", Source: SourceHyperV, Description: "The Hyper-V host login v2vd uses over WinRM. It needs the rights to read, stop and start VMs."},
			{Name: "HYPERV_PASSWORD", Source: SourceHyperV, Secret: true, Description: "The password of the Hyper-V host login. It is read from the environment only and never shown, logged or recorded."},
			{Name: "HYPERV_SHARE", Source: SourceHyperV, Description: "The SMB path that holds the VM folders of the host, for example `\\\\hv.example.com\\VMShare`. The worker reads a VM's disks from it. A VM with a disk outside it is refused when its plan is made."},
			{Name: "HYPERV_CA_FILE", Source: SourceHyperV, Description: "Path to a PEM file with the certificate of the Hyper-V host's WinRM service, or the authority that signed it. Set this, `HYPERV_CERT_SHA256` or `HYPERV_INSECURE_TLS`, not more than one. With none, the system's certificate authorities are used."},
			{Name: "HYPERV_CERT_SHA256", Source: SourceHyperV, Description: "The SHA-256 fingerprint of the Hyper-V host's own WinRM certificate: 64 hex digits, with or without colons. Only that certificate is accepted, even when it has no Subject Alternative Name (a Windows self-signed certificate has none), and only within its validity dates. Set this, `HYPERV_CA_FILE` or `HYPERV_INSECURE_TLS`, not more than one. To get the fingerprint, run `openssl s_client -connect HOST:5986 </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256`, or on the host in PowerShell: `$c = Get-ChildItem Cert:\\\\LocalMachine\\\\My\\\\<thumbprint>; -join ([Security.Cryptography.SHA256]::Create().ComputeHash($c.RawData) | ForEach-Object { $_.ToString('X2') })`. The SHA-1 thumbprint that Windows shows is not accepted."},
			{Name: "HYPERV_INSECURE_TLS", Source: SourceHyperV, Default: "false", Description: "Set to `true` to accept any certificate from the Hyper-V host. Use it only on a lab network. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value."},
			{Name: "HYPERV_AUTH", Source: SourceHyperV, Default: "basic", Description: "How v2vd signs in to the Hyper-V host: `basic` (HTTP Basic over WinRM, and an NTLM mount of the share) or `kerberos`, for a host that allows Kerberos only. With `kerberos`, set `HYPERV_KRB_REALM` and `HYPERV_KRB_KDC`, give `HYPERV_URL` and `HYPERV_SHARE` by DNS name (an IP address is refused), and give `HYPERV_USERNAME` as the plain account name. The control VSI and the worker need TCP 88 to the domain controller, and clocks within 5 minutes of it. It is not case sensitive. v2vd does not start with any other value."},
			{Name: "HYPERV_KRB_REALM", Source: SourceHyperV, Description: "With `HYPERV_AUTH=kerberos`, the Active Directory domain of the login, for example `corp.example.com`. It is used in capitals. Required with `kerberos`; v2vd refuses it with `basic`."},
			{Name: "HYPERV_HOST_ADDR", Source: SourceHyperV, Description: "With `HYPERV_AUTH=kerberos`, the IP address of the share's host, for example `10.250.108.70`. Kerberos needs the host's name, and the VPC's resolver may not know it, so the worker adds a line for that name and this address to `/etc/hosts` for the move and takes it out when the move ends. Without it the worker must resolve the name itself, or the move stops and says so. It does not change the control VSI, which needs its own pin or resolver. v2vd refuses it with `basic`."},
			{Name: "HYPERV_KRB_KDC", Source: SourceHyperV, Description: "With `HYPERV_AUTH=kerberos`, the domain controller that issues tickets, as a host name or address with an optional port, for example `dc1.corp.example.com` or `10.0.0.5:88`. The default port is 88. Only TCP is used. Required with `kerberos`; v2vd refuses it with `basic`."},
			{Name: "HYPERV_SMB_NO_ENCRYPTION", Source: SourceHyperV, Default: "false", Description: "Set to `true` to let the worker mount the Hyper-V share without SMB encryption. By default the worker mounts it with SMB 3 encryption, so the disks are encrypted on the network; set this only for a lab host that refuses encryption, because it sends the disks unencrypted. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value."},
			{Name: "OCPV_API_URL", Source: SourceOCPV, Description: "The https address of the API server of the OpenShift cluster whose OpenShift Virtualization VMs v2vd moves, for example `https://api.sno.example.com:6443`, with no path. Set the OpenShift Virtualization variables to move these VMs, as well as or instead of the others."},
			{Name: "OCPV_TOKEN", Source: SourceOCPV, Secret: true, Description: "The token of a service account of that cluster. It needs to get and list `virtualmachines`, `virtualmachineinstances`, `datavolumes` and `persistentvolumeclaims` in the namespace of each VM to move. It is read from the environment only and never shown, logged or recorded."},
			{Name: "OCPV_CA_FILE", Source: SourceOCPV, Description: "Path to a PEM file with the certificate of the cluster's API server, or the authority that signed it. Set this or `OCPV_INSECURE_TLS`, not both. With neither, the system's certificate authorities are used."},
			{Name: "OCPV_INSECURE_TLS", Source: SourceOCPV, Default: "false", Description: "Set to `true` to accept any certificate from the cluster's API server. Use it only on a lab network. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value."},
			{Name: "CLASSIC_API_KEY", Source: SourceClassic, Secret: true, Description: "An IBM Cloud API key of a user of the Classic account whose virtual servers and bare metal servers v2vd moves. The key reads the Classic API, so the user needs the Classic permission View Hardware Details (and its virtual server equivalent) for each server to move; the later steps of a Classic move need more, limited to the servers to be moved and never including Cancel Server. It is read from the environment only and never shown, logged or recorded."},
			{Name: "CLASSIC_ALLOW_RESCUE", Source: SourceClassic, Default: "true", Description: "Set to `false` to forbid v2vd from starting a Classic server's rescue system, which a move from Classic needs to read the server's disks. With `false`, v2vd reads and plans Classic servers but never starts a rescue system. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value."},
			{Name: "CLASSIC_COS_INSTANCE", Source: SourceClassic, Description: "The GUID of an IBM Cloud Object Storage instance. A plan that reads a Windows Classic virtual server by image capture (`classic.readWay: image`) exports the image to a bucket that the move makes in this instance, in the region of the new server, and deletes the bucket when the move ends. Set it with `CLASSIC_COS_API_KEY`. It applies to the Classic account of `CLASSIC_API_KEY`, not to a named account of the sources file."},
			{Name: "CLASSIC_COS_API_KEY", Source: SourceClassic, Secret: true, Description: "An IBM Cloud API key with the Writer role on the Object Storage instance in `CLASSIC_COS_INSTANCE`, and no other access if it can be avoided. Classic uses it to write the exported image, and v2vd uses it to make and delete the move's bucket and to give the worker a short-lived token to download the disks. It is read from the environment only and never shown, logged or recorded."},
			{Name: "V2V_SOURCES_FILE", Description: "Path to the sources file, YAML, that names more vCenters, VBR servers, Hyper-V hosts and OpenShift clusters beside the ones the variables above set: for each, its name, kind, address and certificate rule, and never a login. Empty means no file: the variables above are the only sources. Terraform and `install.sh` set it to `/etc/v2vd-sources.yaml`. v2vd does not start if the file cannot be read or has a fault, and its error lists every fault by source and setting."},
			{Name: "V2V_ENV_FILE", Description: "Path to the env file that v2vd reads again at a reload (`systemctl reload v2vd`, or SIGHUP), for the source settings and logins only: the `GOVC_*`, `VBR_*`, `HYPERV_*`, `OCPV_*` and `V2V_SRC_*` variables and `V2V_SOURCES_FILE`. Every other setting in it still needs a restart, and a reload that finds one changed logs `setting-needs-restart` naming it. The unit file that Terraform and `install.sh` install sets it to `/etc/v2vd.env`; the file must be readable by the `v2vd` group (mode 0640, owner root). Empty means a reload reads only the sources file."},
			{Name: "V2V_SRC_" + NamePlaceholder + "_USERNAME", Description: "The login v2vd uses on the source of the sources file named <NAME>: the source's name in upper case, with hyphens as underscores, so `london-vc` reads `V2V_SRC_LONDON_VC_USERNAME`. For a vCenter, VBR or Hyper-V source."},
			{Name: "V2V_SRC_" + NamePlaceholder + "_PASSWORD", Secret: true, Description: "The password of that login. It is read from the environment only and never shown, logged or recorded."},
			{Name: "V2V_SRC_" + NamePlaceholder + "_TOKEN", Secret: true, Description: "The service account token v2vd uses on an OpenShift source of the sources file named <NAME>, or the IBM Cloud API key it uses on a Classic source. It is read from the environment only and never shown, logged or recorded."},
			{Name: "V2V_ACCESS_GROUP_ID", Required: true, Description: "The id of the IBM Cloud access group whose members may use v2vd. Without it v2vd would be open to the whole account, so it does not start."},
			{Name: "V2V_LISTEN", Default: DefaultListen, Description: "The address and port v2vd listens on, as `host:port`. An empty host means every address."},
			{Name: "V2V_DATA_DIR", Default: "`" + DefaultDataDirName + "` in the home directory of the user that runs v2vd", Description: "The folder where v2vd keeps the move records and its self-signed certificate. The v2v command reads the same variable for its `--data-dir` when the option is not given. sudo drops the environment, so give `--data-dir` explicitly when you run `sudo -u v2vd v2v --local`."},
			{Name: "V2V_TLS_CERT", Description: "Path to the PEM certificate v2vd serves. Set it together with `V2V_TLS_KEY`. When neither is set, v2vd makes a self-signed certificate once and prints its fingerprint."},
			{Name: "V2V_TLS_KEY", Description: "Path to the PEM private key of `V2V_TLS_CERT`."},
			{Name: "V2V_IAM_URL", Default: "`" + DefaultIAMURL + "`, or `" + DefaultPrivateIAMURL + "` when `V2V_PRIVATE_ENDPOINTS` is `true`", Description: "The IBM Cloud IAM address that v2vd uses to check logins."},
			{Name: "V2V_PRIVATE_ENDPOINTS", Default: "false", Description: "Set to `true` to send IAM and VPC API calls to their private addresses, for a server in a subnet with no internet. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value."},
			{Name: "V2V_WORKER_IMAGE", Description: "The name of a prebuilt worker image, which holds every package a worker needs and the virtio-win ISO. A plan made without `--worker-image` uses it, and its worker then needs no internet access. Empty means the newest stock Ubuntu 24.04 image, whose worker installs packages at start."},
			{Name: "V2V_WORKER_SUBNET", Description: "The name of a subnet that every worker is placed in, instead of the subnet of the server being moved. It must be in the VPC and zone of the plan. A worker always takes an address that no saved plan, unfinished batch entry or running move names, whichever subnet it is in; a subnet of its own also keeps workers out of the address pool of the subnets the moved servers keep their addresses in. Empty puts the worker in the target subnet."},
			{Name: "V2V_BM_PACKAGE_MIRRORS", Description: "The host names of package mirrors that the bare metal check may use beside the guest distribution's own (Ubuntu: archive.ubuntu.com, security.ubuntu.com, ports.ubuntu.com and any subdomain of archive.ubuntu.com; Debian: deb.debian.org, security.debian.org), comma separated, for example `mirror.corp.example,*.cache.example`; a name that starts with `*.` matches its subdomains. Before a bare metal move, the worker reads the guest's package sources to learn whether the network card driver can be installed, and the sources are the guest's own, so it contacts only these hosts, over http or https. It never contacts an address that is link-local, loopback, or in IBM Cloud's metadata and service ranges (161.26.0.0/16 and 166.8.0.0/14), nor a name that resolves into one, even when it is listed here. Empty means the distribution's mirrors only."},
			{Name: "V2V_REUSE_ALLOW_UNOWNED", Default: "false", Description: "The one setting that lets a plan wipe a bare metal server this tool did not make. A plan that reuses a server (`--bm-reuse-server`) whose name does not start with `v2v-`, or that is not in the plan's resource group, is refused with bm-reuse-not-ours unless this is `true` and the plan also has `confirmWipe`. A plan author alone cannot allow it. Default off; any other value is off."},
			{Name: "V2V_DEFAULT_TAGS", Description: "Tags the web page's plan form fills in when its Tags field is blank, comma separated, for example `project:vsphere-2-vpc`. Each move puts its tags on every resource it makes. Empty means none: a blank field then makes untagged resources."},
			{Name: "V2V_MAX_MOVES", Default: "10", Description: "How many moves v2vd runs at once. A whole number of 1 or more. A further move is refused with move-limit-reached; it is not queued. Veeam moves have a lower limit of their own: v2vd runs two at once for one VBR server, and a third is refused."},
		},
	},
	{
		Program: "v2v",
		Intro:   "The command line reads these on every run. With `--local` it runs the move itself and needs the IBM Cloud settings and the vCenter or VBR settings; otherwise it signs in to v2vd and holds no vCenter credentials.",
		Vars: []Var{
			{Name: "V2V_URL", Description: "The address of v2vd, for example `https://10.0.0.5:8443`. Not used with `--local`."},
			{Name: "V2V_TOKEN", Secret: true, Description: "An IBM Cloud IAM access token. Set this or `IC_API_KEY`."},
			{Name: "IC_API_KEY", Secret: true, Description: "Your own IBM Cloud API key. In client mode v2v exchanges it for a token when `V2V_TOKEN` is not set. With `--local` it is the key that creates the resources."},
			{Name: "V2V_IAM_URL", Default: "IBM Cloud's public IAM address", Description: "The IAM address that v2v uses to exchange `IC_API_KEY`."},
			{Name: "V2V_CA_FILE", Description: "Path to a PEM file with the certificate that v2vd serves, or the authority that signed it. Set this or `V2V_TLS_FINGERPRINT`, not both."},
			{Name: "V2V_TLS_FINGERPRINT", Description: "The SHA-256 fingerprint of v2vd's certificate, 64 hex digits with or without colons. v2vd prints it at start. Set this or `V2V_CA_FILE`, not both."},
			{Name: "V2V_DATA_DIR", Default: "`" + DefaultDataDirName + "` in the home directory of the user that runs v2v", Description: "With `--local`, the folder where v2v keeps the move records, used when `--data-dir` is not given. Set it to the folder v2vd uses, `/var/lib/v2vd` on the control VSI, to reach v2vd's moves."},
			{Name: "V2V_WORKER_IMAGE", Description: "The name of a prebuilt worker image, which holds every package a worker needs and the virtio-win ISO. A plan made without `--worker-image` uses it, and its worker then needs no internet access. Empty means the newest stock Ubuntu 24.04 image, whose worker installs packages at start."},
			{Name: "V2V_WORKER_SUBNET", Description: "With `--local`, the name of a subnet that every worker is placed in, instead of the subnet of the server being moved. It must be in the VPC and zone of the plan. Empty puts the worker in the target subnet."},
			{Name: "V2V_BM_PACKAGE_MIRRORS", Description: "With `--local`, the host names of package mirrors that the bare metal check may use beside the guest distribution's own. Same rule as for v2vd."},
			{Name: "V2V_REUSE_ALLOW_UNOWNED", Default: "false", Description: "With `--local`, the same setting as for v2vd: `true` lets a plan's `confirmWipe` take effect for a bare metal server this tool did not make. Default off."},
			{Name: "GOVC_URL", Source: SourceVCenter, Description: "With `--local`, the address of the vCenter."},
			{Name: "GOVC_USERNAME", Source: SourceVCenter, Description: "With `--local`, the vCenter login."},
			{Name: "GOVC_PASSWORD", Source: SourceVCenter, Secret: true, Description: "With `--local`, the password of the vCenter login."},
			{Name: "GOVC_THUMBPRINT", Source: SourceVCenter, Description: "With `--local`, the SHA-256 fingerprint of the vCenter's certificate."},
			{Name: "VBR_URL", Source: SourceVBR, Description: "With `--local`, the address of the VBR server."},
			{Name: "VBR_USERNAME", Source: SourceVBR, Description: "With `--local`, the VBR login."},
			{Name: "VBR_PASSWORD", Source: SourceVBR, Secret: true, Description: "With `--local`, the password of the VBR login."},
			{Name: "VBR_CA_FILE", Source: SourceVBR, Description: "With `--local`, the PEM file with the certificate of the VBR server. Not with `VBR_INSECURE_TLS`."},
			{Name: "VBR_INSECURE_TLS", Source: SourceVBR, Default: "false", Description: "With `--local`, `true` accepts any certificate from VBR. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value."},
			{Name: "HYPERV_URL", Source: SourceHyperV, Description: "With `--local`, the https address of the Hyper-V host's WinRM service."},
			{Name: "HYPERV_USERNAME", Source: SourceHyperV, Description: "With `--local`, the Hyper-V host login."},
			{Name: "HYPERV_PASSWORD", Source: SourceHyperV, Secret: true, Description: "With `--local`, the password of the Hyper-V host login."},
			{Name: "HYPERV_SHARE", Source: SourceHyperV, Description: "With `--local`, the SMB path that holds the host's VM folders."},
			{Name: "HYPERV_CA_FILE", Source: SourceHyperV, Description: "With `--local`, the PEM file with the certificate of the Hyper-V host's WinRM service. Not with `HYPERV_CERT_SHA256` or `HYPERV_INSECURE_TLS`."},
			{Name: "HYPERV_CERT_SHA256", Source: SourceHyperV, Description: "With `--local`, the SHA-256 fingerprint of the Hyper-V host's own WinRM certificate (64 hex digits, colons allowed). Only that certificate is accepted, even without a Subject Alternative Name. Not with `HYPERV_CA_FILE` or `HYPERV_INSECURE_TLS`. The SHA-1 thumbprint that Windows shows is not accepted."},
			{Name: "HYPERV_INSECURE_TLS", Source: SourceHyperV, Default: "false", Description: "With `--local`, `true` accepts any certificate from the Hyper-V host. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value."},
			{Name: "HYPERV_AUTH", Source: SourceHyperV, Default: "basic", Description: "With `--local`, `basic` or `kerberos`: how v2v signs in to the Hyper-V host. `kerberos` needs `HYPERV_KRB_REALM` and `HYPERV_KRB_KDC`, host names (not IP addresses) in `HYPERV_URL` and `HYPERV_SHARE`, and a plain account name in `HYPERV_USERNAME`. v2v refuses any other value."},
			{Name: "HYPERV_KRB_REALM", Source: SourceHyperV, Description: "With `--local` and `HYPERV_AUTH=kerberos`, the Active Directory domain of the login, for example `corp.example.com`."},
			{Name: "HYPERV_HOST_ADDR", Source: SourceHyperV, Description: "With `--local` and `HYPERV_AUTH=kerberos`, the IP address of the share's host. The worker pins the host name to it for the move. Without it the worker must resolve the name itself."},
			{Name: "HYPERV_KRB_KDC", Source: SourceHyperV, Description: "With `--local` and `HYPERV_AUTH=kerberos`, the domain controller as a host name or address with an optional port (default 88). Only TCP is used."},
			{Name: "HYPERV_SMB_NO_ENCRYPTION", Source: SourceHyperV, Default: "false", Description: "With `--local`, `true` lets the worker mount the Hyper-V share without SMB encryption. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value."},
			{Name: "OCPV_API_URL", Source: SourceOCPV, Description: "With `--local`, the https address of the OpenShift cluster's API server."},
			{Name: "OCPV_TOKEN", Source: SourceOCPV, Secret: true, Description: "With `--local`, the token of the cluster's service account."},
			{Name: "OCPV_CA_FILE", Source: SourceOCPV, Description: "With `--local`, the PEM file with the certificate of the cluster's API server. Not with `OCPV_INSECURE_TLS`."},
			{Name: "CLASSIC_API_KEY", Source: SourceClassic, Secret: true, Description: "With `--local`, the IBM Cloud API key of a Classic user."},
			{Name: "CLASSIC_ALLOW_RESCUE", Source: SourceClassic, Default: "true", Description: "With `--local`, `false` forbids v2v from starting a Classic server's rescue system. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work."},
			{Name: "CLASSIC_COS_INSTANCE", Source: SourceClassic, Description: "With `--local`, the GUID of the Object Storage instance that a plan with `classic.readWay: image` exports the image to."},
			{Name: "CLASSIC_COS_API_KEY", Source: SourceClassic, Secret: true, Description: "With `--local`, the IBM Cloud API key with the Writer role on that instance."},
			{Name: "V2V_SOURCES_FILE", Description: "With `--local`, the path of the sources file that `v2v sources list` reads, as v2vd does."},
			{Name: "OCPV_INSECURE_TLS", Source: SourceOCPV, Default: "false", Description: "With `--local`, `true` accepts any certificate from the cluster's API server. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value."},
		},
	},
}
