# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/tests/module.tftest.hcl; changed: v2v names, source settings, build and control groups, and the runs added for this repository.
# Checks that need no IBM Cloud account: the provider is mocked, so these run in a second.
# Run from this folder: terraform init -backend=false && terraform test

mock_provider "ibm" {
  mock_data "ibm_resource_group" {
    defaults = { id = "rg-1" }
  }
  mock_data "ibm_is_vpc" {
    defaults = { id = "vpc-1", crn = "crn:v1:bluemix:public:is:eu-de:a/acc::vpc:vpc-1" }
  }
  mock_data "ibm_is_subnet" {
    defaults = { id = "subnet-1", vpc = "vpc-1", zone = "eu-de-3", ipv4_cidr_block = "10.250.0.0/24" }
  }
  mock_data "ibm_iam_access_group" {
    defaults = { groups = [{ id = "AccessGroupId-looked-up", name = "v2v-users" }] }
  }
  mock_data "ibm_is_ssh_key" {
    defaults = { id = "key-1" }
  }
  mock_data "ibm_resource_instance" {
    defaults = { id = "crn:v1:bluemix:public:cloud-object-storage:global:a/0123456789abcdef0123456789abcdef:01234567-89ab-cdef-0123-456789abcdef::", guid = "01234567-89ab-cdef-0123-456789abcdef" }
  }
  mock_data "ibm_tg_gateway" {
    defaults = { id = "tgw-1" }
  }
  mock_data "ibm_is_images" {
    defaults = {
      images = [
        { id = "img-old", name = "ibm-ubuntu-24-04-4-minimal-amd64-1", status = "available" },
        { id = "img-new", name = "ibm-ubuntu-24-04-5-minimal-amd64-3", status = "available" },
        { id = "img-other", name = "ibm-redhat-9-8-minimal-amd64-2", status = "available" },
      ]
    }
  }
}

override_resource {
  target          = ibm_cos_bucket.install
  override_during = plan
  values = {
    crn                 = "crn:v1:bluemix:public:cloud-object-storage:global:a/0123456789abcdef0123456789abcdef:01234567-89ab-cdef-0123-456789abcdef:bucket:b"
    s3_endpoint_private = "s3.private.eu-de.cloud-object-storage.appdomain.cloud"
  }
}

# The bucket suffix is a uuid made at apply, so a plan cannot know it. Every run here uses this fixed one.
override_resource {
  target          = terraform_data.bucket_suffix
  override_during = plan
  values          = { output = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d" }
}

override_resource {
  target          = ibm_iam_trusted_profile.control
  override_during = plan
  values          = { id = "Profile-1" }
}

override_resource {
  target          = ibm_is_instance.build
  override_during = plan
  values          = { id = "build-1" }
}

override_resource {
  target          = ibm_is_volume.data
  override_during = plan
  values          = { id = "vol-2" }
}

override_resource {
  target          = ibm_is_subnet_reserved_ip.control
  override_during = plan
  values          = { reserved_ip = "rip-1", address = "10.250.0.9" }
}

override_resource {
  target          = ibm_is_security_group.control
  override_during = plan
  values          = { id = "sg-1" }
}

override_resource {
  target          = ibm_is_security_group.vpe
  override_during = plan
  values          = { id = "sg-vpe" }
}

override_resource {
  target          = ibm_is_security_group.build
  override_during = plan
  values          = { id = "sg-build" }
}

variables {
  region              = "eu-de"
  resource_group_name = "rg"
  vpc_name            = "vpc"
  subnet_name         = "sn"
  ssh_key_name        = "key"
  allowed_cidrs       = ["10.234.0.0/24"]
  access_group_id     = "AccessGroupId-1"
  vbr_url             = "https://10.250.0.180:9419"
  cos_instance_name   = "cos"
  v2vd_binary_path    = "tests/fake-v2vd"
}

run "looks_up_the_access_group_by_name" {
  command = plan
  variables {
    access_group_id   = ""
    access_group_name = "v2v-users"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_ACCESS_GROUP_ID=AccessGroupId-looked-up")
    error_message = "the access group ID found by name must reach the control VSI settings"
  }
}

run "refuses_both_an_access_group_id_and_name" {
  command = plan
  variables {
    access_group_name = "v2v-users"
  }
  expect_failures = [ibm_is_instance.control]
}

run "refuses_no_access_group" {
  command = plan
  variables {
    access_group_id = ""
  }
  expect_failures = [ibm_is_instance.control]
}

run "refuses_an_open_to_the_world_range" {
  command = plan
  variables {
    allowed_cidrs = ["0.0.0.0/0"]
  }
  expect_failures = [var.allowed_cidrs]
}

run "refuses_a_vbr_address_without_https" {
  command = plan
  variables {
    vbr_url = "http://10.250.0.180:9419"
  }
  expect_failures = [var.vbr_url]
}

run "refuses_a_missing_binary" {
  command = plan
  variables {
    v2vd_binary_path = "tests/no-such-file"
  }
  expect_failures = [var.v2vd_binary_path]
}

run "accepts_a_linux_amd64_elf_file" {
  command = plan
  assert {
    condition     = startswith(ibm_cos_bucket_object.v2vd.key, "v2vd-")
    error_message = "tests/fake-v2vd is a Linux amd64 ELF header and must pass"
  }
}

run "refuses_a_v2vd_built_for_the_mac" {
  command = plan
  variables {
    v2vd_binary_path = "tests/fake-v2vd-macho"
  }
  expect_failures = [ibm_cos_bucket_object.v2vd]
}

run "refuses_a_v2vd_built_for_linux_arm64" {
  command = plan
  variables {
    v2vd_binary_path = "tests/fake-v2vd-arm64-elf"
  }
  expect_failures = [ibm_cos_bucket_object.v2vd]
}

run "refuses_a_file_that_is_not_a_program" {
  command = plan
  variables {
    v2vd_binary_path = "tests/module.tftest.hcl"
  }
  expect_failures = [ibm_cos_bucket_object.v2vd]
}

run "the_control_vsi_sits_in_the_chosen_subnet_and_picks_the_newest_stock_image" {
  command = plan
  assert {
    condition     = ibm_is_instance.control.image == "img-new"
    error_message = "the control VSI must use the newest ibm-ubuntu-24-04 minimal image"
  }
  assert {
    condition     = ibm_is_instance.control.primary_network_interface[0].subnet == "subnet-1"
    error_message = "the control VSI must use the subnet that was named"
  }
  assert {
    condition     = ibm_is_instance.control.zone == "eu-de-3"
    error_message = "the zone must come from the subnet"
  }
}

run "the_security_group_allows_only_the_named_ranges_in" {
  command = plan
  assert {
    condition     = length([for r in ibm_is_security_group_rule.in_cidr : r if r.remote == "10.234.0.0/24"]) == 2
    error_message = "ports 22 and 8443 must be open to the named range and nothing else from outside"
  }
  assert {
    condition     = alltrue([for r in ibm_is_security_group_rule.in_cidr : r.remote != "0.0.0.0/0"])
    error_message = "no rule may be open to the world"
  }
}

run "the_control_vsi_reads_the_bucket_by_the_direct_endpoint_unless_told_otherwise" {
  command = plan
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "COS_ENDPOINT=s3.direct.eu-de.cloud-object-storage.appdomain.cloud")
    error_message = "the default endpoint must be the direct one, which needs no internet"
  }
}

run "the_build_vsi_is_made_into_the_worker_image" {
  command = plan
  assert {
    condition     = ibm_is_image.worker.name == "v2v-worker-image"
    error_message = "the worker image name must start with the prefix"
  }
  assert {
    condition     = strcontains(ibm_is_instance.build.user_data, "virt-v2v") && strcontains(ibm_is_instance.build.user_data, "poweroff")
    error_message = "the build VSI must install the worker tools and power off"
  }
  assert {
    condition     = strcontains(ibm_is_instance.build.user_data, "qemu-nbd dmsetup ssh") && strcontains(ibm_is_instance.build.user_data, "nbd.ko")
    error_message = "the build VSI must check the tools and the kernel module a bare metal move needs before it powers off"
  }
}

run "by_default_nothing_private_is_set_up" {
  command = plan
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "V2V_PRIVATE_ENDPOINTS") && !strcontains(ibm_is_instance.control.user_data, "/etc/v2v-pins")
    error_message = "without private_only nothing is pinned and v2vd keeps the public addresses"
  }
}

run "private_only_pins_the_private_service_addresses" {
  command = plan
  variables {
    private_only = true
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_PRIVATE_ENDPOINTS=true")
    error_message = "v2vd must be told to use the private IAM and VPC API addresses"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "eu-de.private.iaas.cloud.ibm.com iaas.eu-de.proxy.serviceendpoint.cloud.ibm.com") && strcontains(ibm_is_instance.control.user_data, "s3.direct.eu-de.cloud-object-storage.appdomain.cloud s3ep.direct.eu-de.gslb.cloud-object-storage.appdomain.cloud")
    error_message = "the VPC API and the direct Object Storage endpoint must be pinned on the control VSI"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "COS_ENDPOINT=s3.direct.eu-de.cloud-object-storage.appdomain.cloud")
    error_message = "private_only always reads the bucket by the direct endpoint"
  }
}

run "private_only_ignores_cos_endpoint_type_public" {
  command = plan
  variables {
    private_only      = true
    cos_endpoint_type = "public"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "COS_ENDPOINT=s3.direct.")
    error_message = "a subnet with no internet cannot use the public endpoint"
  }
}

run "the_build_vsi_can_sit_in_another_subnet_of_the_same_zone" {
  command = plan
  variables {
    build_subnet_name = "sn"
  }
  assert {
    condition     = ibm_is_instance.build.primary_network_interface[0].subnet == "subnet-1"
    error_message = "the build VSI must use the build subnet"
  }
}

run "workers_stay_in_the_target_subnet_unless_a_worker_subnet_is_named" {
  command = plan
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "V2V_WORKER_SUBNET")
    error_message = "with no worker subnet named, v2vd must not be told one, so its workers keep going to the target subnet"
  }
}

run "a_named_worker_subnet_reaches_the_settings" {
  command = plan
  variables {
    worker_subnet_name = "v2v-workers"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_WORKER_SUBNET=v2v-workers")
    error_message = "v2vd must be told the subnet its workers go to"
  }
}

run "the_control_vsi_keeps_its_private_address_through_a_replacement" {
  command = plan
  assert {
    condition     = ibm_is_subnet_reserved_ip.control.subnet == "subnet-1" && ibm_is_subnet_reserved_ip.control.auto_delete == false
    error_message = "the module must own a reserved address in the control subnet that is not deleted with the instance"
  }
  assert {
    condition     = ibm_is_instance.control.primary_network_interface[0].primary_ip[0].reserved_ip == "rip-1"
    error_message = "the control VSI's primary interface must use the module's reserved address"
  }
  assert {
    condition     = output.control_vsi_ip == "10.250.0.9"
    error_message = "the control_vsi_ip output must be the reserved address"
  }
}

run "the_settings_file_is_separate_from_the_env_file_on_the_data_volume" {
  command = plan
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "path: /etc/v2vd-settings.env") && !strcontains(ibm_is_instance.control.user_data, "path: /etc/v2vd.env")
    error_message = "cloud-init must not write /etc/v2vd.env itself: a replacement would then lose the credentials; the first-boot script builds it on the data volume"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "path: /usr/local/sbin/v2v-write-env")
    error_message = "the script that builds the env file on the data volume must be installed"
  }
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "IC_API_KEY=") && !strcontains(ibm_is_instance.control.user_data, "VBR_PASSWORD=")
    error_message = "no credential may be in the user data"
  }
}

# The bucket name is global and Object Storage keeps a deleted bucket's name for a while, so the name carries a
# random suffix that is made once and kept in state. The suffix is only known after apply, so this run stands in a
# fixed uuid for it (set for the whole file below) and checks the name built from it.
run "the_bucket_name_has_a_random_suffix_and_fits_the_object_storage_rules" {
  command = plan
  assert {
    condition     = can(regex("^v2v-install-0a1b2c3d$", ibm_cos_bucket.install.bucket_name))
    error_message = "the bucket name must be <name_prefix>-install- plus 8 hex characters"
  }
  assert {
    condition     = length(ibm_cos_bucket.install.bucket_name) >= 3 && length(ibm_cos_bucket.install.bucket_name) <= 63 && can(regex("^[a-z0-9][a-z0-9-]*[a-z0-9]$", ibm_cos_bucket.install.bucket_name))
    error_message = "the bucket name must be 3 to 63 characters of lower-case letters, digits and dashes"
  }
  assert {
    condition     = ibm_iam_trusted_profile_policy.read_bucket.resources[0].resource == ibm_cos_bucket.install.bucket_name
    error_message = "the trusted profile policy must name the same bucket"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "BUCKET=${ibm_cos_bucket.install.bucket_name}")
    error_message = "the first-boot fetch must name the same bucket"
  }
}

run "the_settings_name_the_worker_image_and_mark_it_prebuilt" {
  command = plan
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_WORKER_IMAGE=v2v-worker-image")
    error_message = "v2vd must be told the module's worker image, which is what marks a worker prebuilt"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_ACCESS_GROUP_ID=AccessGroupId-1")
    error_message = "the access group must reach the settings"
  }
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "V2V_DATA_DIR") && !strcontains(ibm_is_instance.control.user_data, "V2V_PRIVATE_ENDPOINTS")
    error_message = "the data directory is set in the unit, and private endpoints only with private_only"
  }
}

run "refuses_no_source" {
  command = plan
  variables {
    vbr_url = ""
  }
  expect_failures = [ibm_is_instance.control]
}

run "a_vcenter_alone_is_enough" {
  command = plan
  variables {
    vbr_url            = ""
    vcenter_url        = "https://vc.lab.example/sdk"
    vcenter_thumbprint = "AA:BB"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "GOVC_URL=https://vc.lab.example/sdk") && strcontains(ibm_is_instance.control.user_data, "GOVC_THUMBPRINT=AA:BB") && !strcontains(ibm_is_instance.control.user_data, "VBR_URL=")
    error_message = "only the set source's lines belong in the settings"
  }
}

run "refuses_vcenter_without_thumbprint" {
  command = plan
  variables {
    vcenter_url = "https://vc.lab.example/sdk"
  }
  expect_failures = [ibm_is_instance.control]
}

run "refuses_a_vcenter_address_without_https" {
  command = plan
  variables {
    vcenter_url        = "http://vc.lab.example/sdk"
    vcenter_thumbprint = "AA:BB"
  }
  expect_failures = [var.vcenter_url]
}

run "refuses_a_vcenter_ip_that_is_not_ipv4" {
  command = plan
  variables {
    vcenter_url        = "https://vc.lab.example/sdk"
    vcenter_thumbprint = "AA:BB"
    vcenter_ip         = "not-an-ip"
  }
  expect_failures = [var.vcenter_ip]
}

run "vcenter_ip_is_pinned_to_the_vcenter_host" {
  command = plan
  variables {
    vcenter_url        = "https://vc.lab.example:443/sdk"
    vcenter_thumbprint = "AA:BB"
    vcenter_ip         = "10.20.30.40"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "path: /etc/v2v-pins") && strcontains(ibm_is_instance.control.user_data, "vc.lab.example 10.20.30.40")
    error_message = "the host of vcenter_url must be pinned to vcenter_ip"
  }
}

run "vbr_ca_goes_to_a_file_the_settings_name" {
  command = plan
  variables {
    vbr_ca_pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "path: /etc/v2vd-vbr-ca.pem") && strcontains(ibm_is_instance.control.user_data, "VBR_CA_FILE=/etc/v2vd-vbr-ca.pem")
    error_message = "the certificate must be written and named"
  }
}

run "vbr_ca_and_insecure_tls_refused_together" {
  command = plan
  variables {
    vbr_ca_pem       = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    vbr_insecure_tls = true
  }
  expect_failures = [ibm_is_instance.control]
}

run "no_hyperv_or_ocpv_lines_by_default" {
  command = plan
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "HYPERV_") && !strcontains(ibm_is_instance.control.user_data, "OCPV_") && !strcontains(ibm_is_instance.control.user_data, "-hyperv-ca.pem") && !strcontains(ibm_is_instance.control.user_data, "-ocpv-ca.pem")
    error_message = "an unset Hyper-V or OpenShift Virtualization source must leave no line in the settings"
  }
}

run "hyperv_settings_reach_the_settings_file" {
  command = plan
  variables {
    hyperv_url               = "https://hv.lab.example:5986/wsman"
    hyperv_share             = "\\\\hv.lab.example\\VMShare"
    hyperv_ca_pem            = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    hyperv_smb_no_encryption = true
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "HYPERV_URL=https://hv.lab.example:5986/wsman") && strcontains(ibm_is_instance.control.user_data, "HYPERV_SHARE=\"\\\\\\\\hv.lab.example\\\\VMShare\"") && strcontains(ibm_is_instance.control.user_data, "HYPERV_CA_FILE=/etc/v2vd-hyperv-ca.pem") && strcontains(ibm_is_instance.control.user_data, "HYPERV_SMB_NO_ENCRYPTION=true") && strcontains(ibm_is_instance.control.user_data, "path: /etc/v2vd-hyperv-ca.pem") && !strcontains(ibm_is_instance.control.user_data, "HYPERV_INSECURE_TLS")
    error_message = "the Hyper-V settings and certificate file must reach the control VSI"
  }
}

run "hyperv_insecure_tls_is_written_only_when_true" {
  command = plan
  variables {
    hyperv_url          = "https://hv.lab.example:5986/wsman"
    hyperv_share        = "\\\\hv.lab.example\\VMShare"
    hyperv_insecure_tls = true
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "HYPERV_INSECURE_TLS=true") && !strcontains(ibm_is_instance.control.user_data, "HYPERV_CA_FILE")
    error_message = "hyperv_insecure_tls must reach the settings"
  }
}

run "ocpv_settings_reach_the_settings_file" {
  command = plan
  variables {
    ocpv_api_url = "https://api.sno.example.com:6443"
    ocpv_ca_pem  = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "OCPV_API_URL=https://api.sno.example.com:6443") && strcontains(ibm_is_instance.control.user_data, "OCPV_CA_FILE=/etc/v2vd-ocpv-ca.pem") && strcontains(ibm_is_instance.control.user_data, "path: /etc/v2vd-ocpv-ca.pem") && !strcontains(ibm_is_instance.control.user_data, "OCPV_INSECURE_TLS")
    error_message = "the OpenShift Virtualization settings and certificate file must reach the control VSI"
  }
}

run "ocpv_insecure_tls_is_written_only_when_true" {
  command = plan
  variables {
    ocpv_api_url      = "https://api.sno.example.com:6443"
    ocpv_insecure_tls = true
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "OCPV_INSECURE_TLS=true") && !strcontains(ibm_is_instance.control.user_data, "OCPV_CA_FILE")
    error_message = "ocpv_insecure_tls must reach the settings"
  }
}

run "an_ocpv_cluster_alone_is_a_source" {
  command = plan
  variables {
    vbr_url      = ""
    ocpv_api_url = "https://api.sno.example.com:6443"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "OCPV_API_URL=")
    error_message = "an OpenShift Virtualization cluster alone must be enough as a source"
  }
}

run "refuses_an_ocpv_address_without_https" {
  command = plan
  variables {
    ocpv_api_url = "http://api.sno.example.com:6443"
  }
  expect_failures = [var.ocpv_api_url]
}

run "refuses_a_hyperv_address_without_https" {
  command = plan
  variables {
    hyperv_url   = "http://hv.lab.example:5985/wsman"
    hyperv_share = "\\\\hv.lab.example\\VMShare"
  }
  expect_failures = [var.hyperv_url]
}

run "refuses_hyperv_without_a_share" {
  command = plan
  variables {
    hyperv_url = "https://hv.lab.example:5986/wsman"
  }
  expect_failures = [ibm_is_instance.control]
}

run "refuses_ocpv_ca_and_insecure_tls_together" {
  command = plan
  variables {
    ocpv_api_url      = "https://api.sno.example.com:6443"
    ocpv_ca_pem       = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    ocpv_insecure_tls = true
  }
  expect_failures = [ibm_is_instance.control]
}

run "refuses_hyperv_ca_and_insecure_tls_together" {
  command = plan
  variables {
    hyperv_url          = "https://hv.lab.example:5986/wsman"
    hyperv_share        = "\\\\hv.lab.example\\VMShare"
    hyperv_ca_pem       = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    hyperv_insecure_tls = true
  }
  expect_failures = [ibm_is_instance.control]
}

run "transit_gateway_connection_only_when_named" {
  command = plan
  assert {
    condition     = length(ibm_tg_connection.vpc) == 0 && output.transit_gateway_connection_id == null
    error_message = "no connection without transit_gateway_name"
  }
}

run "transit_gateway_connection_when_named" {
  command = plan
  variables {
    transit_gateway_name = "tgw"
  }
  assert {
    condition     = length(ibm_tg_connection.vpc) == 1 && ibm_tg_connection.vpc[0].name == "v2v-vpc" && ibm_tg_connection.vpc[0].gateway == "tgw-1" && ibm_tg_connection.vpc[0].network_type == "vpc"
    error_message = "the connection must join the VPC to the named gateway, named for the prefix"
  }
}

run "no_secret_reaches_the_user_data" {
  command = plan
  variables {
    vcenter_url        = "https://vc.lab.example/sdk"
    vcenter_thumbprint = "AA:BB"
  }
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "IC_API_KEY=") && !strcontains(ibm_is_instance.control.user_data, "GOVC_PASSWORD=") && !strcontains(ibm_is_instance.control.user_data, "VBR_PASSWORD=") && !strcontains(ibm_is_instance.control.user_data, "GOVC_USERNAME=") && !strcontains(ibm_is_instance.control.user_data, "VBR_USERNAME=")
    error_message = "the user data must carry no credential"
  }
}

run "the_unit_is_this_repos_unit" {
  command = plan
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, base64encode(file("../v2vd.service")))
    error_message = "the user data must carry the bytes of deploy/v2vd.service"
  }
}

run "the_pins_drop_in_runs_pin_hosts_before_every_start" {
  command = plan
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "path: /etc/systemd/system/v2vd.service.d/pins.conf") && strcontains(ibm_is_instance.control.user_data, "ExecStartPre=+-/usr/local/sbin/v2v-pin-hosts") && strcontains(ibm_is_instance.control.user_data, "[Service]")
    error_message = "a drop-in must run v2v-pin-hosts as root before each start, ignoring a failure"
  }
}

run "extra_private_pins_are_added" {
  command = plan
  variables {
    private_only       = true
    extra_private_pins = { "private.iam.cloud.ibm.com" = "iam.example.canonical" }
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "private.iam.cloud.ibm.com iam.example.canonical")
    error_message = "extra_private_pins must reach the pins file"
  }
}

run "the_scripts_are_installed_under_the_names_they_call_each_other_by" {
  command = plan
  assert {
    condition     = alltrue([for n in ["v2v-pin-hosts", "v2v-first-boot", "v2v-write-env", "v2v-safe-write", "v2v-set-credentials", "v2v-ready.sh"] : strcontains(ibm_is_instance.control.user_data, "path: /usr/local/sbin/${n}\n")])
    error_message = "every script must be installed in /usr/local/sbin"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2VD_KEY=v2vd-") && strcontains(ibm_is_instance.control.user_data, "V2VD_SHA256=")
    error_message = "the install file must name the v2vd object and checksum"
  }
}

run "everything_named_with_the_prefix" {
  command = plan
  variables {
    tags = ["project:vsphere-2-vpc"]
  }
  assert {
    condition     = alltrue([for n in [ibm_is_security_group.control.name, ibm_is_security_group.build.name, ibm_is_instance.control.name, ibm_is_instance.build.name, ibm_is_volume.data.name, ibm_is_subnet_reserved_ip.control.name, ibm_iam_trusted_profile.control.name, ibm_is_image.worker.name, ibm_cos_bucket.install.bucket_name] : startswith(n, "v2v-")])
    error_message = "every name must start with v2v-"
  }
  assert {
    condition     = alltrue([for t in [ibm_is_instance.control.tags, ibm_is_instance.build.tags, ibm_is_volume.data.tags, ibm_is_image.worker.tags, ibm_is_security_group.control.tags, ibm_is_security_group.build.tags, ibm_is_instance.control.boot_volume[0].tags, ibm_is_instance.build.boot_volume[0].tags] : contains(t, "project:vsphere-2-vpc")])
    error_message = "tags must reach everything that takes them"
  }
}

run "two_programs_two_objects_and_v2v_optional" {
  command = plan
  assert {
    condition     = length(ibm_cos_bucket_object.v2v) == 0 && !strcontains(ibm_is_instance.control.user_data, "V2V_KEY=v2v-")
    error_message = "with no v2v_binary_path only v2vd is uploaded"
  }
}

run "v2v_is_uploaded_when_given" {
  command = plan
  variables {
    v2v_binary_path = "tests/fake-v2vd"
  }
  assert {
    condition     = length(ibm_cos_bucket_object.v2v) == 1 && startswith(ibm_cos_bucket_object.v2v[0].key, "v2v-") && strcontains(ibm_is_instance.control.user_data, "V2V_KEY=v2v-") && strcontains(ibm_is_instance.control.user_data, "V2V_SHA256=")
    error_message = "v2v must be a second object named v2v-<sha12> and named in the install file"
  }
}

run "refuses_a_v2v_built_for_the_mac" {
  command = plan
  variables {
    v2v_binary_path = "tests/fake-v2vd-macho"
  }
  expect_failures = [ibm_cos_bucket_object.v2v]
}

run "next_steps_name_the_hyperv_and_ocpv_logins_when_those_sources_are_set" {
  command = plan
  variables {
    hyperv_url   = "https://hv.lab.example:5986/wsman"
    hyperv_share = "\\\\hv.lab.example\\VMShare"
    ocpv_api_url = "https://api.sno.example.com:6443"
  }
  assert {
    condition     = strcontains(output.next_steps, "v2v-set-credentials hyperv") && strcontains(output.next_steps, "v2v-set-credentials ocpv")
    error_message = "next_steps must show the hyperv and ocpv logins when those sources are set"
  }
}

run "next_steps_name_only_the_sources_set" {
  command = plan
  assert {
    condition     = strcontains(output.next_steps, "v2v-set-credentials ibm") && strcontains(output.next_steps, "v2v-set-credentials vbr") && !strcontains(output.next_steps, "v2v-set-credentials vcenter") && !strcontains(output.next_steps, "v2v-set-credentials hyperv") && !strcontains(output.next_steps, "v2v-set-credentials ocpv") && strcontains(output.next_steps, "V2V_URL")
    error_message = "next_steps must show ibm and the logins of the sources set"
  }
}

run "the_build_vsi_renders_the_image_build_file" {
  command = plan
  assert {
    condition     = ibm_is_instance.build.user_data == templatefile("../worker-image/build.yaml.tftpl", { virtio_win_url = var.virtio_win_url, cryptsetup_url = var.cryptsetup_url })
    error_message = "the build VSI must use deploy/worker-image/build.yaml.tftpl"
  }
}

# cloud-init treats user data as cloud-config only when it starts with this line.
run "every_user_data_starts_with_cloud_config" {
  command = plan
  assert {
    condition     = startswith(ibm_is_instance.control.user_data, "#cloud-config\n") && startswith(ibm_is_instance.build.user_data, "#cloud-config\n")
    error_message = "cloud-init ignores user data that does not start with #cloud-config"
  }
}

run "the_control_group_admits_only_the_operator_ranges" {
  command = plan
  assert {
    condition     = alltrue([for r in ibm_is_security_group_rule.in_cidr : r.remote == "10.234.0.0/24"]) && alltrue([for r in ibm_is_security_group_rule.in_icmp : r.remote == "10.234.0.0/24"])
    error_message = "every inbound rule of the control group must name an operator range"
  }
  assert {
    condition     = length(keys(ibm_is_security_group_rule.in_cidr)) == 2 && length(keys(ibm_is_security_group_rule.in_icmp)) == 1
    error_message = "only SSH, the API port and ping from the operator ranges are admitted; there is no members rule"
  }
}

run "the_build_vsi_has_its_own_group_with_no_inbound" {
  command = plan
  assert {
    condition     = contains(ibm_is_instance.build.primary_network_interface[0].security_groups, "sg-build") && !contains(ibm_is_instance.build.primary_network_interface[0].security_groups, "sg-1")
    error_message = "the build VSI must not share the control VSI's group"
  }
  assert {
    condition     = ibm_is_security_group_rule.build_out_all.direction == "outbound" && ibm_is_security_group_rule.build_out_all.group == ibm_is_security_group.build.id
    error_message = "the build group needs outbound access to fetch packages and nothing inbound"
  }
}

run "the_untagged_resources_are_listed_for_the_ledger" {
  command = plan
  variables {
    transit_gateway_name = "tgw"
    v2v_binary_path      = "tests/fake-v2vd"
  }
  assert {
    condition     = alltrue([for k in ["subnet_reserved_ip", "trusted_profile", "cos_bucket", "cos_object", "security_group_rule", "tg_connection"] : length([for l in output.untagged_resources : l if strcontains(l, k)]) > 0])
    error_message = "the output must list every kind of resource that cannot carry a tag"
  }
}

run "next_steps_do_not_put_moved_servers_in_the_control_group" {
  command = plan
  assert {
    condition     = !strcontains(output.next_steps, "moved servers are members") && strcontains(output.next_steps, "tcp 22")
    error_message = "moved servers stay out of the control group; workers allow SSH from it"
  }
}

# B-8 gap 2: the private tagging name resolves only through an endpoint gateway for Global Tagging in the VPC.
run "by_default_no_tagging_endpoint_gateway" {
  command = plan
  assert {
    condition     = length(ibm_is_virtual_endpoint_gateway.tagging) == 0 && length(ibm_is_security_group.vpe) == 0
    error_message = "without private_only the public tagging address is used and no gateway is made"
  }
}

run "private_only_makes_a_tagging_endpoint_gateway" {
  command = plan
  variables {
    private_only = true
    tags         = ["project:vsphere-2-vpc"]
  }
  assert {
    condition     = ibm_is_virtual_endpoint_gateway.tagging[0].target[0].crn == "crn:v1:bluemix:public:ghost-tags:global:::endpoint:tags.private.global-search-tagging.cloud.ibm.com" && ibm_is_virtual_endpoint_gateway.tagging[0].target[0].resource_type == "provider_cloud_service"
    error_message = "the gateway must target the private Global Tagging endpoint"
  }
  assert {
    condition     = startswith(ibm_is_virtual_endpoint_gateway.tagging[0].name, "v2v-") && contains(ibm_is_virtual_endpoint_gateway.tagging[0].tags, "project:vsphere-2-vpc") && ibm_is_virtual_endpoint_gateway.tagging[0].resource_group == "rg-1" && contains(ibm_is_security_group.vpe[0].tags, "project:vsphere-2-vpc") && startswith(ibm_is_security_group.vpe[0].name, "v2v-")
    error_message = "the gateway and its group are named, grouped and tagged like everything else"
  }
  assert {
    condition     = ibm_is_virtual_endpoint_gateway.tagging[0].ips[0].subnet == "subnet-1" && contains(ibm_is_virtual_endpoint_gateway.tagging[0].security_groups, "sg-vpe")
    error_message = "the gateway takes an address in the control subnet and its own security group"
  }
  assert {
    condition     = ibm_is_security_group_rule.vpe_in[0].direction == "inbound" && ibm_is_security_group_rule.vpe_in[0].remote == "sg-1" && ibm_is_security_group_rule.vpe_in[0].protocol == "tcp" && ibm_is_security_group_rule.vpe_in[0].port_min == 443 && ibm_is_security_group_rule.vpe_in[0].port_max == 443
    error_message = "the gateway's group admits tcp 443 from the control VSI's group only"
  }
  assert {
    condition     = length([for l in output.untagged_resources : l if strcontains(l, "endpoint_gateway_ip")]) == 1 && length([for l in output.untagged_resources : l if strcontains(l, "v2v-vpe-sg")]) == 1
    error_message = "the gateway's reserved address and its group's rule go in the untagged list"
  }
}

run "private_only_tagging_endpoint_can_be_left_out" {
  command = plan
  variables {
    private_only            = true
    create_tagging_endpoint = false
  }
  assert {
    condition     = length(ibm_is_virtual_endpoint_gateway.tagging) == 0
    error_message = "a VPC that already has a Global Tagging gateway must be able to skip this one"
  }
}

run "the_control_vsi_gets_the_tagging_check" {
  command = plan
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "path: /usr/local/sbin/v2v-check-tagging\n")
    error_message = "first boot runs v2v-check-tagging, so it must be installed"
  }
}

run "the_module_tags_become_v2vds_default_tags" {
  command = plan
  variables {
    tags = ["project:vsphere-2-vpc", "owner:ops"]
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_DEFAULT_TAGS=project:vsphere-2-vpc,owner:ops\n")
    error_message = "moves started from the web page must carry the module's tags by default"
  }
}

run "no_module_tags_no_default_tags" {
  command = plan
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "V2V_DEFAULT_TAGS")
    error_message = "without tags v2vd gets no default tags"
  }
}

# --- Several sources (spec 3.10) -----------------------------------------------------------------------------

run "no_sources_no_sources_file" {
  command = plan
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "V2V_SOURCES_FILE") && !strcontains(ibm_is_instance.control.user_data, "v2vd-sources")
    error_message = "with no sources there is no sources file and no V2V_SOURCES_FILE line"
  }
  assert {
    condition     = output.sources_credentials_commands == []
    error_message = "with no sources there are no source credentials commands"
  }
}

run "sources_render_a_file_and_name_it_in_the_settings" {
  command = plan
  variables {
    sources = [
      { name = "london-vc", kind = "vcenter", url = "https://vc-london.example.com/sdk", thumbprint = "AB:CD", default = true },
      { name = "paris-vc", kind = "vcenter", url = "https://vc-paris.example.com/sdk", thumbprint = "12:34", ip = "10.40.0.7" },
      { name = "paris-vbr", kind = "vbr", url = "https://10.40.0.20:9419", ca_pem = "-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----" },
      { name = "hv-1", kind = "hyperv", url = "https://hv.example.com:5986/wsman", share = "\\\\hv.example.com\\VMShare", insecure_tls = true, smb_no_encryption = true },
      { name = "ocp-1", kind = "ocpv", url = "https://api.sno.example.com:6443", insecure_tls = true },
    ]
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_SOURCES_FILE=/etc/v2vd-sources.yaml")
    error_message = "the settings must name the sources file"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "path: /etc/v2vd-sources.tf.yaml") && strcontains(ibm_is_instance.control.user_data, "london-vc") && strcontains(ibm_is_instance.control.user_data, "vc-paris.example.com") && strcontains(ibm_is_instance.control.user_data, "AB:CD") && strcontains(ibm_is_instance.control.user_data, "caPem") && strcontains(ibm_is_instance.control.user_data, "insecureTls") && strcontains(ibm_is_instance.control.user_data, "smbNoEncryption")
    error_message = "the sources file must be written to the control VSI with the field names v2vd reads"
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "vc-paris.example.com 10.40.0.7")
    error_message = "a source's ip must pin the host name of its url"
  }
}

run "the_sources_file_has_the_names_v2vd_reads" {
  command = plan
  variables {
    sources = [{ name = "paris-vc", kind = "vcenter", url = "https://vc-paris.example.com/sdk", thumbprint = "12:34", default = true }]
  }
  assert {
    condition     = yamldecode(output.sources_file).sources[0].name == "paris-vc" && yamldecode(output.sources_file).sources[0].default == true && !contains(keys(yamldecode(output.sources_file).sources[0]), "ip") && !contains(keys(yamldecode(output.sources_file).sources[0]), "caPem")
    error_message = "only the settings that are set are written, under the names in the sources file format"
  }
}

run "a_source_alone_is_enough" {
  command = plan
  variables {
    vbr_url = ""
    sources = [{ name = "london-vc", kind = "vcenter", url = "https://vc-london.example.com/sdk", thumbprint = "AB:CD" }]
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "V2V_SOURCES_FILE")
    error_message = "a source in sources counts as a source"
  }
}

run "legacy_variables_and_sources_work_together" {
  command = plan
  variables {
    vcenter_url        = "https://vc.lab.example/sdk"
    vcenter_thumbprint = "AA:BB"
    sources            = [{ name = "paris-vc", kind = "vcenter", url = "https://vc-paris.example.com/sdk", thumbprint = "12:34" }]
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "GOVC_URL=https://vc.lab.example/sdk") && strcontains(ibm_is_instance.control.user_data, "V2V_SOURCES_FILE")
    error_message = "the legacy variables and the sources file are both written"
  }
}

run "refuses_an_unknown_kind" {
  command = plan
  variables {
    sources = [{ name = "x", kind = "openstack", url = "https://x.example.com" }]
  }
  expect_failures = [var.sources]
}

run "refuses_an_invalid_name" {
  command = plan
  variables {
    sources = [{ name = "Paris_VC", kind = "ocpv", url = "https://x.example.com", insecure_tls = true }]
  }
  expect_failures = [var.sources]
}

run "refuses_a_name_used_twice" {
  command = plan
  variables {
    sources = [
      { name = "dup", kind = "ocpv", url = "https://a.example.com", insecure_tls = true },
      { name = "dup", kind = "vbr", url = "https://b.example.com", insecure_tls = true },
    ]
  }
  expect_failures = [var.sources]
}

run "refuses_a_reserved_name" {
  command = plan
  variables {
    sources = [{ name = "vcenter", kind = "vcenter", url = "https://x.example.com/sdk", thumbprint = "AA:BB" }]
  }
  expect_failures = [var.sources]
}

run "refuses_a_vcenter_source_without_thumbprint" {
  command = plan
  variables {
    sources = [{ name = "paris-vc", kind = "vcenter", url = "https://x.example.com/sdk" }]
  }
  expect_failures = [var.sources]
}

run "refuses_ca_pem_and_insecure_tls_together_in_a_source" {
  command = plan
  variables {
    sources = [{ name = "paris-vbr", kind = "vbr", url = "https://x.example.com:9419", ca_pem = "pem", insecure_tls = true }]
  }
  expect_failures = [var.sources]
}

run "refuses_a_hyperv_source_without_a_share" {
  command = plan
  variables {
    sources = [{ name = "hv-1", kind = "hyperv", url = "https://hv.example.com:5986/wsman", insecure_tls = true }]
  }
  expect_failures = [var.sources]
}

run "refuses_two_defaults_of_one_kind" {
  command = plan
  variables {
    sources = [
      { name = "a-vc", kind = "vcenter", url = "https://a.example.com/sdk", thumbprint = "AA:BB", default = true },
      { name = "b-vc", kind = "vcenter", url = "https://b.example.com/sdk", thumbprint = "CC:DD", default = true },
    ]
  }
  expect_failures = [var.sources]
}

run "accepts_one_default_for_each_of_two_kinds" {
  command = plan
  variables {
    sources = [
      { name = "a-vc", kind = "vcenter", url = "https://a.example.com/sdk", thumbprint = "AA:BB", default = true },
      { name = "a-vbr", kind = "vbr", url = "https://a.example.com:9419", insecure_tls = true, default = true },
    ]
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "a-vbr")
    error_message = "one default per kind is allowed"
  }
}

run "refuses_a_source_address_without_https" {
  command = plan
  variables {
    sources = [{ name = "x", kind = "ocpv", url = "http://x.example.com", insecure_tls = true }]
  }
  expect_failures = [var.sources]
}

run "refuses_a_source_address_with_a_login" {
  command = plan
  variables {
    sources = [{ name = "x", kind = "vbr", url = "https://admin:pw@x.example.com:9419", insecure_tls = true }]
  }
  expect_failures = [var.sources]
}

run "refuses_a_source_ip_that_is_not_ipv4" {
  command = plan
  variables {
    sources = [{ name = "paris-vc", kind = "vcenter", url = "https://x.example.com/sdk", thumbprint = "AA:BB", ip = "nope" }]
  }
  expect_failures = [var.sources]
}

run "refuses_an_ip_on_a_source_that_is_not_a_vcenter" {
  command = plan
  variables {
    sources = [{ name = "x", kind = "vbr", url = "https://x.example.com:9419", insecure_tls = true, ip = "10.0.0.1" }]
  }
  expect_failures = [var.sources]
}

run "refuses_one_host_name_pinned_to_two_addresses_by_two_sources" {
  command = plan
  variables {
    sources = [
      { name = "a-vc", kind = "vcenter", url = "https://vc.example.com/sdk", thumbprint = "AA:BB", ip = "10.0.0.1" },
      { name = "b-vc", kind = "vcenter", url = "https://vc.example.com/sdk", thumbprint = "CC:DD", ip = "10.0.0.2" },
    ]
  }
  expect_failures = [ibm_is_instance.control]
}

run "refuses_a_source_pin_that_differs_from_vcenter_ip" {
  command = plan
  variables {
    vcenter_url        = "https://vc.example.com/sdk"
    vcenter_thumbprint = "AA:BB"
    vcenter_ip         = "10.0.0.1"
    sources            = [{ name = "b-vc", kind = "vcenter", url = "https://vc.example.com/sdk", thumbprint = "CC:DD", ip = "10.0.0.2" }]
  }
  expect_failures = [ibm_is_instance.control]
}

run "one_host_name_with_one_address_twice_is_one_pin" {
  command = plan
  variables {
    sources = [
      { name = "a-vc", kind = "vcenter", url = "https://vc.example.com/sdk", thumbprint = "AA:BB", ip = "10.0.0.1" },
      { name = "b-vc", kind = "vcenter", url = "https://vc.example.com:443/sdk", thumbprint = "CC:DD", ip = "10.0.0.1" },
    ]
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "vc.example.com 10.0.0.1")
    error_message = "the same pin twice is allowed and written once"
  }
}

run "next_steps_and_the_output_list_each_source_login_still_to_set" {
  command = plan
  variables {
    sources = [
      { name = "paris-vc", kind = "vcenter", url = "https://vc-paris.example.com/sdk", thumbprint = "12:34" },
      { name = "ocp-1", kind = "ocpv", url = "https://api.sno.example.com:6443", insecure_tls = true },
    ]
  }
  assert {
    condition     = length(output.sources_credentials_commands) == 2 && strcontains(output.sources_credentials_commands[0], "sudo v2v-set-credentials vcenter --source paris-vc") && strcontains(output.sources_credentials_commands[1], "sudo v2v-set-credentials ocpv --source ocp-1") && strcontains(output.sources_credentials_commands[0], "ubuntu@10.250.0.9")
    error_message = "the output must list one v2v-set-credentials command with --source for each source"
  }
  assert {
    condition     = strcontains(output.next_steps, "v2v-set-credentials vcenter --source paris-vc") && strcontains(output.next_steps, "v2v-set-credentials ocpv --source ocp-1")
    error_message = "next_steps must show the same commands"
  }
}

run "no_source_secret_or_login_reaches_the_user_data" {
  command = plan
  variables {
    sources = [{ name = "paris-vc", kind = "vcenter", url = "https://vc-paris.example.com/sdk", thumbprint = "12:34" }]
  }
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "V2V_SRC_") && !strcontains(ibm_is_instance.control.user_data, "PASSWORD")
    error_message = "no source login may be in the user data"
  }
}

run "first_boot_puts_the_sources_file_on_the_data_volume" {
  command = plan
  assert {
    condition     = strcontains(file("scripts/v2v-first-boot.sh"), "/var/lib/v2vd/etc/sources.yaml") && strcontains(file("scripts/v2v-first-boot.sh"), "/etc/v2vd-sources.yaml") && strcontains(ibm_is_instance.control.user_data, base64encode(file("scripts/v2v-first-boot.sh")))
    error_message = "first boot must keep the sources file beside the env file on the data volume and link it from /etc"
  }
}

# --- Classic source ---------------------------------------------------------------------------------------------
# Its API key is a login, so it is not here: v2v-set-credentials classic gives it.

run "no_classic_line_by_default" {
  command = plan
  assert {
    condition     = !strcontains(ibm_is_instance.control.user_data, "CLASSIC_")
    error_message = "an unset Classic source must leave no line in the settings"
  }
}

run "a_classic_source_alone_is_a_source_and_allows_rescue_by_default" {
  command = plan
  variables {
    vbr_url        = ""
    classic_source = true
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "CLASSIC_ALLOW_RESCUE=true") && !strcontains(ibm_is_instance.control.user_data, "CLASSIC_API_KEY")
    error_message = "classic_source must write CLASSIC_ALLOW_RESCUE=true and never the key"
  }
}

run "classic_allow_rescue_false_reaches_the_settings" {
  command = plan
  variables {
    classic_source       = true
    classic_allow_rescue = false
  }
  assert {
    condition     = strcontains(ibm_is_instance.control.user_data, "CLASSIC_ALLOW_RESCUE=false")
    error_message = "classic_allow_rescue = false must reach the settings"
  }
}

run "next_steps_name_the_classic_key_when_the_source_is_set" {
  command = plan
  variables {
    classic_source = true
  }
  assert {
    condition     = strcontains(output.next_steps, "v2v-set-credentials classic")
    error_message = "next_steps must show the classic login when the source is set"
  }
}

run "a_classic_source_in_sources_needs_no_url_and_writes_allow_rescue" {
  command = plan
  variables {
    sources = [
      { name = "acct-a", kind = "classic", allow_rescue = false },
      { name = "acct-b", kind = "classic", url = "https://api.softlayer.com/rest/v3.1", default = true },
    ]
  }
  assert {
    condition     = yamldecode(output.sources_file).sources[0].kind == "classic" && yamldecode(output.sources_file).sources[0].allowRescue == false && !contains(keys(yamldecode(output.sources_file).sources[0]), "url") && !contains(keys(yamldecode(output.sources_file).sources[1]), "allowRescue")
    error_message = "a classic source writes allowRescue only when false and needs no url"
  }
  assert {
    condition     = contains(output.sources_credentials_commands, "ssh -t ubuntu@10.250.0.9 sudo v2v-set-credentials classic --source acct-a")
    error_message = "a classic source gets its own credentials command"
  }
}

run "refuses_a_url_missing_from_a_source_that_is_not_classic" {
  command = plan
  variables {
    sources = [{ name = "hv-1", kind = "ocpv", insecure_tls = true }]
  }
  expect_failures = [var.sources]
}

run "refuses_the_reserved_name_classic" {
  command = plan
  variables {
    sources = [{ name = "classic", kind = "classic" }]
  }
  expect_failures = [var.sources]
}

run "refuses_two_default_classic_sources" {
  command = plan
  variables {
    sources = [
      { name = "acct-a", kind = "classic", default = true },
      { name = "acct-b", kind = "classic", default = true },
    ]
  }
  expect_failures = [var.sources]
}
