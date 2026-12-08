# Move a Veeam backup to IBM Cloud VPC with v2v

A Veeam move restores one backup of a machine, held by Veeam Backup & Replication (VBR), onto a new IBM Cloud VPC virtual server. It is always cold.

![A Veeam move restores a backup onto a new VPC server. v2vd asks the Veeam server to restore one restore point to the worker. The worker writes the disks to volumes. v2vd starts the new server; a Veeam move is always cold.](images/veeam-moves.drawio.svg)

[Download the editable diagram](images/veeam-moves.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. v2vd asks the Veeam server to restore one restore point to the worker
2. The worker writes the disks to volumes
3. v2vd starts the new server; a Veeam move is always cold

A Veeam move is the second source of `v2v`. The first source is a running vSphere VM. Both sources end the same way: a new virtual server with its own boot volume and data volumes, in a subnet you choose. A Veeam move never touches the machine that was backed up. It reads the backup, not the machine.

## Terms used in this page

- **VBR server:** the Veeam Backup & Replication server that holds the backups. `v2vd` talks to one VBR server.
- **Restore point:** one backup of one machine, at one time, held by VBR.
- **Control VSI:** the always-on virtual server that runs `v2vd`. It plans each move, creates and deletes every other resource, and keeps the records.
- **Worker VSI:** a short-lived virtual server, one for each move. It reads the backup disks, converts the guest with `virt-v2v` and writes the new volumes. It is deleted when the copy is done.
- **iSCSI:** a protocol that shows a disk on one server to another server over the network. VBR uses it to present a restore point's disks to the worker.
- **Resource ledger:** the list of every VPC resource a move creates, written before each one is created, so a failed move can be tidied up exactly.
- **Malware status:** the state VBR records for a restore point: clean, suspicious or infected. A point VBR has not scanned shows `NotScanned` or `Unknown`.

## What a Veeam move does and does not do

- A Veeam move is cold only. `v2v move start --warm` is refused for a plan with `source: veeam`, because a backup has no running machine to copy.
- A Veeam move has no switchover. The backed-up machine is not stopped, because the move never touches it.
- VBR reports no CPU, memory or firmware for a backup. Without `--profile`, `v2v plan` takes the smallest third-generation profile of 2 vCPU and 8 GB for a Linux backup, or 4 vCPU and 16 GB for a Windows backup, and warns with `plan-veeam-profile-defaulted`. A third-generation profile (such as `bx3d`) boots a backup whose boot disk is MBR or holds an EFI partition, which includes a UEFI Windows backup; it does not boot a GPT disk that has only a BIOS boot partition. Give `--profile` to choose the size, and `--firmware bios` or `--firmware efi` when you know the firmware. With `--firmware bios` and no `--profile` the plan takes a second-generation profile such as `bx2`, which boots every BIOS layout, and a third-generation profile only when no second-generation one fits. A plan that gives a second-generation profile and not the firmware warns with `plan-veeam-firmware-unknown` that a UEFI backup will fail at step `3-present`; leave out `--profile` or give `--firmware efi`. A BIOS backup on a third-generation profile warns with `plan-veeam-bios-on-gen3`.
- You type the fixed address yourself with `--ip`. VBR does not report the address of the backed-up machine. The tool reserves the address in the subnet, as it does for a vSphere move, but it cannot check whether the backed-up machine still uses that address somewhere else. It warns you with `plan-veeam-address-unchecked`. Make sure the old machine is off or off that address before the new server starts.
- VBR does not say which Linux distribution a backup holds. For a Linux backup `v2v plan` takes the newest Ubuntu stock image, which can be a newer Ubuntu release than the backed-up machine runs (in testing, a 24.04 backup got Ubuntu 26.04, and the move worked), and warns with `plan-veeam-stock-image-assumed`; name another with `--stock-image` for a Red Hat, SUSE or other guest. The move stops before it writes anything when a Red Hat or SUSE guest does not fit the image. For a Windows backup `v2v plan` chooses the newest IBM Windows Server image. The worker image defaults to the newest Ubuntu 24.04 image. `v2v plan` refuses with `plan-no-image-found` and the reason only when the region has no image to choose from.
- VBR does not say which disk boots. `v2v plan` uses the disk name or controller position when one settles it, and otherwise the largest disk, and warns with `plan-veeam-boot-disk-defaulted`. When two disks share the largest size it refuses; name the disk with `--boot-disk`.
- VBR does not report a backup's firmware (BIOS or EFI) through its REST API. The plan holds the firmware only when you give `--firmware bios` or `--firmware efi`. With `--firmware efi`, `v2v plan` refuses a second-generation profile such as `bx2` with `plan-efi-needs-gen3`, so the plan fails at once and not at step `3-present`. Without it the plan warns with `plan-veeam-firmware-unknown`, and step `3-present` still refuses a profile that cannot boot the backup's boot disk. A backup that boots by EFI needs a third-generation profile such as `bx3d`.
- When `v2vd` runs the moves, at most two Veeam moves run at once for one VBR server. A third `v2v move start` is refused with `vbr-moves-at-limit`; it is not queued. `v2vd` also refuses a second move of the same machine while one runs. `v2v --local` checks neither rule.
- Backups marked suspicious or infected are refused unless you give a reason with `--malware-reason`. A restore point that VBR has not scanned is moved, with the warning `restore-point-unscanned`.

## How a move runs

The control VSI drives every step. The worker reads the backup disks from the VBR server over iSCSI, converts the guest, and writes the result straight onto new volumes in your VPC. The worker is read-only toward the backup.

[Table 1](#steps) lists the eleven steps. The names are the ones `v2v move status` shows.

<a id="steps"></a>

| Step | What happens | Who does the work |
|---|---|---|
| `1-plan-check` | Checks the plan, the images, the names and the address, then checks the restore point's disks in VBR against the plan's. | Control VSI, calling VBR and VPC |
| `2-worker` | Makes a per-move SSH key and the worker, and waits until the worker accepts logins. | Control VSI, calling VPC |
| `3-present` | Asks VBR to present the restore point's disks over iSCSI to the worker. The worker reads the boot disk's layout from the presented disk. | Control VSI asks, VBR presents, worker reads |
| `4-volumes` | Makes the new volumes. The boot volume comes from an IBM stock image of the guest's family, through a short-lived server that is then deleted. | Control VSI, calling VPC |
| `5-attach` | Attaches the new volumes to the worker. The worker checks each device by its size and serial number. | Control VSI attaches, worker checks |
| `6-copy-convert` | Converts the guest with `virt-v2v` and writes the result onto the attached volumes. | Worker |
| `7-detach` | Flushes the volumes, lowers each volume to its planned profile, leaves iSCSI and detaches the volumes. | Worker, then control VSI |
| `8-release` | Tells VBR to stop presenting the restore point. | Control VSI, calling VBR |
| `9-vsi` | Deletes the worker and makes the new server from the written volumes, with the planned profile, subnet, address and security groups. | Control VSI, calling VPC |
| `10-confirm` | Waits for the new server to boot and answer on the network. | Control VSI |
| `11-finish` | Removes any resource the ledger still lists as open. The new server and its volumes stay. | Control VSI |

*Table 1. The steps of a Veeam move.*

A Windows boot volume is at least 100 GB, because the IBM Windows stock images need that much. VPC also refuses to create a Windows server without an SSH key, so a Windows plan names one with `--ssh-key`. The licence rules are in [Licences and billing](licences-and-billing.md).

## Step 1: List the machines and restore points

`v2v backups list` shows every machine VBR holds restore points of. `v2v backups points --vm <machine>` shows the restore points of one machine, newest first. Replace `<machine>` with the name in the `NAME` column.

```sh
v2v backups list
v2v backups points --vm <machine>
```

The `MALWARE STATUS` column shows the status VBR records. The `SCAN` column shows `Scanned` or `Not scanned`. `SCAN` reads two things. The first is the restore point's malware status (`GET /api/v1/restorePoints`), where VBR records its inline scan during the backup: `Clean`, `Infected` or `Suspicious` means the point was scanned. The second is the scan task sessions VBR keeps (`GET /api/v1/taskSessions`): an antivirus scan that finished with a Clean, Infected or Suspicious result also counts. `Not scanned` means the malware status is `NotScanned`, `Unknown` or empty and no antivirus scan gave a result.

## Step 2: Make the plan

`v2v plan --source veeam` reads the restore point from VBR and the subnet from IBM Cloud, and writes a plan file. It reads nothing from vCenter. Replace `<subnet-id>`, `<profile>`, `<fixed-address>` and `<image>` with your values.

```sh
v2v plan --source veeam --vm <machine> --restore-point latest --subnet <subnet-id> --profile <profile> --ip <fixed-address> --stock-image <image> -o plan.yaml
```

`--restore-point` takes `latest`, `latest-full`, a restore point id or a time. Without it the plan uses `latest`. For a Windows backup, leave out `--stock-image` and add `--ssh-key <key-name>`. For a Linux backup of an Ubuntu machine you can leave out `--stock-image` as well. Add `--firmware efi` when you know the backup boots by EFI. The plan file has `source: veeam` and `mode: cold`.

To put the new server and the worker in security groups of the subnet's VPC, add `--security-group <name-or-id>` to `v2v plan`, once for each group. The plan writes the same list to `target.securityGroups` and `worker.securityGroups`. The worker needs a group that lets the control VSI reach it on port 22. Step `1-plan-check` refuses a plan that names a group the VPC does not have, with `security-group-not-found`. `v2v plan` takes the same option for a vSphere plan.

If the plan would be refused, `v2v plan` prints every reason, writes no file and exits with status 2. A backup with several disks may be refused because the tool cannot tell which disk is the boot disk. Make the plan again with `--boot-disk`. See [Move a machine with several disks](several-disks.md).

If VBR marks the restore point suspicious or infected, the plan is refused with `malware-reason-required`. Give a reason to move it anyway:

```sh
v2v plan --source veeam --vm <machine> --restore-point <id> --subnet <subnet-id> --profile <profile> --ip <fixed-address> --stock-image <image> --malware-reason "<why this point may be moved>" -o plan.yaml
```

The plan then carries the reason in `backup.malware.reason`, and `v2v plan` prints the warning `malware-restore-anyway`. The move's record keeps the plan, so the reason stays with the move.

## Step 3: Start the move

`v2v move start --cold --wait plan.yaml` starts the move and follows it to the end. With `V2V_URL` set, `v2vd` runs the move. The command prints the move's id first.

```sh
v2v move start --cold --wait plan.yaml
```

`v2v move status <id>` shows the steps, the resources and the outcome of a move at any time. A restore took 10 to 16 minutes for a server with a 100 GB boot disk and a 10 GB data disk with the VBR helper.

## Step 4: Check the new server

When the move succeeds, the last line names the new server and the address it answers at. The address is the one you gave with `--ip`. Look at the server in the IBM Cloud console or with `ibmcloud is instances`: its status is `running` and its primary address is the fixed address.

## If a Veeam move fails or is cancelled

A Veeam move that fails or is cancelled removes everything it made: the worker, the volumes, the SSH key, the short-lived server and the VBR presentation. There is no source to fall back to, so nothing is kept. Make the plan again if VBR's disks changed, then start the move again. `v2v move cancel <id>` cancels a running move. A cancel that arrives after the new server passed its confirm step does not remove the server: the move finishes.

One failure keeps something. A new server that did not answer in step `10-confirm` is stopped and kept, with its volumes, so you can look at it. Step `10-confirm` waits up to 15 minutes for the server to answer before it fails, so plan for that wait when a move is likely to fail there. `v2v move release <id>` deletes it. See [Find out why a move failed](failed-move.md).

If `v2vd` stops or restarts while a Veeam move is restoring, the move is not picked up again. The stop withdraws the VBR presentation within one minute, so `systemctl restart v2vd` does not wait for the tidy-up. The next start of `v2vd` removes what the move made and marks the move failed with `veeam-move-interrupted`. A `v2vd` that was ended without warning gives the same result at its next start. A move that you cancel with `v2v move cancel` ends as `move-cancelled`. Start the move again. If the new server had already passed its confirm check, the server is kept and the move ends as it would have.

## Next steps

- [Licences and billing](licences-and-billing.md) explains what IBM charges for the new server.
- [Settings](settings.md) lists the VBR settings `v2vd` reads.
