# Check a plan to move a Classic server with v2v on IBM Cloud

Read what the plan checks and warns about before you move a Classic virtual or bare metal server, so you know what to change when the plan is refused.

![The plan checks the Classic server before any move starts. You run v2v plan against the control server. v2vd reads the Classic server through the Classic API and the private network and accepts the plan, warns, or refuses it.](images/classic-moves.drawio.svg)

[Download the editable diagram](images/classic-moves.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. You run v2v plan against the control server
2. v2vd reads the Classic server through the Classic API and the private network and accepts the plan, warns, or refuses it

A plan with `--source classic-vsi` or `--source classic-bm` reads the server from the Classic API. The plan does not read the server's root password. It only asks which users have a password recorded.

## Terms used in this page

- **Rescue system:** the system IBM starts on a Classic server, in memory, so that its disks can be read while the server's own system is not running.
- **Attached storage:** Classic Block Storage and File Storage that the server may reach over the network. It is not a disk of the server, and v2v does not move it.

## Before you begin

- `CLASSIC_API_KEY` set as in [Settings](settings.md); on a control VSI that Terraform made, set `classic_source = true` and give the key with `v2v-set-credentials classic` ([Install with Terraform](install-with-terraform.md)). Its user needs, in Classic, View Hardware Details, OS Reloads and Rescue Kernel, and the permission to power a device off and on, each limited to the servers you move. The key never needs Cancel Server, and v2v never cancels, reloads or changes the network of a Classic server.

## What refuses the plan

Each refusal names what to change. The code is the first word of the message.

| Code | What to change |
|---|---|
| `classic-not-found` | Give the Classic id of a server that the key's user may see. |
| `classic-permission-missing` | Give the key's user the Classic permissions that the table in "What refuses the plan" lists for this server, or use another key. |
| `classic-no-recorded-password` | Classic must list a root or Administrator password for the server, and the key's user must be allowed to see that it does. |
| `classic-rescue-not-proved` | A Windows bare metal server cannot be read from the rescue system and has no other way, so it cannot move now. A Windows virtual server is read by image capture instead: `v2v plan` sets `classic.readWay: image`, which needs `CLASSIC_COS_INSTANCE` and `CLASSIC_COS_API_KEY` (see the settings page). |
| `classic-network-storage` | Copy the attached storage yourself or plan to reach it over the Transit Gateway, then plan again with `--accept-network-storage-left`, or set `classic.acceptNetworkStorageLeft: true`. |
| `classic-address-cannot-move` | Classic addresses cannot move to VPC. Remove `classic.keepAddress` and do not set `target.ip` to a Classic address. The new server gets a new address in the VPC subnet. |
| `classic-address-in-classic-blocks` | Choose a subnet and address outside 10.0.0.0/14, 10.200.0.0/14, 10.198.0.0/15 and 10.254.0.0/16. |

A Classic plan is also held to the limits every plan has: the size of a boot volume (over 250 GB needs the `sdp` profile), at most 12 data disks on a virtual server, and, for a bare metal target, the drive sizes, no Windows guest, and `bm-no-efi-partition` for a guest that boots by BIOS, which every Classic server does. A bare metal target is not yet open to a Classic source (`bm-source-not-vsphere`).

## What the plan warns about

- `note-classic-double-licence`: the Classic server keeps billing, with its licence, until you cancel it in Classic. The new server is billed by VPC for its own licence.
- `note-classic-cold-stop`: the Classic server is off for the whole copy. The warning gives an upper bound: the time at 64 MB/s and at 224 MB/s if the whole of every disk is read. An ext4 disk that is mostly empty is copied in a fraction of this time, because only used blocks are copied. The plan cannot know how much is used before the rescue login, so it does not estimate it. Both rates were measured inside VPC, not from a Classic rescue system.
- `note-classic-raid`: a bare metal server whose drives sit behind a hardware RAID volume. Classic lists the drives and one logical volume over them. The plan lists the volume as one disk, because that is what the operating system and the rescue system show (for two 4 TB drives in RAID 1, one disk of 4,000,225,165,312 bytes). Classic's GB on a bare metal drive are decimal, 10^9 bytes. If the rescue system shows other disks, write them in the plan file with the sizes it shows; the plan check accepts a list whose disks are within 10% of the volume or drive sizes Classic reports and whose total is not more than 2% above the drives' total.
- `note-classic-config-disk-left`: the plan leaves out Classic's 64 MB configuration disk and names it by device number and name. VPC makes its own configuration disk. The tool finds the disk by a name ending in `-metadata` or a description saying metadata; failing both, it is the disk of exactly 64 MB that is not the boot disk. Its device number does not matter (it was device 7 in a lab server).
- `note-classic-boot-volume-larger`: for a virtual server, Classic reports the boot disk (device 0) in whole GB, but the real disk is a little larger (155,648 bytes more than 25 GiB in a lab server), and its last partition runs to the end. A volume of the reported size cannot hold it, so the plan makes the boot volume one GB larger (26 GB for a boot disk Classic reports as 25 GB). The plan's disk size stays the size Classic reports, and the other volumes keep it. A bare metal server's volume is its disk plus 0.1%, rounded up to a whole GiB, because the system shows a little more than the decimal GB that Classic reports; the move accepts a rescue disk of 0.9 to 1.02 times the plan's size that is not larger than its volume.
- `note-classic-cd-left`: the plan leaves out a block device that Classic mounts as a CD (mount type CD) and names it by device number. It is not a disk: it is usually the rescue ISO that stays mounted after a rescue (device 3 in a lab server). A device with no size that is not a CD is still refused.

## What the move does with the Classic server at the end

When the new server has passed its confirm step, the tool powers the Classic server off, so two copies never run. It does not end the rescue first: the rescue system runs from memory, and the power off discards it. The move records `note-classic-source-powered-off`. If the power off fails, or the control process has no Classic account, the move still succeeds and records the warning `classic-source-power-off-failed`: power the server off by hand. A powered-off Classic server still bills until you cancel it in Classic.

## How the rescue system's disks are matched to the plan

Before it reads anything, the tool matches the disks it finds in the rescue system to the plan's disks, taking the rescue disks in name order and the plan's disks in device order.

- For a virtual server, a rescue disk matches a plan disk when it is the same size or up to 16 MiB larger, and never when it is smaller. Classic's own disks come out a little larger than Classic reports (a lab boot disk of 25 GB was 26843701248 bytes, 155,648 more than 25 GiB), and the configuration disk is 64 MiB plus 16,384 bytes. The configuration disk is the one disk left over that is within 16 MiB of 64 MiB.
- A virtual server's rescue disk that is larger than the volume made for it refuses the move, with the server put back and nothing read.
- A rescue disk that matches no plan disk, or a plan disk with no rescue disk, refuses the move the same way.
- A bare metal server's disks must match exactly, as before.

## What the copy leaves on the volume after the disk

The new boot volume is often larger than the Classic disk, and it can hold what an earlier user of the same storage left there. A backup GPT header in its last sector is enough to make the conversion's disk inspection stop with "invalid main GPT header, but valid backup".

After each disk is written, and before the conversion reads it, the worker zeroes what lies after the disk's bytes on its volume. The volume's size is read from the device. If the gap between the end of the disk and the end of the volume is at most 2 GiB, all of it is zeroed. If the gap is larger, the first MiB after the disk and the last MiB of the volume are zeroed. A byte of the disk itself is never written. The move records `note-fetch-tail-cleared` for each disk, with the number of bytes zeroed. OVA, Hyper-V and OpenShift Virtualization moves do the same. A warm move does the same when its receiver on the worker stops after the final pass, counting a disk as written to the end of the largest frame it received, so a disk that is a few KiB larger than the plan keeps every byte. A warm move also zeroes the first and last MiB of each blank data volume when its receiver starts. vSphere moves (cold, and the first copy of a warm move), Veeam moves and OVA or Hyper-V moves to a bare metal server do the same, and record the same note.
