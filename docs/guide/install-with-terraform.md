# Install v2vd on a control VSI in VPC with Terraform

Build the two programs, create the control VSI in IBM Cloud VPC with the Terraform module in `deploy/terraform`, give it its logins and point `v2v` at it.

![Terraform creates the control server that runs v2vd. Build the v2v and v2vd programs and write the variables file. terraform apply creates the control server and its security group in your VPC. Give v2vd its logins, then point v2v at it.](images/install-with-terraform.drawio.svg)

[Download the editable diagram](images/install-with-terraform.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. Build the v2v and v2vd programs and write the variables file
2. terraform apply creates the control server and its security group in your VPC
3. Give v2vd its logins, then point v2v at it

The module is used from a checkout of this repository, because it reads `deploy/v2vd.service` and the scripts next to it. It follows the same steps as `deploy/install.sh`, so the control VSI ends up the same either way.

## Terms used in this page

- **VSI:** a virtual server instance in IBM Cloud VPC.
- **Control VSI:** the always-on VSI that runs `v2vd`. It plans each move, creates and deletes the other resources of a move, and keeps the records.
- **Worker image:** the image each move's temporary worker starts from. The module builds it once, with the worker's packages already installed, so a move needs no package source and no internet. `v2vd` is told its name in `V2V_WORKER_IMAGE`.
- **Source:** where a move reads from. A vCenter (vSphere moves), a VBR server (Veeam moves), a Hyper-V host, an OpenShift Virtualization cluster or a Classic account (Classic moves). One `v2vd` can have several; see [several sources](several-sources.md).
- **Trusted profile:** an IBM Cloud IAM identity that the control VSI takes on. It may read one bucket and nothing else, so no API key sits on the VSI.

## Before you begin

You need these in the account. The module reads them and changes none of them.

- A resource group, a VPC and a subnet for the control VSI. Every resource the module makes goes in the resource group, and its name starts with `name_prefix` (default `v2v`).
- An SSH key in the region, and an IBM Cloud Object Storage instance. The module puts one bucket in the instance to carry the programs to the control VSI.
- An access group whose members may use `v2vd`.
- To move to bare metal servers, the roles in [Give the IBM Cloud API key its roles](bare-metal.md#give-the-ibm-cloud-api-key-its-roles) for the API key that you give `v2vd` in Step 5.
- At least one source reachable from the subnet: a vCenter, or a VBR server on TCP port 9419.
- Terraform 1.7 or later, Go, and an IBM Cloud API key for Terraform exported as `IC_API_KEY`.

No login for a source and no API key for `v2vd` is ever a Terraform variable, so none reaches the state file or the plan. You give them after apply (Step 5).

## Step 1: Build the programs

```text
make v2vd v2v-linux
```

This writes `bin/v2vd-linux-amd64` and `bin/v2v-linux-amd64`. Both must be Linux x86-64 files. The module refuses a Mac or arm64 file. `v2v_binary_path` is optional: leave it empty to install only `v2vd`.

## Step 2: Write the variables

Copy `deploy/terraform/terraform.tfvars.example` to `deploy/terraform/terraform.tfvars` (git ignores it) and set the values. Set at least one of `vcenter_url`, `vbr_url`, `hyperv_url`, `ocpv_api_url`, `classic_source` and `sources`.

| Variable | What it controls |
|---|---|
| `vcenter_url`, `vcenter_thumbprint` | The vCenter, and the SHA-256 fingerprint of its certificate. The thumbprint is required with the URL. |
| `vcenter_ip` | An IPv4 address pinned in `/etc/hosts` of the control VSI to the host name in `vcenter_url`, for a VPC that cannot resolve the name. |
| `vbr_url`, `vbr_ca_pem`, `vbr_insecure_tls` | The VBR server, its certificate, or acceptance of any certificate. Set `vbr_ca_pem` or `vbr_insecure_tls`, not both. |
| `hyperv_url`, `hyperv_share`, `hyperv_ca_pem`, `hyperv_insecure_tls`, `hyperv_smb_no_encryption` | A Hyper-V host (`HYPERV_URL`, `HYPERV_SHARE`, `HYPERV_CA_FILE`, `HYPERV_INSECURE_TLS`, `HYPERV_SMB_NO_ENCRYPTION`). `hyperv_share` is required with `hyperv_url`. Set `hyperv_ca_pem` or `hyperv_insecure_tls`, not both. |
| `ocpv_api_url`, `ocpv_ca_pem`, `ocpv_insecure_tls` | An OpenShift Virtualization cluster (`OCPV_API_URL`, `OCPV_CA_FILE`, `OCPV_INSECURE_TLS`). Set `ocpv_ca_pem` or `ocpv_insecure_tls`, not both. |
| `classic_source`, `classic_allow_rescue` | A Classic account (`CLASSIC_ALLOW_RESCUE`). `classic_source = true` makes the control VSI a Classic source, and `classic_allow_rescue = false` forbids `v2vd` from starting a Classic server's rescue system (the default is `true`). The account's API key is not a variable; give it with `v2v-set-credentials classic`. `v2vd` does not start until it is set. |
| `sources` | A list of named sources, to give `v2vd` more than one vCenter, VBR server, Hyper-V host, OpenShift cluster or Classic account. Each entry has `name`, `kind`, `url` (a `classic` entry can leave it out) and the settings of its kind. The module writes them to `/etc/v2vd-sources.yaml` on the data volume and sets `V2V_SOURCES_FILE`. Changing `sources` replaces the control VSI, as changing `vcenter_url` does. See [Add a second vCenter, or another source, to v2vd](several-sources.md). |
| `private_only` | Set when the subnet has no public gateway. The control VSI then pins the Object Storage direct endpoint and the VPC API to their private service addresses, and `v2vd` uses private endpoints. The module also makes a virtual private endpoint gateway for Global Tagging, so the private tagging name resolves and moves can tag what they make. |
| `create_tagging_endpoint` | With `private_only`, set `false` when the VPC already has an endpoint gateway for Global Tagging: a VPC holds one gateway for each target. That gateway's security group must then admit TCP 443 from the control group. |
| `extra_private_pins` | More names to pin with `private_only`, as `name = target`. |
| `transit_gateway_name` | Connects the VPC to an existing Transit Gateway with a connection named `<name_prefix>-vpc`. |
| `tags` | Placed on everything that takes tags, and given to `v2vd` as `V2V_DEFAULT_TAGS`, so the web page's plan form starts with them. Use `["project:vsphere-2-vpc"]`. |

*Table 1. The main Terraform variables.*

## Step 3: Check the module

```text
cd deploy/terraform && terraform init && terraform validate && terraform plan
```

`make tf-test` runs the module's own checks with a mocked provider. It needs Terraform and no IBM Cloud account. `make test` does not run it.

## Step 4: Create the control VSI

```text
terraform apply
```

Apply uploads the programs to a new bucket, creates the trusted profile, the control security group (`<name_prefix>-ctl-sg`) and the build security group (`<name_prefix>-build-sg`), the reserved address, data volume and control VSI, and builds the worker image from a short-lived build VSI. That VSI stays stopped, because the image's source is its boot volume. Read the outputs with `terraform output`. `next_steps` lists what follows.

With `private_only`, apply also creates the endpoint gateway `<name_prefix>-tagging-vpe` for Global Tagging, with an address in the control subnet and its own security group (`<name_prefix>-vpe-sg`), which admits TCP 443 from the control group only. The private tagging name, `tags.private.global-search-tagging.cloud.ibm.com`, resolves in a VPC only through such a gateway. The gateway's target is the same in every region (`ibmcloud is endpoint-gateway-targets` lists it in eu-de and us-south). At first boot the control VSI checks that the name resolves and answers on TCP 443, and writes the result to `/var/log/v2v-install.log`. While the name does not resolve, the check tries for up to two minutes before v2vd is set up. A line starting `check-tagging: WARNING` means moves will leave their resources untagged. A VPC with a custom DNS resolver (DNS Services) answers the gateway's name only when DNS resolution binding is set up for it.

If a source is a VBR server, allow `security_group_id` on the VBR server's security group on TCP port 9419, and allow iSCSI (TCP 3260 to 3300) from the workers' subnet.

### The security groups

- **Control group** (`<name_prefix>-ctl-sg`): admits SSH (22), the API port (8443) and ping, only from `allowed_cidrs`. It has no rule that admits its own members and none for workers. Outbound is open, because without `private_only` the IBM Cloud APIs have no fixed addresses.
- **Build group** (`<name_prefix>-build-sg`): the short-lived image build VSI has nothing to serve, so the group has no inbound rule. Outbound is open so the build can fetch packages.
- **Workers and moved servers do not belong in the control group.** The control VSI reaches a worker over SSH, so the group a plan gives the worker must allow TCP 22 from the control group (`security_group_name` or `security_group_id`). A worker never calls the control VSI, and a moved server needs nothing from it.
- **Worker addresses.** A worker never takes an address from the subnet's free pool. Before it creates the worker, `v2vd` reserves an address for it from the top of the subnet's range, skipping every address that VPC holds and every address that a saved plan, a batch entry that has not finished or a running move keeps for its server. `v2vd` deletes that reservation when it deletes the worker. Set `worker_subnet_name` to place all workers in one subnet of their own, in the same VPC and zone as the target subnets; the worker security group rule then has to cover that subnet. Left empty, a worker goes into the subnet of the server being moved.
- **When a plan names no worker security group, the worker takes the moved server's security groups.** Those groups must then allow TCP 22 from the control group for as long as the move runs, or the control VSI cannot reach the worker and the move fails. Either name a worker group in the plan, or add that rule to the moved server's group.

### Resources that cannot carry tags

The module tags everything that takes a tag with `tags`. These cannot carry one, so record each in the run's resource ledger. The `untagged_resources` output lists them with their names.

- the reserved address (`<name_prefix>-ctl-ip`)
- the trusted profile (`<name_prefix>-ctl-profile`)
- the install bucket and each object in it (`v2vd-<sha12>`, and `v2v-<sha12>` when `v2v_binary_path` is set)
- the rules of the security groups
- the endpoint gateway's reserved address (`<name_prefix>-tagging-vpe-ip`), with `private_only`
- the Transit Gateway connection (`<name_prefix>-vpc`), when `transit_gateway_name` is set

## Step 5: Give `v2vd` its logins

`v2v-set-credentials` on the control VSI reads each value from standard input, writes it to the data volume with mode 0600 and never prints it. It starts `v2vd` only when every source you set has its login, because `v2vd` refuses to start with a source URL and no login.

```text
printf '%s\n' "$IC_API_KEY" | ssh ubuntu@<control_vsi_ip> sudo v2v-set-credentials ibm
ssh -t ubuntu@<control_vsi_ip> sudo v2v-set-credentials vcenter
ssh -t ubuntu@<control_vsi_ip> sudo v2v-set-credentials vbr
ssh -t ubuntu@<control_vsi_ip> sudo v2v-set-credentials hyperv
ssh -t ubuntu@<control_vsi_ip> sudo v2v-set-credentials ocpv
ssh -t ubuntu@<control_vsi_ip> sudo v2v-set-credentials classic
```

Run each command only for the sources you set. For each entry of `sources`, run the command that `terraform output sources_credentials_commands` prints, which has `--source <name>`. For a Hyper-V host run `hyperv` (user name, then password); for an OpenShift Virtualization cluster run `ocpv` (the service account token); for a Classic account run `classic` (the account's IBM Cloud API key). Terraform takes none of these logins, because a variable reaches the state file. The `vcenter`, `vbr` and `hyperv` commands each ask for a user name and then a password, hidden; `ocpv` asks for the token, hidden; `classic` asks for the API key, hidden. The key is saved in `CLASSIC_API_KEY` on the data volume, so it survives a replacement of the control VSI, and `v2vd` is reloaded without stopping moves.

When a sources file (`V2V_SOURCES_FILE`) gives `v2vd` more than one source of a kind, name the source: `sudo v2v-set-credentials vcenter --source paris-vc` writes `V2V_SRC_PARIS_VC_USERNAME` and `V2V_SRC_PARIS_VC_PASSWORD` (`V2V_SRC_<NAME>_TOKEN` for `ocpv` and `classic`). Without `--source`, the command stops, lists the names of that kind and changes nothing. With one source of the kind, `--source` is not needed. The source made from the `GOVC_*`, `VBR_*`, `HYPERV_*`, `OCPV_*` or `CLASSIC_*` variables is named after its kind, such as `--source vcenter`. `v2vd` does not start until every source in the file has its login, and a replacement of the control VSI keeps these logins on the data volume, as it keeps the others.

## Step 6: Point `v2v` at it

Read the certificate fingerprint from the journal, then set `V2V_URL` to the `v2v_url` output.

```text
ssh ubuntu@<control_vsi_ip> sudo journalctl -u v2vd | grep -i fingerprint
export V2V_URL=https://<control_vsi_ip>:8443
```

In a plan, give workers a security group that allows TCP 22 from the control group, as the section on security groups says.

## Upgrade

A new `v2vd_binary_path` or `v2v_binary_path` file, a change to `sources` or to any `vcenter_*`, `vbr_*`, `hyperv_*`, `ocpv_*` or `classic_*` variable, or any change to the scripts or to `deploy/v2vd.service`, changes the control VSI's user data, so `terraform apply` replaces the control VSI. The replacement keeps its address and its data volume, and so the records and logins. **Apply an upgrade only when no cold or Veeam move is running.** A replacement stops `v2vd`, and a cold or Veeam move is not resumed after that. Run `v2v move list` first.

## Next steps

- [Add a second vCenter, or another source, to v2vd](several-sources.md).
- [Remove v2vd with Terraform](remove-with-terraform.md).
- [Look up the settings of v2vd](settings.md).
