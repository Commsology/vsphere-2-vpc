# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/main.tf; changed: v2vd names; two programs (v2v optional); the unit from deploy/v2vd.service; the image build file from deploy/worker-image; vCenter pins; source preconditions; an optional Transit Gateway connection.

data "ibm_resource_group" "rg" {
  name = var.resource_group_name
}

data "ibm_is_vpc" "vpc" {
  name = var.vpc_name
}

# Subnet names are unique per region, not per VPC, so a typo can find a subnet in another VPC.
# The precondition on the control VSI checks that the subnet is in the VPC that was named.
data "ibm_is_subnet" "subnet" {
  name = var.subnet_name
}

data "ibm_is_subnet" "build" {
  name = var.build_subnet_name != "" ? var.build_subnet_name : var.subnet_name
}

# Exactly one of access_group_id and access_group_name is set; the name is looked up here.
data "ibm_iam_access_group" "group" {
  count             = var.access_group_name != "" ? 1 : 0
  access_group_name = var.access_group_name
}

data "ibm_is_ssh_key" "key" {
  name = var.ssh_key_name
}

data "ibm_tg_gateway" "gateway" {
  count = var.transit_gateway_name != "" ? 1 : 0
  name  = var.transit_gateway_name
}

data "ibm_resource_instance" "cos" {
  name              = var.cos_instance_name
  service           = "cloud-object-storage"
  resource_group_id = data.ibm_resource_group.rg.id
}

data "ibm_is_images" "stock" {
  visibility = "public"
  status     = "available"
}

locals {
  access_group_id = var.access_group_name != "" ? data.ibm_iam_access_group.group[0].groups[0].id : var.access_group_id

  zone   = data.ibm_is_subnet.subnet.zone
  region = var.region

  # The newest IBM-provided Ubuntu 24.04 minimal image, unless one is named.
  stock_candidates = [
    for i in data.ibm_is_images.stock.images : i
    if var.stock_image_name != "" ? i.name == var.stock_image_name : (
      startswith(i.name, "ibm-ubuntu-24-04-") && strcontains(i.name, "-minimal-amd64-")
    )
  ]
  stock_image_name = var.stock_image_name != "" ? var.stock_image_name : (
    length(local.stock_candidates) > 0 ? reverse(sort([for i in local.stock_candidates : i.name]))[0] : ""
  )
  stock_image_id = length(local.stock_candidates) > 0 ? [for i in local.stock_candidates : i.id if i.name == local.stock_image_name][0] : ""

  v2vd_sha256 = filesha256(var.v2vd_binary_path)

  # v2vd and v2v run on the control VSI, which is Linux on x86-64. In the ELF header, bytes 0-5 are the magic
  # "\x7fELF" then class 2 (64-bit) and data 1 (little-endian), and bytes 18-19 are the machine (0x3e is x86-64),
  # followed by the version byte 01. Base64 of those bytes is "f0VMRgIB" at characters 0-7 and "PgAB" at 24-27.
  v2vd_b64_head       = substr(filebase64(var.v2vd_binary_path), 0, 28)
  v2vd_is_linux_amd64 = length(local.v2vd_b64_head) == 28 && substr(local.v2vd_b64_head, 0, 8) == "f0VMRgIB" && substr(local.v2vd_b64_head, 24, 4) == "PgAB"
  v2vd_key            = "v2vd-${substr(local.v2vd_sha256, 0, 12)}"

  has_v2v      = var.v2v_binary_path != ""
  v2v_sha256   = local.has_v2v ? filesha256(var.v2v_binary_path) : ""
  v2v_b64_head = local.has_v2v ? substr(filebase64(var.v2v_binary_path), 0, 28) : ""
  v2v_is_linux = !local.has_v2v || (length(local.v2v_b64_head) == 28 && substr(local.v2v_b64_head, 0, 8) == "f0VMRgIB" && substr(local.v2v_b64_head, 24, 4) == "PgAB")
  v2v_key      = local.has_v2v ? "v2v-${substr(local.v2v_sha256, 0, 12)}" : ""

  # Bucket names are global, and Object Storage keeps a deleted bucket's name for a while, so the name carries a
  # random suffix made once per install (kept in state), so a reinstall straight after a destroy gets a new name.
  bucket = "${var.name_prefix}-install-${substr(replace(terraform_data.bucket_suffix.output, "-", ""), 0, 8)}"

  worker_image_name = "${var.name_prefix}-worker-image"

  cos_endpoint_direct = "s3.direct.${var.region}.cloud-object-storage.appdomain.cloud"
  vpc_api_private     = "${var.region}.private.iaas.cloud.ibm.com"

  # With private_only, these names are pinned in /etc/hosts of the control VSI to the address of their canonical
  # service name. The VPC's resolver answers the names themselves with an endpoint gateway made by someone else
  # (IBM Cloud Kubernetes Service does), whose security group the control VSI cannot use, but it answers the
  # canonical names with the private service address. The control VSI looks them up itself, at every start.
  private_pins = var.private_only ? merge({
    (local.cos_endpoint_direct) = "s3ep.direct.${var.region}.gslb.cloud-object-storage.appdomain.cloud"
    (local.vpc_api_private)     = "iaas.${var.region}.proxy.serviceendpoint.cloud.ibm.com"
  }, var.extra_private_pins) : {}

  # The vCenter's name is pinned to vcenter_ip as it is (v2v-pin-hosts takes an IPv4 address without a lookup).
  vcenter_host = var.vcenter_url != "" ? regex("^https://([^/:]+)", var.vcenter_url)[0] : ""
  vcenter_pins = var.vcenter_url != "" && var.vcenter_ip != "" ? { (local.vcenter_host) = var.vcenter_ip } : {}

  # Each vCenter source with an ip pins the host name of its url to that address, as vcenter_ip does for vcenter_url.
  # One host name has one address on one machine, so the same host with two addresses is refused (precondition below).
  source_pairs = [
    for s in var.sources : { host = regex("^https://([^/:]+)", s.url)[0], ip = s.ip }
    if s.kind == "vcenter" && s.ip != ""
  ]
  pin_pairs = concat(
    [for h, ip in local.vcenter_pins : { host = h, ip = ip }],
    local.source_pairs,
  )
  pin_hosts    = distinct([for p in local.pin_pairs : p.host])
  source_pins  = { for h in local.pin_hosts : h => [for p in local.pin_pairs : p.ip if p.host == h][0] }
  pin_conflict = anytrue([for h in local.pin_hosts : length(distinct([for p in local.pin_pairs : p.ip if p.host == h])) > 1])

  # The sources file, in the format internal/sources reads. Only the settings that are set are written, and none is a
  # secret: the logins are given with v2v-set-credentials.
  sources_yaml = length(var.sources) == 0 ? "" : yamlencode({
    sources = [
      for s in var.sources : merge({
        for k, v in {
          name            = s.name
          kind            = s.kind
          url             = s.url
          thumbprint      = s.thumbprint
          ip              = s.ip
          caPem           = s.ca_pem
          insecureTls     = s.insecure_tls
          share           = s.share
          smbNoEncryption = s.smb_no_encryption
          default         = s.default
        } : k => v if v != "" && v != false
      }, s.kind == "classic" && !s.allow_rescue ? { allowRescue = false } : {})
    ]
  })

  pins       = merge(local.private_pins, local.source_pins)
  pins_lines = join("\n", [for name, target in local.pins : "${name} ${target}"])

  cos_endpoint = var.private_only ? local.cos_endpoint_direct : var.cos_endpoint_type == "direct" ? "s3.direct.${var.region}.cloud-object-storage.appdomain.cloud" : "s3.${var.region}.cloud-object-storage.appdomain.cloud"

  control_ip = ibm_is_subnet_reserved_ip.control.address

  source_credential_commands = [
    for s in var.sources :
    "ssh -t ubuntu@${local.control_ip} sudo v2v-set-credentials ${s.kind} --source ${s.name}"
  ]
}

# --- Security group -----------------------------------------------------------------------------------------
# The control VSI's group admits only the operator ranges (SSH, the API port and ping). Nothing else needs to reach
# the control VSI: a worker is reached by the control VSI, never the other way round, and a moved server needs nothing
# from it. So workers and moved servers do not belong in this group. A worker's own group must allow tcp 22 from this
# one, so the control VSI can reach it. The build VSI has a group of its own below.

resource "ibm_is_security_group" "control" {
  name           = "${var.name_prefix}-ctl-sg"
  vpc            = data.ibm_is_vpc.vpc.id
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags
}

resource "ibm_is_security_group_rule" "in_cidr" {
  for_each  = { for p in setproduct(var.allowed_cidrs, [22, 8443]) : "${p[0]}-${p[1]}" => p }
  group     = ibm_is_security_group.control.id
  direction = "inbound"
  remote    = each.value[0]
  protocol  = "tcp"
  port_min  = each.value[1]
  port_max  = each.value[1]
}

resource "ibm_is_security_group_rule" "in_icmp" {
  for_each  = toset(var.allowed_cidrs)
  group     = ibm_is_security_group.control.id
  direction = "inbound"
  remote    = each.value
  protocol  = "icmp"
  type      = 8
}

resource "ibm_is_security_group_rule" "out_all" {
  group     = ibm_is_security_group.control.id
  direction = "outbound"
  remote    = "0.0.0.0/0"
}

# --- Private tagging ----------------------------------------------------------------------------------------
# v2vd tags what a move makes through tags.private.global-search-tagging.cloud.ibm.com when private_only is set. That
# name is the private Global Tagging endpoint, a virtual private endpoint target: it resolves in a VPC only when the
# VPC has an endpoint gateway for it (proving run B-8 found it unresolvable without one). A VPC holds one gateway per
# target, so a VPC that already has one sets create_tagging_endpoint = false.
# The target CRN is global: `ibmcloud is endpoint-gateway-targets` lists the same CRN and name in eu-de and us-south
# (tested, read only, 27 Nov 2026). That the name resolves and the API answers through the gateway is not tested yet. The gateway has its own group, which
# admits tcp 443 from the control VSI's group only.

locals {
  make_tagging_endpoint = var.private_only && var.create_tagging_endpoint
}

resource "ibm_is_security_group" "vpe" {
  count          = local.make_tagging_endpoint ? 1 : 0
  name           = "${var.name_prefix}-vpe-sg"
  vpc            = data.ibm_is_vpc.vpc.id
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags
}

resource "ibm_is_security_group_rule" "vpe_in" {
  count     = local.make_tagging_endpoint ? 1 : 0
  group     = ibm_is_security_group.vpe[0].id
  direction = "inbound"
  remote    = ibm_is_security_group.control.id
  protocol  = "tcp"
  port_min  = 443
  port_max  = 443
}

resource "ibm_is_virtual_endpoint_gateway" "tagging" {
  count          = local.make_tagging_endpoint ? 1 : 0
  name           = "${var.name_prefix}-tagging-vpe"
  vpc            = data.ibm_is_vpc.vpc.id
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags
  target {
    crn           = "crn:v1:bluemix:public:ghost-tags:global:::endpoint:tags.private.global-search-tagging.cloud.ibm.com"
    resource_type = "provider_cloud_service"
  }
  ips {
    subnet = data.ibm_is_subnet.subnet.id
    name   = "${var.name_prefix}-tagging-vpe-ip"
  }
  security_groups = [ibm_is_security_group.vpe[0].id]
}

# The build VSI is short-lived and has nothing to serve: no inbound rule, and outbound access to fetch packages.
resource "ibm_is_security_group" "build" {
  name           = "${var.name_prefix}-build-sg"
  vpc            = data.ibm_is_vpc.vpc.id
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags
}

resource "ibm_is_security_group_rule" "build_out_all" {
  group     = ibm_is_security_group.build.id
  direction = "outbound"
  remote    = "0.0.0.0/0"
}

# --- Worker image -------------------------------------------------------------------------------------------
# A build VSI installs the worker's tools and powers off. The image is made from its boot volume. The build VSI is
# left stopped (it costs only its boot volume) so that the image keeps its source until terraform destroy.

resource "ibm_is_instance" "build" {
  name           = "${var.name_prefix}-worker-build"
  vpc            = data.ibm_is_vpc.vpc.id
  zone           = local.zone
  profile        = var.build_profile
  image          = local.stock_image_id
  keys           = [data.ibm_is_ssh_key.key.id]
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags
  user_data = templatefile("${path.module}/../worker-image/build.yaml.tftpl", {
    virtio_win_url = var.virtio_win_url
    cryptsetup_url = var.cryptsetup_url
  })

  boot_volume {
    name = "${var.name_prefix}-worker-build-boot"
    size = var.build_boot_gb
    tags = var.tags
  }

  primary_network_interface {
    subnet          = data.ibm_is_subnet.build.id
    security_groups = [ibm_is_security_group.build.id]
  }

  lifecycle {
    precondition {
      condition     = data.ibm_is_subnet.build.vpc == data.ibm_is_vpc.vpc.id
      error_message = "Subnet ${data.ibm_is_subnet.build.name} is not in VPC ${var.vpc_name}. Subnet names are unique per region, not per VPC: name the subnet of this VPC."
    }
    precondition {
      condition     = data.ibm_is_subnet.build.zone == data.ibm_is_subnet.subnet.zone
      error_message = "The build subnet and the control subnet must be in the same zone, because the worker image is made from the build VSI's volume."
    }
    precondition {
      condition     = local.stock_image_id != ""
      error_message = "No stock Ubuntu 24.04 minimal image was found in ${var.region}. Set stock_image_name."
    }
  }
}

resource "terraform_data" "build_finished" {
  triggers_replace = [ibm_is_instance.build.id, filesha256("${path.module}/../worker-image/build.yaml.tftpl")]

  provisioner "local-exec" {
    command = "python3 '${path.module}/scripts/wait-stopped.py' '${var.region}' '${ibm_is_instance.build.id}' '${var.build_timeout_minutes}'"
  }
}

resource "ibm_is_image" "worker" {
  name           = local.worker_image_name
  source_volume  = ibm_is_instance.build.boot_volume[0].volume_id
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags

  timeouts {
    create = "60m"
    delete = "30m"
  }

  depends_on = [terraform_data.build_finished]
}

# --- v2vd's route to the control VSI ------------------------------------------------------------------------
# v2vd goes into a bucket; the control VSI reads it over the private endpoint with a trusted profile, so no key is
# on the VSI and nothing comes from the internet.

# Made on the first apply and never again: ignore_changes stops uuid() from giving a new value on each plan.
resource "terraform_data" "bucket_suffix" {
  input = uuid()

  lifecycle {
    ignore_changes = [input]
  }
}

resource "ibm_cos_bucket" "install" {
  bucket_name          = local.bucket
  resource_instance_id = data.ibm_resource_instance.cos.id
  region_location      = var.region
  storage_class        = "standard"
  force_delete         = true
}

resource "ibm_cos_bucket_object" "v2vd" {
  bucket_crn      = ibm_cos_bucket.install.crn
  bucket_location = ibm_cos_bucket.install.region_location
  key             = local.v2vd_key
  content_file    = var.v2vd_binary_path
  etag            = filemd5(var.v2vd_binary_path)
  force_delete    = true

  lifecycle {
    precondition {
      condition     = local.v2vd_is_linux_amd64
      error_message = "${var.v2vd_binary_path} is not a Linux x86-64 program (an ELF file for amd64). v2vd runs only on the control VSI, so build it with `make v2vd` and point v2vd_binary_path at bin/v2vd-linux-amd64. A v2vd built for a Mac or for arm64 would be installed and then fail to start (exec format error)."
    }
  }
}

# The v2v command line is optional: it lets an operator work on a move from the control VSI.
resource "ibm_cos_bucket_object" "v2v" {
  count           = local.has_v2v ? 1 : 0
  bucket_crn      = ibm_cos_bucket.install.crn
  bucket_location = ibm_cos_bucket.install.region_location
  key             = local.v2v_key
  content_file    = var.v2v_binary_path
  etag            = filemd5(var.v2v_binary_path)
  force_delete    = true

  lifecycle {
    precondition {
      condition     = local.v2v_is_linux
      error_message = "${var.v2v_binary_path} is not a Linux x86-64 program. v2v runs on the control VSI, so build it with `make v2v-linux` and point v2v_binary_path at bin/v2v-linux-amd64."
    }
  }
}

resource "ibm_iam_trusted_profile" "control" {
  name        = "${var.name_prefix}-ctl-profile"
  description = "Lets the control VSI read v2vd from its install bucket"
}

resource "ibm_iam_trusted_profile_policy" "read_bucket" {
  profile_id = ibm_iam_trusted_profile.control.id
  roles      = ["Object Reader"]

  resources {
    service              = "cloud-object-storage"
    resource_instance_id = data.ibm_resource_instance.cos.guid
    resource_type        = "bucket"
    resource             = ibm_cos_bucket.install.bucket_name
  }
}

# --- Control VSI --------------------------------------------------------------------------------------------

resource "ibm_is_volume" "data" {
  name           = "${var.name_prefix}-ctl-data"
  profile        = "general-purpose"
  zone           = local.zone
  capacity       = var.data_volume_gb
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags
}

# The control VSI's private address belongs to the module, not to the instance, so a replacement (an upgrade of
# v2vd) gets the same address back and nothing that points at it (the VBR rule, bookmarks, tunnels) changes.
resource "ibm_is_subnet_reserved_ip" "control" {
  name        = "${var.name_prefix}-ctl-ip"
  subnet      = data.ibm_is_subnet.subnet.id
  auto_delete = false
}

resource "ibm_is_instance" "control" {
  name           = "${var.name_prefix}-ctl"
  vpc            = data.ibm_is_vpc.vpc.id
  zone           = local.zone
  profile        = var.control_profile
  image          = local.stock_image_id
  keys           = [data.ibm_is_ssh_key.key.id]
  resource_group = data.ibm_resource_group.rg.id
  tags           = var.tags
  volumes        = [ibm_is_volume.data.id]

  default_trusted_profile_target    = ibm_iam_trusted_profile.control.id
  default_trusted_profile_auto_link = true

  metadata_service {
    enabled            = true
    protocol           = "http"
    response_hop_limit = 1
  }

  user_data = templatefile("${path.module}/templates/control.yaml.tftpl", {
    cos_endpoint             = local.cos_endpoint
    bucket                   = ibm_cos_bucket.install.bucket_name
    v2vd_key                 = ibm_cos_bucket_object.v2vd.key
    v2vd_sha256              = local.v2vd_sha256
    v2v_key                  = local.v2v_key
    v2v_sha256               = local.v2v_sha256
    profile_id               = ibm_iam_trusted_profile.control.id
    data_gb                  = var.data_volume_gb
    vcenter_url              = var.vcenter_url
    vcenter_thumbprint       = var.vcenter_thumbprint
    sources_yaml             = local.sources_yaml
    vbr_url                  = var.vbr_url
    vbr_insecure_tls         = var.vbr_insecure_tls
    vbr_ca_pem               = var.vbr_ca_pem
    hyperv_url               = var.hyperv_url
    hyperv_share             = var.hyperv_share
    hyperv_ca_pem            = var.hyperv_ca_pem
    hyperv_insecure_tls      = var.hyperv_insecure_tls
    hyperv_smb_no_encryption = var.hyperv_smb_no_encryption
    ocpv_api_url             = var.ocpv_api_url
    ocpv_ca_pem              = var.ocpv_ca_pem
    ocpv_insecure_tls        = var.ocpv_insecure_tls
    classic_source           = var.classic_source
    classic_allow_rescue     = var.classic_allow_rescue
    access_group_id          = local.access_group_id
    worker_image             = local.worker_image_name
    worker_subnet            = var.worker_subnet_name
    private_only             = var.private_only
    default_tags             = join(",", var.tags)
    pins_lines               = local.pins_lines
    service_b64              = base64encode(file("${path.module}/../v2vd.service"))
    pin_hosts_b64            = base64encode(file("${path.module}/scripts/v2v-pin-hosts.sh"))
    first_boot_b64           = base64encode(file("${path.module}/scripts/v2v-first-boot.sh"))
    write_env_b64            = base64encode(file("${path.module}/scripts/v2v-write-env.sh"))
    safe_write_b64           = base64encode(file("${path.module}/scripts/v2v-safe-write.py"))
    ready_b64                = base64encode(file("${path.module}/scripts/v2v-ready.sh"))
    set_credentials_b64      = base64encode(file("${path.module}/scripts/v2v-set-credentials.sh"))
    check_tagging_b64        = base64encode(file("${path.module}/../check-tagging.sh"))
  })

  boot_volume {
    name = "${var.name_prefix}-ctl-boot"
    tags = var.tags
  }

  primary_network_interface {
    subnet          = data.ibm_is_subnet.subnet.id
    security_groups = [ibm_is_security_group.control.id]

    primary_ip {
      reserved_ip = ibm_is_subnet_reserved_ip.control.reserved_ip
    }
  }

  lifecycle {
    precondition {
      condition     = data.ibm_is_subnet.subnet.vpc == data.ibm_is_vpc.vpc.id
      error_message = "Subnet ${var.subnet_name} is not in VPC ${var.vpc_name}. Subnet names are unique per region, not per VPC: name the subnet of this VPC."
    }
    precondition {
      condition     = (var.access_group_id != "") != (var.access_group_name != "")
      error_message = "Set exactly one of access_group_id and access_group_name."
    }
    precondition {
      condition     = local.stock_image_id != ""
      error_message = "No stock Ubuntu 24.04 minimal image was found in ${var.region}. Set stock_image_name."
    }
    precondition {
      condition     = var.vcenter_url != "" || var.vbr_url != "" || var.hyperv_url != "" || var.ocpv_api_url != "" || var.classic_source || length(var.sources) > 0
      error_message = "Set at least one source: sources, vcenter_url (vSphere moves), vbr_url (Veeam moves), hyperv_url (Hyper-V moves) or ocpv_api_url (OpenShift Virtualization moves) or classic_source (Classic moves)."
    }
    precondition {
      condition     = !local.pin_conflict
      error_message = "One host name is pinned to two different addresses (vcenter_ip and the ip of a source, or the ip of two sources). A host name has one address on one machine: give every source that uses the host name the same ip."
    }
    precondition {
      condition     = var.vcenter_url == "" || var.vcenter_thumbprint != ""
      error_message = "vcenter_thumbprint is required when vcenter_url is set. v2vd trusts the vCenter only when its certificate matches."
    }
    precondition {
      condition     = var.vcenter_ip == "" || var.vcenter_url != ""
      error_message = "vcenter_ip pins the host name in vcenter_url, so set vcenter_url as well."
    }
    precondition {
      condition     = !(var.vbr_ca_pem != "" && var.vbr_insecure_tls)
      error_message = "Set vbr_ca_pem or vbr_insecure_tls, not both: a pinned certificate and no certificate check contradict each other."
    }
    precondition {
      condition     = var.hyperv_url == "" || var.hyperv_share != ""
      error_message = "hyperv_share is required when hyperv_url is set. The worker reads the VM's disks from that SMB path."
    }
    precondition {
      condition     = !(var.hyperv_ca_pem != "" && var.hyperv_insecure_tls)
      error_message = "Set hyperv_ca_pem or hyperv_insecure_tls, not both: a pinned certificate and no certificate check contradict each other."
    }
    precondition {
      condition     = !(var.ocpv_ca_pem != "" && var.ocpv_insecure_tls)
      error_message = "Set ocpv_ca_pem or ocpv_insecure_tls, not both: a pinned certificate and no certificate check contradict each other."
    }
  }

  depends_on = [ibm_iam_trusted_profile_policy.read_bucket, ibm_cos_bucket_object.v2vd, ibm_cos_bucket_object.v2v]
}

# --- Transit Gateway ----------------------------------------------------------------------------------------
# Optional: joins the VPC to an existing Transit Gateway, for example so the control VSI reaches a vCenter on
# another network. terraform destroy removes the connection and leaves the gateway alone.

resource "ibm_tg_connection" "vpc" {
  count        = var.transit_gateway_name != "" ? 1 : 0
  gateway      = data.ibm_tg_gateway.gateway[0].id
  network_type = "vpc"
  name         = "${var.name_prefix}-vpc"
  network_id   = data.ibm_is_vpc.vpc.crn
}
