# Move a machine with several disks using v2v on IBM Cloud

Name the boot disk when a backup has several disks, so that v2v moves every disk and starts the new server from the right one.

![The plan names the boot disk of a machine with several disks. The worker reads every disk named in the plan. It writes each disk to its own volume. The new server starts from the disk that --boot-disk names.](images/several-disks.drawio.svg)

[Download the editable diagram](images/several-disks.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. The worker reads every disk named in the plan
2. It writes each disk to its own volume
3. The new server starts from the disk that --boot-disk names

A plan lists every disk of the source in `disks`, and exactly one of them has `role: boot`. For a Veeam move, `v2v plan` marks the boot disk itself. It uses a disk name or controller position when one settles it, and otherwise the largest disk, and warns with `plan-veeam-boot-disk-defaulted`. Only when two disks share the largest size does it refuse the plan, with a reason that numbers the disks and lists their sizes.

## Terms used in this page

- **Boot disk:** the source disk that holds the operating system. Its volume becomes the new server's boot volume.
- **Data disk:** every other disk of the source. Each one becomes a data volume of the new server.
- **Veeam Agent backup:** a backup taken by Veeam Agent inside the machine. In it, every disk with a partition table is named by a GUID, so the name cannot show which disk is the boot disk.

## Before you begin

- The settings for the command line in [Settings](settings.md): `V2V_URL` and a login, or `--local` with the VBR settings.
- The values for `v2v plan` as in [Move a Veeam backup to IBM Cloud VPC with v2v](veeam-moves.md).
- A source with at most 12 data disks, because a VSI takes at most 12 data volumes. A disk under 1 GiB, such as a cloud-init configuration disk, is not moved. The plan lists it under `backup.ignoredDisks`.

## Step 1: Make the plan

Make the plan without `--boot-disk`. The plan takes the largest disk as the boot disk when nothing else says, and prints the warning `plan-veeam-boot-disk-defaulted`. If two disks share the largest size, `v2v plan` writes no plan, prints the refusal and exits with status 2. The refusal numbers the disks with their sizes.

```sh
v2v plan --source veeam --vm <machine> --subnet <subnet-id> --profile <profile> --ip <fixed-address> --stock-image <image> -o plan.yaml
```

## Step 2: Make the plan with --boot-disk

Run `v2v plan` again with `--boot-disk` when the tool refused, or when its choice of the largest disk is wrong. It takes the name of the boot disk, `largest` for the biggest disk, or the disk's position in the list the refusal printed, for example `--boot-disk 2`. The tool marks that disk as the boot disk and the others as data disks.

```sh
v2v plan --source veeam --vm <machine> --subnet <subnet-id> --profile <profile> --ip <fixed-address> --stock-image <image> --boot-disk largest -o plan.yaml
```

## Step 3: Check the boot disk in the plan

Show the line that holds `role: boot` and the basis for the choice.

```sh
grep -n -E 'role: boot|bootDiskBasis' plan.yaml
```

The output shows one line with `role: boot`. The `bootDiskBasis` line says `chosen by the operator with --boot-disk` when you chose the disk.

## Step 4: Start the move

```sh
v2v move start --cold --wait plan.yaml
```

When the move succeeds, the new server's boot volume holds the boot disk and each data volume holds one data disk.

## Next steps

- [Move a Veeam backup to IBM Cloud VPC with v2v](veeam-moves.md) describes the move.
- [Find out why a move failed](failed-move.md) covers a plan that is refused.
