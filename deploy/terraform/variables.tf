# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/variables.tf; changed: v2vd names; name_prefix v2v; source settings (vcenter_*, vbr_ca_pem, optional vbr_url); v2v_binary_path, extra_private_pins and transit_gateway_name

variable "region" {
  description = "Region of the existing VPC, for example eu-de."
  type        = string
  validation {
    condition     = can(regex("^[a-z]{2}-[a-z0-9]+$", var.region))
    error_message = "region must look like eu-de or us-south."
  }
}

variable "resource_group_name" {
  description = "Existing resource group that owns the VPC. Everything the module makes goes in it."
  type        = string
}

variable "vpc_name" {
  description = "Existing VPC."
  type        = string
}

variable "subnet_name" {
  description = "Existing subnet for the control VSI. It decides the zone. With private_only = true it may have no public gateway."
  type        = string
}

variable "build_subnet_name" {
  description = "Existing subnet, in the same zone, for the short-lived VSI that builds the worker image. The build installs packages and downloads the virtio-win ISO and the cryptsetup release, so this subnet needs a route to the internet (a public gateway), or a package mirror and virtio_win_url and cryptsetup_url mirrors. Empty uses subnet_name."
  type        = string
  default     = ""
}

variable "worker_subnet_name" {
  description = "Existing subnet, in the same VPC and zone as the subnets that moved servers go to, that every move's temporary worker is placed in (V2V_WORKER_SUBNET). A worker always takes an address that no saved plan, unfinished batch entry or running move names; a subnet of its own also keeps workers out of the address pool of the subnets that moved servers keep their addresses in. Empty places each worker in the subnet of the server being moved."
  type        = string
  default     = ""
}

variable "private_only" {
  description = "Set true when subnet_name has no public gateway. The control VSI then reaches IBM Cloud only on private addresses: pins the Object Storage direct endpoint and the VPC API to their private service addresses on the control VSI (it looks them up itself, from their canonical service names), and v2vd calls the private IAM and VPC API addresses. Workers from the module's image get user data with no package step."
  type        = bool
  default     = false
}

variable "ssh_key_name" {
  description = "Existing SSH key (public half) that lets you sign in to the control VSI to give it the credentials."
  type        = string
}

variable "allowed_cidrs" {
  description = "Address ranges that may reach the control VSI on SSH (22) and the web page and API (8443), for example your VPN's range."
  type        = list(string)
  validation {
    condition     = length(var.allowed_cidrs) > 0 && alltrue([for c in var.allowed_cidrs : can(cidrhost(c, 0)) && c != "0.0.0.0/0"])
    error_message = "allowed_cidrs needs at least one valid CIDR, and must not be 0.0.0.0/0."
  }
}

variable "access_group_id" {
  description = "ID of the IBM Cloud access group whose members may use v2vd (V2V_ACCESS_GROUP_ID), for example AccessGroupId-.... Not a secret. Set exactly one of access_group_id and access_group_name."
  type        = string
  default     = ""
}

variable "access_group_name" {
  description = "Name of the IBM Cloud access group whose members may use v2vd. The module looks up its ID. Set exactly one of access_group_id and access_group_name."
  type        = string
  default     = ""
}

variable "vcenter_url" {
  description = "vCenter address, for example https://vcenter.example.com/sdk, to move running vSphere VMs. The login is not set here; see v2v-set-credentials vcenter. Set this, vbr_url or both."
  type        = string
  default     = ""
  validation {
    condition     = var.vcenter_url == "" || can(regex("^https://", var.vcenter_url))
    error_message = "vcenter_url must start with https://."
  }
}

variable "vcenter_thumbprint" {
  description = "SHA-256 fingerprint of the vCenter's certificate. Required when vcenter_url is set. v2vd trusts the vCenter only when its certificate matches."
  type        = string
  default     = ""
}

variable "vcenter_ip" {
  description = "IPv4 address of the vCenter, pinned in /etc/hosts of the control VSI to the host name in vcenter_url. Use it when the VPC's resolver cannot resolve that name."
  type        = string
  default     = ""
  validation {
    condition     = var.vcenter_ip == "" || can(regex("^([0-9]{1,3}\\.){3}[0-9]{1,3}$", var.vcenter_ip))
    error_message = "vcenter_ip must be an IPv4 address such as 10.20.30.40."
  }
}

variable "vbr_url" {
  description = "VBR REST address, for example https://10.250.0.180:9419, to move Veeam backups. The login is not set here; see v2v-set-credentials vbr. Set this, vcenter_url or both."
  type        = string
  default     = ""
  validation {
    condition     = var.vbr_url == "" || can(regex("^https://", var.vbr_url))
    error_message = "vbr_url must start with https://."
  }
}

variable "vbr_ca_pem" {
  description = "The public certificate (PEM) of the VBR server or the authority that signed it. It is written to /etc/v2vd-vbr-ca.pem and named in VBR_CA_FILE. Not a secret. Do not set it together with vbr_insecure_tls."
  type        = string
  default     = ""
}

variable "vbr_insecure_tls" {
  description = "Accept VBR's self-signed certificate. Leave false when VBR has a certificate the control VSI trusts."
  type        = bool
  default     = false
}

variable "hyperv_url" {
  description = "WinRM address of a Hyper-V host, for example https://hv.example.com:5986/wsman, to move Hyper-V VMs. Set it with hyperv_share. The login is not set here; see v2v-set-credentials hyperv."
  type        = string
  default     = ""
  validation {
    condition     = var.hyperv_url == "" || can(regex("^https://", var.hyperv_url))
    error_message = "hyperv_url must start with https://."
  }
}

variable "hyperv_share" {
  description = "The SMB path that holds the Hyper-V host's VM folders, for example \\\\hv.example.com\\VMShare (HYPERV_SHARE). Required with hyperv_url."
  type        = string
  default     = ""
}

variable "hyperv_ca_pem" {
  description = "The public certificate (PEM) of the Hyper-V host's WinRM service or the authority that signed it. It is written to /etc/v2vd-hyperv-ca.pem and named in HYPERV_CA_FILE. Not a secret. Do not set it together with hyperv_insecure_tls."
  type        = string
  default     = ""
}

variable "hyperv_insecure_tls" {
  description = "Accept any certificate from the Hyper-V host (HYPERV_INSECURE_TLS=true). Use only on a lab network."
  type        = bool
  default     = false
}

variable "hyperv_smb_no_encryption" {
  description = "Let the worker mount the Hyper-V share without SMB 3 encryption (HYPERV_SMB_NO_ENCRYPTION=true). Only for a lab host that refuses it; the disks then travel unencrypted."
  type        = bool
  default     = false
}

variable "ocpv_api_url" {
  description = "API address of an OpenShift cluster, for example https://api.sno.example.com:6443 with no path, to move OpenShift Virtualization VMs (OCPV_API_URL). The service account token is not set here; see v2v-set-credentials ocpv."
  type        = string
  default     = ""
  validation {
    condition     = var.ocpv_api_url == "" || can(regex("^https://", var.ocpv_api_url))
    error_message = "ocpv_api_url must start with https://."
  }
}

variable "ocpv_ca_pem" {
  description = "The public certificate (PEM) of the cluster's API server or the authority that signed it. It is written to /etc/v2vd-ocpv-ca.pem and named in OCPV_CA_FILE. Not a secret. Do not set it together with ocpv_insecure_tls."
  type        = string
  default     = ""
}

variable "ocpv_insecure_tls" {
  description = "Accept any certificate from the cluster's API server (OCPV_INSECURE_TLS=true). Use only on a lab network."
  type        = bool
  default     = false
}

variable "classic_source" {
  description = "Move servers from a Classic account (writes CLASSIC_ALLOW_RESCUE; v2vd then needs the account's API key). The key is not set here; see v2v-set-credentials classic."
  type        = bool
  default     = false
}

variable "classic_allow_rescue" {
  description = "Let v2vd start a Classic server's rescue system, which a move from Classic needs to read the server's disks (CLASSIC_ALLOW_RESCUE). false makes v2vd plan Classic servers but refuse to move them. Used only when classic_source is true."
  type        = bool
  default     = true
}

variable "sources" {
  description = <<-EOT
    More than one place to move servers from. Each entry is one source: name (1 to 63 characters: lower-case letters, digits and hyphens, starting with a letter or digit), kind (vcenter, vbr, hyperv, ocpv or classic), url (https, no login in it; a classic source may leave it out and use the public Classic API address), and the settings of its kind: thumbprint (required for vcenter), ip (vcenter only: pins the host name in url on the control VSI), ca_pem or insecure_tls (not both), share (required for hyperv), smb_no_encryption (hyperv), allow_rescue (classic; true unless set to false), and default (the source a plan that names none goes to; at most one per kind). The module writes them to the sources file /etc/v2vd-sources.yaml on the control VSI's data volume and names it in V2V_SOURCES_FILE. The logins are not set here: after apply run the v2v-set-credentials commands in the sources_credentials_commands output. The vcenter_*, vbr_*, hyperv_* and ocpv_* variables stay and still work: each is a source named vcenter, vbr, hyperv or ocpv, classic_source is a source named classic, and those five names are reserved. Changing this variable replaces the control VSI, as changing vcenter_url does.
  EOT
  type = list(object({
    name              = string
    kind              = string
    url               = optional(string, "")
    thumbprint        = optional(string, "")
    ip                = optional(string, "")
    ca_pem            = optional(string, "")
    insecure_tls      = optional(bool, false)
    share             = optional(string, "")
    smb_no_encryption = optional(bool, false)
    allow_rescue      = optional(bool, true)
    default           = optional(bool, false)
  }))
  default = []

  validation {
    condition     = alltrue([for s in var.sources : contains(["vcenter", "vbr", "hyperv", "ocpv", "classic"], s.kind)])
    error_message = "Every source's kind must be vcenter, vbr, hyperv, ocpv or classic."
  }
  validation {
    condition     = alltrue([for s in var.sources : can(regex("^[a-z0-9][a-z0-9-]{0,62}$", s.name))])
    error_message = "A source's name must be 1 to 63 characters: lower-case letters, digits and hyphens, starting with a letter or digit."
  }
  validation {
    condition     = length(distinct([for s in var.sources : s.name])) == length(var.sources)
    error_message = "Each source's name must be used once: names are unique across all kinds."
  }
  validation {
    condition     = alltrue([for s in var.sources : !contains(["vcenter", "vbr", "hyperv", "ocpv", "classic"], s.name)])
    error_message = "A source cannot be named vcenter, vbr, hyperv, ocpv or classic: those names belong to the sources of the vcenter_*, vbr_*, hyperv_*, ocpv_* and classic_source variables."
  }
  validation {
    condition     = alltrue([for s in var.sources : can(regex("^https://", s.url)) || (s.kind == "classic" && s.url == "")])
    error_message = "Every source's url must start with https://. Only a classic source may leave it out."
  }
  validation {
    condition     = alltrue([for s in var.sources : !can(regex("^https://[^/]*@", s.url))])
    error_message = "A source's url must not carry a login (user:password@). The login is set with v2v-set-credentials."
  }
  validation {
    condition     = alltrue([for s in var.sources : s.kind != "vcenter" || s.thumbprint != ""])
    error_message = "A vcenter source needs its thumbprint, the SHA-256 fingerprint of the vCenter's certificate. v2vd trusts the vCenter only when its certificate matches."
  }
  validation {
    condition     = alltrue([for s in var.sources : !(s.ca_pem != "" && s.insecure_tls)])
    error_message = "Set ca_pem or insecure_tls in a source, not both: a pinned certificate and no certificate check contradict each other."
  }
  validation {
    condition     = alltrue([for s in var.sources : s.kind != "hyperv" || s.share != ""])
    error_message = "A hyperv source needs its share, the SMB path that holds the host's VM folders. The worker reads the VM's disks from it."
  }
  validation {
    condition     = alltrue([for k in ["vcenter", "vbr", "hyperv", "ocpv", "classic"] : length([for s in var.sources : s if s.kind == k && s.default]) <= 1])
    error_message = "At most one source of each kind may have default = true."
  }
  validation {
    condition     = alltrue([for s in var.sources : s.ip == "" || (s.kind == "vcenter" && can(regex("^([0-9]{1,3}\\.){3}[0-9]{1,3}$", s.ip)))])
    error_message = "ip is for a vcenter source only, and must be an IPv4 address such as 10.20.30.40."
  }
}

variable "cos_instance_name" {
  description = "Existing Cloud Object Storage instance. The module makes one bucket in it to carry v2vd to the control VSI. The module does not make an instance itself, because a deleted instance stays in IBM's reclamation for 7 days."
  type        = string
}

variable "cos_endpoint_type" {
  description = "How the control VSI reaches the bucket. direct is the VPC's own route to Object Storage and needs no internet. If the VPC already has an endpoint gateway for the direct endpoint that the control VSI may not use (IBM Cloud Kubernetes Service makes one), the VPC's resolver sends the name to it and the connection times out: set private_only = true, which pins the name to the service address. public needs a public gateway on the subnet. private_only = true always uses direct."
  type        = string
  default     = "direct"
  validation {
    condition     = contains(["direct", "public"], var.cos_endpoint_type)
    error_message = "cos_endpoint_type must be direct or public."
  }
}

variable "v2vd_binary_path" {
  description = "Path to v2vd as `make v2vd` writes it (bin/v2vd-linux-amd64 in the repository root). It must be a Linux x86-64 file; the module refuses any other."
  type        = string
  validation {
    condition     = fileexists(var.v2vd_binary_path)
    error_message = "v2vd_binary_path does not point at a file. Build v2vd first (see the README)."
  }
}

variable "name_prefix" {
  description = "Start of the name of everything the module makes."
  type        = string
  default     = "v2v"
  validation {
    condition     = can(regex("^[a-z]([a-z0-9-]{0,18}[a-z0-9])?$", var.name_prefix))
    error_message = "name_prefix must be 1 to 20 characters: lower-case letters, digits and hyphens, starting with a letter."
  }
}

variable "stock_image_name" {
  description = "Stock Ubuntu image for the control VSI and the image build. Empty picks the newest ibm-ubuntu-24-04 minimal amd64 image."
  type        = string
  default     = ""
}

variable "control_profile" {
  description = "Profile of the control VSI. It copies no data, so a small one is enough."
  type        = string
  default     = "bx2-2x8"
}

variable "build_profile" {
  description = "Profile of the short-lived VSI that the worker image is made from."
  type        = string
  default     = "bx2-2x8"
}

variable "v2v_binary_path" {
  description = "Path to the v2v command line for the control VSI, as `make v2v-linux` writes it (bin/v2v-linux-amd64). Optional: empty installs only v2vd. It must be a Linux x86-64 file."
  type        = string
  default     = ""
}

variable "extra_private_pins" {
  description = "With private_only, more names to pin on the control VSI, as name = canonical name or IPv4 address. Use it when a name the control VSI needs is answered by an endpoint gateway of another project, for example private IAM or tagging."
  type        = map(string)
  default     = {}
}

variable "create_tagging_endpoint" {
  description = "With private_only, make a virtual private endpoint gateway for Global Tagging in the VPC, so the private tagging name resolves and moves can tag what they make. Set false when the VPC already has one (a VPC holds one per target); its security group must then admit tcp 443 from the control VSI's group."
  type        = bool
  default     = true
}

variable "transit_gateway_name" {
  description = "Existing Transit Gateway. When set, the module connects the VPC to it with a connection named <name_prefix>-vpc. Empty makes no connection."
  type        = string
  default     = ""
}

variable "build_boot_gb" {
  description = "Boot volume of the build VSI, and so the smallest boot volume of a worker."
  type        = number
  default     = 30
}

variable "data_volume_gb" {
  description = "Data volume of the control VSI. It holds the restore records, ledgers, logs and the certificate."
  type        = number
  default     = 50
}

variable "virtio_win_url" {
  description = "Where the build VSI downloads the virtio-win ISO. The ISO's SHA-256 is checked, so a mirror inside your network works for a VPC with no internet."
  type        = string
  default     = "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso"
}

variable "cryptsetup_url" {
  description = "Where the build VSI downloads the cryptsetup release it builds, because Ubuntu 24.04's own cryptsetup cannot open a BitLocker volume whose protection is suspended. The release's SHA-256 is checked, so a mirror inside your network works for a VPC with no internet."
  type        = string
  default     = "https://cdn.kernel.org/pub/linux/utils/cryptsetup/v2.8/cryptsetup-2.8.9.tar.xz"
}

variable "build_timeout_minutes" {
  description = "How long apply waits for the build VSI to finish and power off."
  type        = number
  default     = 40
}

variable "tags" {
  description = "Tags for everything that takes them. v2vd also gets them as V2V_DEFAULT_TAGS, so the web page's plan form starts with them."
  type        = list(string)
  default     = []
}
