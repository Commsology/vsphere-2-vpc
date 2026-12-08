# Set up v2vd to move IBM Cloud Classic servers to VPC

Build the VPC, Transit Gateway path, logins and control server that run v2vd, so v2v can plan and move Classic servers to IBM Cloud VPC.

![The control server in VPC reaches Classic over a Transit Gateway. The Transit Gateway connects the VPC to Classic over the private network. The control server in the VPC subnet runs v2vd. Windows moves export an image to Object Storage. Members of the access group sign in to v2vd with an API key.](images/setup-v2vd-for-classic-moves.drawio.svg)

[Download the editable diagram](images/setup-v2vd-for-classic-moves.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. The Transit Gateway connects the VPC to Classic over the private network
2. The control server in the VPC subnet runs v2vd
3. Windows moves export an image to Object Storage
4. Members of the access group sign in to v2vd with an API key

Time: 1 hour, most of it the Terraform apply.

By the end you have a control server in a VPC that runs `v2vd` with a Classic source, a way to sign in to it, a route from it to your Classic servers, and the Object Storage settings that a Windows Classic move needs. The two tutorials, [Move a Classic virtual server to IBM Cloud VPC with v2v](tutorial-classic-vsi.md) and [Move a Windows Classic server to IBM Cloud VPC with v2v](tutorial-classic-windows-vsi.md), start from this state.

## Terms used in this page

- **Control server:** the always-on VPC virtual server (a virtual server instance, VSI) that runs `v2vd`. Other pages call it the control VSI. It plans each move, creates and deletes the other resources of a move, and keeps the move records.
- **v2vd:** the server program that plans and runs moves. It listens on TCP port 8443 and serves the web interface and the API.
- **v2v:** the command that talks to `v2vd`. A move started with `v2v` or in the web interface is the same move.
- **Cold move:** a move that copies the disks of a server that is stopped for the whole copy. A cold move that is running is not resumed when `v2vd` stops.
- **Classic source:** the connection that `v2vd` holds to the Classic API of your account. Without it, a plan for a Classic server is refused.
- **Transit Gateway:** an IBM Cloud service that connects VPCs and Classic infrastructure over the private network. The control server reaches the Classic servers, and a worker reaches a Classic server's disks, through it.
- **Address prefix:** a range of addresses that a VPC owns in one zone. A subnet is cut from a prefix. The Transit Gateway advertises the prefix to Classic.
- **Access group:** an IBM Cloud IAM group. `v2vd` lets a person sign in only when their API key belongs to a user, or a service ID, that is a member of the access group named in its `V2V_ACCESS_GROUP_ID` setting.
- **Service ID:** an IBM Cloud IAM identity for a program or a person's tool, not a person. It owns API keys and can be a member of an access group.
- **Worker image:** the image that each move's temporary worker starts from. The Terraform module builds it once, with the worker's packages installed, so a move needs no package source and no internet.
- **Object Storage instance:** an IBM Cloud Object Storage service instance. A Windows Classic move exports the Classic image into a bucket that `v2vd` makes in this instance, and deletes the bucket when the move ends.
- **Certificate fingerprint:** the SHA-256 value of the certificate that `v2vd` serves. `v2v` compares it with the certificate it receives, so it can trust a self-signed certificate.

## Before you begin

- A computer with Linux or macOS, with `git`, Go, `make`, `ssh`, `ssh-keygen`, Terraform 1.7 or later, and the IBM Cloud CLI. Clone the repository once: `git clone https://github.com/commsology/vsphere-2-vpc` and run the `make` and `terraform` commands in this page from its folder.
- The IBM Cloud CLI plug-ins `vpc-infrastructure`, `tg` (Transit Gateway), `sl` (Classic infrastructure) and `cloud-object-storage`. Install each one with `ibmcloud plugin install`, for example `ibmcloud plugin install vpc-infrastructure`.
- An existing resource group for everything in this page. This page uses `vsphere-2-vpc-rg`, the region `eu-de` and the zone `eu-de-3`.
- A Transit Gateway in the region that already has a Classic connection. This page uses `tgw-de`. List the gateways and their ids with `ibmcloud tg gateways`; the `GatewayID` field is the `<gateway id>` that Step 2 uses.
- An IBM Cloud API key of a user who can create the resources in this page. Log in with it and set the region and the resource group. Every `ibmcloud` command in this page needs this login:

```sh
ibmcloud login --apikey @<API key file> -r eu-de -g vsphere-2-vpc-rg
```

`<API key file>` is a file that holds the key, or the JSON file that `ibmcloud iam api-key-create` writes. The same login serves the `sl` commands:

```sh
ibmcloud target
```

- The Classic servers to move, in the same account. The key that `v2vd` uses for Classic needs, in Classic, the permissions View Hardware Details, OS Reloads and Rescue Kernel, and the permission to power a device off and on, each limited to the servers you move. It never needs Cancel Server ([Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md) lists them).
- An address range for the VPC that is not in the blocks that IBM Cloud keeps for Classic: 10.0.0.0/14, 10.200.0.0/14, 10.198.0.0/15 and 10.254.0.0/16, and that no other connection of the Transit Gateway uses. This page uses `10.250.110.0/24`. List the prefixes that the gateway's connections use with `ibmcloud tg route-reports <gateway id>`, and pick a range none of them holds.

Set these variables in the shell that you use for the commands. The values are the ones this page uses:

```sh
export RG=vsphere-2-vpc-rg
export TAG=project:vsphere-2-vpc
```

## Step 1: Create the VPC, subnets, SSH key and security group

The VPC holds the control server, the workers and the servers that the moves create. A VPC with manual address prefix management takes only the prefix you give it, so the range stays outside the Classic blocks. Create the VPC and its prefix:

```sh
ibmcloud is vpc-create v2v-lab-vpc --address-prefix-management manual --resource-group-name $RG --output json
ibmcloud is vpc-address-prefix-create v2v-lab-prefix v2v-lab-vpc eu-de-3 10.250.110.0/24
```

The second command prints the prefix:

```
ID            r010-00000000-0000-4000-8000-000000000001
Name          v2v-lab-prefix
CIDR block    10.250.110.0/24
Zone          eu-de-3
Has subnets   false
Is default    false
Created       2026-12-05T00:29:19+00:00
```

The control server and the workers reach the IBM Cloud APIs through a public gateway. Create one, then create three subnets that use it: one for the control server and the new servers, one for the image build that Terraform runs, and one for the workers:

```sh
ibmcloud is public-gateway-create v2v-lab-pgw v2v-lab-vpc eu-de-3 --resource-group-name $RG --output json
ibmcloud is subnet-create v2v-lab-subnet v2v-lab-vpc --zone eu-de-3 --ipv4-cidr-block 10.250.110.0/26 --pgw v2v-lab-pgw --resource-group-name $RG
ibmcloud is subnet-create v2v-lab-build v2v-lab-vpc --zone eu-de-3 --ipv4-cidr-block 10.250.110.64/26 --pgw v2v-lab-pgw --resource-group-name $RG
ibmcloud is subnet-create v2v-lab-workers v2v-lab-vpc --zone eu-de-3 --ipv4-cidr-block 10.250.110.128/26 --pgw v2v-lab-pgw --resource-group-name $RG
```

Create an SSH key in the region. A plan puts it on the new server, and a Windows move reads the new Administrator password with its private key. A Windows guest needs an RSA key:

```sh
ssh-keygen -t rsa -b 4096 -N '' -f v2v-lab-key
ibmcloud is key-create v2v-lab-key @v2v-lab-key.pub --resource-group-name $RG
```

Create the security group that a plan gives to the workers and to the new server. It allows SSH and ping from the whole 10.0.0.0/8 private range, which covers the control server, and all outbound traffic:

```sh
ibmcloud is security-group-create v2v-lab-sg v2v-lab-vpc --resource-group-name $RG
ibmcloud is security-group-rule-add v2v-lab-sg inbound tcp --remote 10.0.0.0/8 --port-min 22 --port-max 22
ibmcloud is security-group-rule-add v2v-lab-sg inbound icmp --remote 10.0.0.0/8 --icmp-type 8
ibmcloud is security-group-rule-add v2v-lab-sg outbound all --remote 0.0.0.0/0
```

Each rule command prints the rule, with its direction, protocol, `Local` and `Remote` values.

Tag what takes a tag, so that the resources are easy to find and to delete. The command prints `The tag was attached` for each resource:

```sh
ibmcloud resource tag-attach --tag-names $TAG --resource-name v2v-lab-vpc
```

Run the same command with `--resource-name` set to `v2v-lab-pgw`, `v2v-lab-subnet`, `v2v-lab-build`, `v2v-lab-workers`, `v2v-lab-key` and `v2v-lab-sg`. A prefix and the rules of a security group cannot carry a tag.

## Step 2: Connect the VPC to Classic through the Transit Gateway

The Transit Gateway connects the new VPC to the Classic private network, where the Classic servers have their private addresses. Find the VPC's CRN and the gateway's id, then create the connection:

```sh
ibmcloud is vpc v2v-lab-vpc --output json
ibmcloud tg gateways
ibmcloud tg connection-create <gateway id> --name v2v-lab-vpc --network-id <VPC CRN> --network-type vpc --output json
```

The connection starts as `pending`:

```json
{
    "created_at": "2026-12-05T00:31:50.157Z",
    "id": "00000000-0000-4000-8000-000000000002",
    "name": "v2v-lab-vpc",
    "network_id": "crn:v1:bluemix:public:is:eu-de:a/<account id>::vpc:r010-00000000-0000-4000-8000-000000000003",
    "network_type": "vpc",
    "prefix_filters": null,
    "prefix_filters_default": "permit",
    "status": "pending",
    "tunnels": null
}
```

The gateway advertises the VPC's address prefix to the Classic connection when the connection is attached. Step 7 checks the route from the control server.

The Terraform module in Step 4 can make this connection itself: set `transit_gateway_name` to the gateway's name, and skip the `connection-create` command.

## Step 3: Create the access group and a service ID

`v2vd` refuses to start without an access group, because without one it would be open to the whole account. Create the group and a service ID for the `v2v` command, add the service ID to the group, and create a key for it:

```sh
ibmcloud iam access-group-create v2v-lab-users -d "v2vd users" -o json
ibmcloud iam service-id-create v2v-lab-cli -d "v2v command"
ibmcloud iam access-group-user-add v2v-lab-users --iam-ids iam-ServiceId-<service ID id>
ibmcloud iam service-api-key-create v2v-lab-cli-key v2v-lab-cli --file v2v-lab-cli-key.json
```

The group command prints its id in the `id` field, which starts `AccessGroupId-`; Step 4 needs it. The service ID command prints its `iam_id`, which starts `iam-ServiceId-`; the add command takes it. The key file holds the key in its `apikey` field. The add command ends with:

```
iam-ServiceId-<service ID id> added successfully
```

A service ID works: in the lab the key of a service ID that was a member of the group signed in to the web interface and ran every `v2v` command. A user's own key works the same way when that user is a member of the group. The group needs no IAM policy for sign-in; membership is the whole check. `v2vd` exchanges the key with IBM Cloud IAM at each sign-in and keeps neither the key nor the token.

## Step 4: Build v2vd and create the control server with Terraform

The Terraform module in `deploy/terraform` creates the control server, its data volume, its security groups, the install bucket, a trusted profile that reads that bucket, and the worker image, and sets `V2V_ACCESS_GROUP_ID`, `V2V_WORKER_IMAGE` and `V2V_WORKER_SUBNET` for `v2vd`. [Install v2vd on a control VSI with Terraform](install-with-terraform.md) describes every variable. Run these steps from a checkout of this repository.

Build the two programs for the control server. Both are Linux x86-64 files. Build `v2v` for your own computer too, because Step 6 runs it there; it is written to `bin/v2v`:

```sh
make v2vd v2v-linux
make build
```

The Terraform module needs an Object Storage instance for its install bucket. This page creates one here and uses it again in Step 8. The command asks which deployment to use when the account lists more than one:

```sh
ibmcloud resource service-instance-create v2v-lab-cos cloud-object-storage standard global -g $RG
```

The command ends with the instance's state. The `GUID` of the instance is the `<instance GUID>` that Step 8 needs; read it again with `ibmcloud resource service-instance v2v-lab-cos`:

```
Service instance v2v-lab-cos was created.

Name:                   v2v-lab-cos
Location:               global
State:                  active
Type:                   service_instance
```

The command prompts for a deployment when the account lists two; the lab's choice was not recorded, so pick the one the prompt marks for IAM.

Copy `deploy/terraform/terraform.tfvars.example` to `deploy/terraform/terraform.tfvars` (git ignores it) and set the values. Replace `<workstation address>` with the public address that you sign in from; the control server's security group admits SSH and port 8443 only from the addresses in `allowed_cidrs`. Add `vcenter_url` and `vcenter_thumbprint` only when this `v2vd` also moves vSphere VMs:

```terraform
region              = "eu-de"
resource_group_name = "vsphere-2-vpc-rg"
tags                = ["project:vsphere-2-vpc"]
name_prefix         = "v2v-lab"
vpc_name            = "v2v-lab-vpc"
subnet_name         = "v2v-lab-subnet"
build_subnet_name   = "v2v-lab-build"
worker_subnet_name  = "v2v-lab-workers"
ssh_key_name        = "v2v-lab-key"
allowed_cidrs       = ["<workstation address>/32", "10.250.110.0/24"]
access_group_id     = "AccessGroupId-<id from Step 3>"
cos_instance_name   = "v2v-lab-cos"
v2vd_binary_path    = "<checkout>/bin/v2vd-linux-amd64"
v2v_binary_path     = "<checkout>/bin/v2v-linux-amd64"
classic_source      = true
```

`classic_source = true` makes the control server a Classic source. `v2vd` does not start until the Classic key is set in Step 6. Initialise, check and apply the module. Export the API key for Terraform first, with `export IC_API_KEY=<API key>`:

```sh
cd deploy/terraform
terraform init
terraform plan
terraform apply
```

The plan ends with the count of resources, and the apply ends with the same count:

```
Plan: 22 to add, 0 to change, 0 to destroy.
Apply complete! Resources: 22 added, 0 changed, 0 destroyed.
```

The apply uploads the programs, creates the control server and builds the worker image from a short-lived build server that stays stopped. Read the outputs:

```sh
terraform output
```

The outputs include the control server's private address, the `v2v_url`, the worker image name and the name of the control security group:

```
control_vsi_ip = "10.250.110.4"
security_group_name = "v2v-lab-ctl-sg"
v2v_url = "https://10.250.110.4:8443"
worker_image_name = "v2v-lab-worker-image"
```

The `untagged_resources` output lists what cannot carry a tag: the reserved address, the trusted profile, the install bucket and its objects, and the security group rules. A replacement of the control server by a later `terraform apply` stops `v2vd`, and a cold move that is running is not resumed, so run `v2v move list` first.

## Step 5: Reach the control server from your computer

The control server has a private address only; the commands from Step 6 on use a floating IP, because your computer is outside the VPC. To sign in from your computer, reserve a floating IP on its network interface. List the interface first:

```sh
ibmcloud is instance v2v-lab-ctl
ibmcloud is floating-ip-reserve v2v-lab-fip --nic <network interface id> --in v2v-lab-ctl
```

The control security group admits SSH and port 8443 from `allowed_cidrs`. If your address changes, edit the inbound rules of `v2v-lab-ctl-sg`, or change `allowed_cidrs` and apply again. A replacement of the control server drops the floating IP; attach it again with `ibmcloud is instance-network-interface-floating-ip-add`.

## Step 6: Give v2vd its keys and sign in

`v2vd` uses `IC_API_KEY` to create and delete the servers, workers and volumes of a move, and `CLASSIC_API_KEY` to read the Classic API. Terraform takes neither, because a variable reaches the state file. `v2v-set-credentials` on the control server reads each value from standard input, writes it to the data volume with mode 0600 and never prints it. The lab used one IBM Cloud API key for both. Run the commands from your computer, with the floating IP of Step 5 as `<control server address>` and the private key of Step 1 for `ssh`. `IC_API_KEY` is the key you exported for Terraform:

```sh
printf '%s\n' "$IC_API_KEY" | ssh -i v2v-lab-key ubuntu@<control server address> sudo v2v-set-credentials ibm
printf '%s\n' "$IC_API_KEY" | ssh -i v2v-lab-key ubuntu@<control server address> sudo v2v-set-credentials classic
```

The second command ends with a reload of `v2vd`, which does not stop moves that are running:

```
v2vd.service reloaded; running moves go on
```

The key for `ibm` needs the IAM roles that create VPC resources in the resource group; [Give the IBM Cloud API key its roles](bare-metal.md#give-the-ibm-cloud-api-key-its-roles) lists them for a move to bare metal.

`v2vd` prints the fingerprint of its certificate at each start. Read it from the journal on the control server:

```sh
ssh -i v2v-lab-key ubuntu@<floating IP> sudo journalctl -u v2vd | grep -i fingerprint
```

The line names the fingerprint:

```
v2vd dev serving https on [::]:8443; certificate SHA-256 fingerprint: <certificate fingerprint>
```

`v2vd` keeps its certificate on the data volume, so the fingerprint does not change when Terraform replaces the control server. Open a new shell, so that the Terraform key is gone, and set the address, the fingerprint and the service ID's key for the `v2v` command, then list the sources. Run `v2v` from `bin/v2v` of the checkout:

```sh
export V2V_URL=https://<floating IP>:8443
export V2V_TLS_FINGERPRINT=<certificate fingerprint>
export IC_API_KEY=<API key of the service ID, from v2v-lab-cli-key.json>
v2v sources list
```

The output lists a source of kind `classic` that answered the last reachability check:

```
NAME     KIND     ADDRESS                                   CERTIFICATE  DEFAULT  STATE   REACHABLE
vcenter  vcenter  https://vcenter.example.com               pinned       yes      active  yes
classic  classic  https://api.softlayer.com                 ca           yes      active  yes
```

The `CERTIFICATE` column says how `v2vd` trusts the source: `pinned` for a fingerprint, `ca` for a public authority. The `vcenter` row is the lab's vSphere source; a `v2vd` without `vcenter_url` lists only `classic`.

## Step 7: Check the route to the Classic servers and their recorded password

The Classic source reads a server by its Classic id, and the move reaches the server on its private address through the Transit Gateway. List the Classic servers and their ids:

```sh
ibmcloud sl vs list
```

The table lists each server's id, host name, private address and data centre:

```
id          hostname      domain    cpu   memory   public_ip        private_ip      datacenter   action
160612154   v2v-lab-lin   v2v.lab   2     4096     <public address> 10.215.86.115   fra02
160612158   v2v-lab-win   v2v.lab   2     4096     <public address> 10.215.86.67    fra02
```

The `id` column is the value of `--vm` in a plan. On the control server (`ssh -i v2v-lab-key ubuntu@<control server address>`), check that the Classic server's private address answers. A Linux server answers SSH on port 22, and a Windows server answers remote desktop on port 3389; check the port of your server:

```sh
ping -c 3 <Classic private address>
nc -zv -w 3 <Classic private address> 22
nc -zv -w 3 <Classic private address> 3389
```

The ping gets replies, 1 to 2 milliseconds in the lab, and `nc` reports that the port succeeded. If the ping gets none, the Transit Gateway has not advertised the VPC's prefix to Classic: list the connection's status with `ibmcloud tg connections <gateway id>`.

The rule is that Classic must record a root (Linux) or Administrator (Windows) password for the server, and the key's user must be allowed to see that it does. A plan reads which users have a password recorded, never the password itself. A Classic server whose password is not recorded, or that the key's user may not see, is refused with `classic-no-recorded-password`. List the recorded credentials:

```sh
ibmcloud sl vs credentials <Classic id>
```

The list names a `root` user for a Linux server, or `Administrator` for a Windows server.

## Step 8: Set Object Storage for a Windows Classic move

A Windows Classic server cannot be read from the rescue system. A move captures an image of it and Classic exports the image to a bucket that `v2vd` makes in an Object Storage instance. Two settings on `v2vd` name the instance and the key: `CLASSIC_COS_INSTANCE`, the instance's GUID, and `CLASSIC_COS_API_KEY`, an API key with the Writer role on that instance. A Linux move does not use them. Use a service ID with a Writer policy on that one instance, not a user's key. Create it, its policy and its key:

```sh
ibmcloud iam service-id-create v2v-lab-classic-cos-id -d "Writer on v2v-lab-cos for the Windows Classic image export"
ibmcloud iam service-policy-create v2v-lab-classic-cos-id --roles Writer --service-name cloud-object-storage --service-instance <instance GUID>
ibmcloud iam service-api-key-create v2v-lab-classic-cos-key v2v-lab-classic-cos-id --file classic-cos-key.json
```

The policy command ends with the policy:

```
Service policy is successfully created

Roles:       Writer
Resources:
             Service Name       cloud-object-storage
             Service Instance   <instance GUID>
```

`v2v-set-credentials` has no case for these two settings, so write them to the env file on the control server with `v2v-safe-write`, which keeps every other line and refuses a link. Run the command once for each name, with the value on standard input:

```sh
printf '%s\n' "<instance GUID>" | ssh ubuntu@<control server address> 'read -r K; E=$(readlink /etc/v2vd.env); sudo env V2V_VALUE="$K" python3 /usr/local/sbin/v2v-safe-write set "$E" v2vd CLASSIC_COS_INSTANCE && echo set-ok'
printf '%s\n' "<Writer key>" | ssh ubuntu@<control server address> 'read -r K; E=$(readlink /etc/v2vd.env); sudo env V2V_VALUE="$K" python3 /usr/local/sbin/v2v-safe-write set "$E" v2vd CLASSIC_COS_API_KEY && echo set-ok'
```

Each command prints `set-ok`. A reload of `v2vd` re-reads only the source settings, so these two settings need a restart. A restart cancels cold moves that are running, so run `v2v move list` first and restart only when none is running:

```sh
ssh ubuntu@<control server address> 'sudo systemctl restart v2vd; sleep 6; systemctl is-active v2vd'
```

The command prints `active`.

## Step 9: Allow the control server to reach the new Windows server

A Windows move ends with a step that waits until the new server answers, from the control server, on TCP 3389 (remote desktop) or TCP 5985 (WinRM). The security group that the plan gives to the new server must allow one of them from the control server, or that step waits. The tool does not read the group's rules. Add the rules to `v2v-lab-sg`, from the subnet of the control server:

```sh
ibmcloud is security-group-rule-add v2v-lab-sg inbound tcp --port-min 3389 --port-max 3389 --remote 10.250.110.0/24
ibmcloud is security-group-rule-add v2v-lab-sg inbound tcp --port-min 5985 --port-max 5985 --remote 10.250.110.0/24
```

Each command prints the rule:

```
Direction              inbound
IP version             ipv4
Protocol               tcp
Min destination port   5985
Local                  0.0.0.0/0
Remote                 10.250.110.0/24
```

A Linux move needs only the SSH rule from Step 1. The workers belong in `v2v-lab-sg`, not in the control group `v2v-lab-ctl-sg`, which admits only the addresses in `allowed_cidrs`.

## Next steps

Remove what you made when you no longer move servers. Release the floating IP first, because it is attached to a Terraform resource (`ibmcloud is floating-ip-release v2v-lab-fip`). Then remove the Terraform resources, from `deploy/terraform` ([Remove v2vd with Terraform](remove-with-terraform.md)):

```sh
terraform destroy
```

Then delete what the commands in this page made, in this order, because each resource blocks the removal of the ones it holds: the Transit Gateway connection (`ibmcloud tg connection-delete <gateway id> <connection id>`; skip it if Terraform made it), the security group, the three subnets, the public gateway, the SSH key and the VPC (`ibmcloud is security-group-delete`, `subnet-delete`, `public-gateway-delete`, `key-delete` and `vpc-delete`), the two service IDs and their keys (`ibmcloud iam service-id-delete`), the access group (`ibmcloud iam access-group-delete`) and the Object Storage instance (`ibmcloud resource service-instance-delete v2v-lab-cos`). Delete the local files `v2v-lab-key`, `v2v-lab-key.pub`, `v2v-lab-cli-key.json` and `classic-cos-key.json`. The Object Storage instance can only be deleted when its buckets are gone, and Terraform's destroy removes the install bucket. List with `ibmcloud resource search 'tags:"project:vsphere-2-vpc"'` to check that nothing remains. Classic servers are not touched.

## Where to go next

Move a server:

- [Move a Classic virtual server to IBM Cloud VPC with v2v](tutorial-classic-vsi.md)
- [Move a Windows Classic server to IBM Cloud VPC with v2v](tutorial-classic-windows-vsi.md)
- [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md)
