# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/outputs.tf; changed: v2v names and outputs, the Transit Gateway connection, next steps for each source.

output "control_vsi_ip" {
  description = "Private address of the control VSI."
  value       = local.control_ip
}

output "v2v_url" {
  description = "Address of the v2vd API (V2V_URL for the v2v command). The certificate is self-signed; compare its fingerprint with the one in the journal."
  value       = "https://${local.control_ip}:8443"
}

output "worker_image_id" {
  description = "The worker image."
  value       = ibm_is_image.worker.id
}

output "worker_image_name" {
  description = "The worker image's name, which v2vd uses as its prebuilt worker image (V2V_WORKER_IMAGE)."
  value       = ibm_is_image.worker.name
}

output "security_group_id" {
  description = "Allow this group on the VBR server's security group on tcp 9419 (the REST API, called by the control VSI), and on each worker's security group on tcp 22 (the control VSI reaches a worker over SSH). iSCSI (tcp 3260 and up) comes from the workers: allow it from the workers' subnet."
  value       = ibm_is_security_group.control.id
}

output "security_group_name" {
  description = "Name of the control VSI's security group. Do not put workers or moved servers in it; allow it by name on a worker's group (tcp 22) instead."
  value       = ibm_is_security_group.control.name
}

output "untagged_resources" {
  description = "Resources the module makes that cannot carry a tag. Record them in the run's resource ledger; the leftover check after destroy must find none."
  value = concat(
    ["subnet_reserved_ip ${ibm_is_subnet_reserved_ip.control.name}"],
    ["trusted_profile ${ibm_iam_trusted_profile.control.name}"],
    ["cos_bucket ${ibm_cos_bucket.install.bucket_name}"],
    ["cos_object ${local.v2vd_key}"],
    local.has_v2v ? ["cos_object ${local.v2v_key}"] : [],
    ["security_group_rule ${ibm_is_security_group.control.name}: inbound ${length(ibm_is_security_group_rule.in_cidr)} tcp, ${length(ibm_is_security_group_rule.in_icmp)} icmp; outbound all"],
    ["security_group_rule ${ibm_is_security_group.build.name}: outbound all"],
    local.make_tagging_endpoint ? ["endpoint_gateway_ip ${var.name_prefix}-tagging-vpe-ip", "security_group_rule ${ibm_is_security_group.vpe[0].name}: inbound tcp 443 from ${ibm_is_security_group.control.name}"] : [],
    var.transit_gateway_name != "" ? ["tg_connection ${var.name_prefix}-vpc"] : [],
  )
}

output "control_vsi_id" {
  value = ibm_is_instance.control.id
}

output "transit_gateway_connection_id" {
  description = "The Transit Gateway connection, or null when transit_gateway_name is not set."
  value       = one(ibm_tg_connection.vpc[*].id)
}

output "sources_file" {
  description = "The sources file the module writes to the control VSI (/etc/v2vd-sources.yaml, on the data volume). Empty when sources is empty. Nothing in it is a secret."
  value       = local.sources_yaml
}

output "sources_credentials_commands" {
  description = "One v2v-set-credentials command for each entry of sources: the login of that source, still to be set on the control VSI. v2vd starts when every source has its login."
  value       = local.source_credential_commands
}

output "next_steps" {
  description = "What to do after apply."
  value       = <<-EOT
    %{~if var.vbr_url != ""~}
    1. On the VBR server's security group, allow ${ibm_is_security_group.control.id} on tcp 9419, and allow iSCSI (tcp 3260-3300) from the workers' subnet or from the same group when workers use it.
    %{~endif~}
    Give v2vd its credentials (they are not in Terraform). v2vd starts when every source you set has its login:
         printf '%s\n' "$IC_API_KEY" | ssh ubuntu@${local.control_ip} sudo v2v-set-credentials ibm
    %{~if var.vcenter_url != ""~}
         ssh -t ubuntu@${local.control_ip} sudo v2v-set-credentials vcenter
    %{~endif~}
    %{~if var.vbr_url != ""~}
         ssh -t ubuntu@${local.control_ip} sudo v2v-set-credentials vbr
    %{~endif~}
    %{~if var.hyperv_url != ""~}
         ssh -t ubuntu@${local.control_ip} sudo v2v-set-credentials hyperv
    %{~endif~}
    %{~if var.ocpv_api_url != ""~}
         ssh -t ubuntu@${local.control_ip} sudo v2v-set-credentials ocpv
    %{~endif~}
    %{~if var.classic_source~}
         ssh -t ubuntu@${local.control_ip} sudo v2v-set-credentials classic
    %{~endif~}
    %{~for cmd in local.source_credential_commands~}
         ${cmd}
    %{~endfor~}
    Read the certificate fingerprint: ssh ubuntu@${local.control_ip} sudo journalctl -u v2vd | grep -i fingerprint
    Point the v2v command at it: export V2V_URL=https://${local.control_ip}:8443
    Workers: the group a plan gives them must allow tcp 22 from ${ibm_is_security_group.control.name} (${ibm_is_security_group.control.id}), so the control VSI can reach them. Do not put workers or moved servers in ${ibm_is_security_group.control.name}: it admits only your operator ranges.
    Resources that cannot carry tags are in the untagged_resources output; add them to the run's resource ledger.
  EOT
}
