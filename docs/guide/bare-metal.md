# Move a VM to an IBM Cloud VPC bare metal server with v2v

Choose a bare metal server as the target of a vSphere, OVA, Hyper-V or OpenShift Virtualization move, set its IAM roles, and plan the move.

![A move to a bare metal server writes the guest onto its local drives. The worker reads each disk from the source. The worker writes the disks onto the bare metal server's drives. The control server plans, orders the server and starts it from the drives.](images/bare-metal.drawio.svg)

[Download the editable diagram](images/bare-metal.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. The worker reads each disk from the source
2. The worker writes the disks onto the bare metal server's drives
- The control server plans, orders the server and starts it from the drives

A bare metal server for VPC is a whole physical server with local drives. A move to bare metal copies the guest onto the server's own drives instead of onto Block Storage volumes. Only vSphere VMs, OVA files, Hyper-V VMs and OpenShift Virtualization VMs can move to bare metal, and every source except vSphere moves cold only. For an OVA file the worker downloads the file and writes each disk onto a drive, every byte of it, so none of the image the server was ordered with is left under the guest. A Hyper-V VM is read from the Hyper-V host over SMB and written the same way, whole. An OpenShift Virtualization VM is downloaded from the cluster's export of the VM and written the same way, whole. Veeam backups cannot move to bare metal yet: they are refused with `bm-source-not-vsphere`, which lists the sources that can. Windows guests cannot move to bare metal either, and are refused in the plan check.

## Terms used in this page

- **Bare metal server:** a dedicated physical server in a VPC subnet. It has local drives and no Block Storage.
- **Profile:** the size of the server, for example `mx3-metal-16x128`. The profile sets the cores, the memory and the drives.
- **Secondary drive:** a local drive other than the boot drive. Only the profiles whose names carry a `d` have them, for example `mx3d-metal-16x128`.
- **Serial console:** a text session to the server's management controller. It is the only console that shows a bare metal server's boot.
- **Reinitialize:** the IBM Cloud action that reinstalls a bare metal server's image on its boot drive.

## Before you begin

You need the setup from [Install v2vd on a control VSI with Terraform](install-with-terraform.md) and a vSphere source, an OVA file, a Hyper-V host or an OpenShift cluster.

### Give the IBM Cloud API key its roles

`v2vd` uses the API key that you give it in Step 5 of the install page. Terraform does not grant access, so these roles are assigned to the owner of that API key, or to an access group that the owner belongs to, in IBM Cloud IAM.

IBM's list of roles and actions for the Bare Metal Server for VPC service (service name `is.bare-metal-server`) says ([IAM roles and actions](https://cloud.ibm.com/docs/iam?topic=iam-iam-service-roles-actions)):

| Action of the move | What it needs | Role |
|---|---|---|
| Order a server | `is.bare-metal-server.bare-metal-server.create` | Editor |
| Reinitialize a server | `is.bare-metal-server.initialization.update` | Editor |
| Stop and restart a server | `is.bare-metal-server.bare-metal-server.operate` | Editor (Operator also has it) |
| Delete a server | `is.bare-metal-server.bare-metal-server.delete` | Editor |
| Read the serial console | `is.bare-metal-server.bare-metal-server.console` | Bare Metal Console Admin, a separate service role that Editor does not include |

*Table 1. Roles that the Bare Metal Server for VPC service maps to each action.*

Assign Editor and Bare Metal Console Admin on the Bare Metal Server for VPC service, scoped to the resource group of the moves. The move also needs the roles that a virtual server move already needs for the subnet, the reserved address, security groups and SSH keys.

## What a user must know before choosing bare metal

- **Billing runs by the hour from the order to the deletion, stopped or not.** The smallest profile in eu-de costs USD 2.50 an hour. The plan shows the hourly price of the chosen profile and of the licence line, read from the Global Catalog. If the catalog cannot be read, the plan says the price is unknown and does not refuse.
- **A warm move bills the server for the whole copy period.** The server is ordered at the first copy and the worker writes every copy pass onto its drives. At USD 2.50 an hour, the smallest profile costs about USD 60 a day or USD 420 a week.
- **Local drives are unmanaged.** They have no replication beyond the boot drive's own mirror, no VPC snapshots and no Backup for VPC ([IBM](https://cloud.ibm.com/docs/vpc?topic=vpc-about-bare-metal-servers)). Plan backups for the guest.
- **There is no Block Storage.** A guest with data disks needs a profile with secondary drives, one drive for each disk. A 50 GB data disk occupies a 7,680 GB drive.
- **Capacity is per zone and runs out.** The subnet is in one zone, so the profile decides the zone of the whole subnet. `mx3-metal-16x128` had capacity in `eu-de-1` and `eu-de-2` and not in `eu-de-3`, and an order in `eu-de-2` failed with `cannot_start_capacity` within five minutes. The plan lists the profiles that have capacity in the subnet's zone.
- **The partitions keep the source's sizes** on the much larger drive. They grow only if the guest grows them itself. The Debian cloud image did.
- **The serial console is the only console.** It is on `ttyS1`. The VNC console shows the management controller's web page, not the host's screen.
- **An account may hold 25 bare metal servers.** The limit is counted for a whole batch before any entry starts.
- **Only some guests are allowed.** A guest system and version is allowed only when a bare metal move of it has booted. RHEL 8 and Rocky 8 are refused.

## Step 1: Make a plan for a bare metal target

```sh
v2v plan --vm <name> --subnet <id> --target bare-metal --profile mx3-metal-16x128 --nic-driver same-kernel --keep-failed-hours 2 -o plan.yaml
```

Without `--profile`, the plan is refused and lists the profiles with capacity in the subnet's zone, with their cores, memory, drives and price per hour. The options are:

- `--nic-driver` says what the tool may do when the guest's kernel has no driver for the server's network card: `same-kernel` (the default) installs the driver package for the same kernel, `newer-kernel` may install a newer kernel, and `refuse` stops the move.
- `--keep-failed-hours` is how long a server that failed is kept for diagnosis before the tool deletes it. The default is 2, the most is 24, and 0 deletes it at once.
- `--bm-drive <disk>=<drive>` puts a source disk on a drive you choose instead of the one the plan proposes. `<disk>` is the source disk's name, or its device key for a vSphere VM. Drive 0 is the boot drive. Repeat it for more disks.

`--nic-driver`, `--keep-failed-hours` and `--bm-drive` are refused with `bm-block-on-vsi-target` unless `--target bare-metal` is given. `--target vsi` is the default and plans a virtual server.

In the web interface, **Plan a move** offers the same choices. See [Plan and watch a VM move in the v2vd web interface](web-interface.md).

## Plan a Hyper-V VM move

```sh
v2v plan --source hyperv --vm <name> --subnet <id> --target bare-metal --profile mx3d-metal-16x128 --stop-source -o plan.yaml
```

A Hyper-V move to bare metal is always cold. The order of the move is:

1. The tool checks the VM and the plan. The VM keeps running.
2. It orders the server (or reinitializes the one you named), starts it from memory and attaches its drives to the worker. This takes 10 to 19 minutes for a new server.
3. Only then does it shut the VM down (needs `--stop-source` for a running VM), and the worker copies each disk onto its drive, every byte of it.
4. The tool converts the guest for the physical server, restarts the server and confirms that it answers.

The server comes before the shutdown because the server bills from its order. Ordering it first keeps the VM running while you wait for the server, so the VM is off only for the copy. Add `--stop-source` to let the tool shut a running VM down, and `--allow-turn-off` to let it turn the VM off if the guest has not shut down in time.

A generation 1 VM boots by BIOS and is refused when the plan is made (`bm-no-efi-partition`), because a bare metal server starts only a guest that boots by EFI. A VM with checkpoints, and a Windows guest, are refused as they are for any target. A stopped VM reports no guest to the host, so give `--stock-image` with the IBM image of the guest's system (it is also the image the server is ordered with).

If the move fails before the server restarts, the server is deleted and the tool starts the VM again, if the tool shut it down. If it fails at the restart or confirm step, the server is stopped and kept, and the VM is started again. After a success the VM stays off. See [Find out why a move failed in v2v and what to do next](failed-move.md).

## Plan an OpenShift Virtualization VM move

```sh
v2v plan --source ocpv --namespace <namespace> --vm <name> --subnet <id> --target bare-metal --profile mx3d-metal-16x128 --stop-source -o plan.yaml
```

An OpenShift Virtualization move to bare metal is always cold. The order of the move is the Hyper-V move's, with the cluster's export of the VM between the shutdown and the copy:

1. The tool checks the VM and the plan. The VM keeps running.
2. It orders the server (or reinitializes the one you named), starts it from memory and attaches its drives to the worker. This takes 10 to 19 minutes for a new server.
3. Only then does it stop the VM (needs `--stop-source` for a running VM), ask the cluster to export it, and have the worker download each disk from the export onto its drive, every byte of it.
4. The tool deletes the export, converts the guest for the physical server, restarts the server and confirms that it answers.

The server comes before the shutdown because the server bills from its order, so the VM is off only for the copy. A VM that boots by BIOS (the default when its bootloader is not EFI) is refused when the plan is made (`bm-no-efi-partition`), because a bare metal server starts only a guest that boots by EFI. A Windows guest is refused as it is for any target. A stopped VM reports no guest while it is off, so give `--stock-image` with the IBM image of the guest's system (it is also the image the server is ordered with); the plan is refused with `bm-guest-not-proved` when the system is not one the tool has proved on bare metal.

If the move fails before the server restarts, the tool deletes the server and the export and starts the VM again with the run state it had, if the tool stopped it. If it fails at the restart or confirm step, the server is stopped and kept, the export is deleted and the VM is started again. After a success the VM stays off. See [Find out why a move failed in v2v and what to do next](failed-move.md).

## Reuse a bare metal server

An order takes 10 to 19 minutes, and after a delete the capacity for that profile returns only after about 45 minutes. Reusing a server saves the wait for capacity after a delete and the risk that an order finds no capacity. It does not save minutes: the server step of a reused move took 11 minutes 17 seconds against 11 minutes 3 seconds for an order, because reinitializing and starting the server takes as long. To reuse, name a bare metal server that already exists. The move stops it, reinitializes it with the move's image and key, and writes the guest onto it. The tool never deletes it.

```sh
v2v plan --vm <name> --subnet <id> --ip <the server's address> --target bare-metal --profile mx3-metal-16x128 --bm-reuse-server v2v-lab-bm -o plan.yaml
```

- `--bm-reuse-server` is the server's name or id. The plan check reads the server and shows its name, profile, drives and price per hour. It refuses the plan unless the server is `stopped` or `running` (`bm-reuse-busy`), is on `--profile` (`bm-reuse-wrong-profile`), has drives that fit the disks (`bm-reuse-drives-too-small`), is at the plan's address (`bm-reuse-ip-mismatch`), and no other running move uses it (`bm-reuse-in-use`). A server that does not exist is `bm-reuse-not-found`.
- **The move wipes the server's drives.** A server whose name does not start with `v2v-`, or that is not in the plan's resource group, is refused with `bm-reuse-not-ours`. It is wiped only if the plan has `--bm-confirm-wipe` and the administrator of v2vd has set `V2V_REUSE_ALLOW_UNOWNED` to `true` (it is off by default, see [settings](settings.md)). The plan holds the id of the server it was checked for, and a name that comes to mean another server is refused too.
- **The server bills whether or not the move runs.** This move adds no server-hours of its own. The plan, `v2v move status` and the export say so.
- **When a move fails or is cancelled, the server is stopped and left in place.** A stopped server still bills. When a move succeeds, the guest runs on it. The tool never deletes it, and `v2v move release` does not delete it either. To stop paying for it, delete it yourself in IBM Cloud.

`--bm-reuse-server` and `--bm-confirm-wipe` are refused with `bm-block-on-vsi-target` unless `--target bare-metal` is given.

## Step 2: Check the licence choice

The tool orders the server with an image, then writes the guest over it. IBM charges the licence of the image the server was ordered with. [Understand licences and billing for moved VPC servers](licences-and-billing.md) gives the rule for each guest.

## Step 3: Watch the move

The move page and `v2v move status <id>` show the target, the server, the profile, the drive each disk went to, the network card driver step's result, and the server-hours and estimated cost so far (the hourly price the catalog gave when the move started, times the hours from the order until the server is deleted; it is an estimate, and IBM's bill is the record). `v2v move list` adds the columns TARGET, SERVER, PROFILE, DRIVES, DRIVER and KEPT UNTIL when any move it lists is on a bare metal server; `v2v move list -o json` adds `target`, `server`, `profile`, `drives`, `driver` and `keptUntil` to those moves only. After the guest is converted, the tool restarts the server and holds the serial console open. Only one console session works at a time, so the console view reports `console-in-use` while the move holds it. The move passes when the server answers on port 22 at the planned address within 15 minutes. The console output is saved in the move folder for every bare metal move.

## Next steps

- [Find out why a move failed in v2v and what to do next](failed-move.md) says what happens to a bare metal server after a failure.
- [Understand licences and billing for moved VPC servers](licences-and-billing.md)
