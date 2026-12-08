# Move a Classic bare metal server to VPC with v2v

Plan with the v2v command, start a cold move of a Linux Classic bare metal server with one 4 TB disk, and compare the files on the new VPC virtual server.

Time: about 1 hour, including the wait for the move and the checks. The move took 23 minutes 2 seconds for a server with one 4.0 TB disk that holds 4.3 GB of files.

By the end you have a VPC virtual server that holds the disk of the Classic bare metal server, with the same files except the edits that the conversion makes on purpose. You also know that the Classic server stays off during the move, that the tool powers it off after the move, and how to start it again.

![The control server checks the plan, creates a worker and one volume, and stops the Classic bare metal server in fra02 and starts it in its rescue system. The worker lists the blocks in use of the disk, reads them across the Transit Gateway and writes them to the volume, then converts the guest. The control server starts the new virtual server on the volume, deletes the worker and powers the Classic server off.](images/classic-bm-move.drawio.svg)

[Download the editable diagram](images/classic-bm-move.drawio.svg). Bold labels show what the move creates. Each number in the diagram matches a numbered line below. The diagram uses the VPC server icon for the control server, the worker and the new server, and the bare metal icon for the Classic server.

The diagram shows the path in seven numbered steps.

1. The control server, which runs `v2vd`, checks the plan.
1. The control server creates the worker, a temporary VPC server, and one volume.
1. The control server stops the Classic server and starts it in its rescue system, through the Classic API.
1. The worker lists the blocks in use of the disk and reads them across the Transit Gateway.
1. The worker writes those blocks to the volume and writes zeros over the rest of the first 64 GiB.
1. The worker converts the guest for VPC.
1. The control server starts the new server on the volume, deletes the worker, and powers the Classic server off.

## Terms used in this page

- **Control server:** the always-on VPC virtual server that runs `v2vd`.
- **v2vd:** the server program that plans and runs moves. It runs on the control server.
- **v2v:** the command that talks to `v2vd`. A move started with `v2v` or in the web interface is the same move.
- **Classic bare metal server:** a physical server in IBM Cloud Classic infrastructure. Its Classic id is the number that `ibmcloud sl hardware list` shows in the `id` column.
- **Hardware RAID volume:** a volume that the server's RAID controller builds from two or more drives. The operating system sees it as one disk.
- **Plan:** a file that says what a move creates: the new server's name, profile, image, subnet, security groups and SSH key, and the worker. `v2v plan` checks it and writes it.
- **Cold move:** a move that copies the disks of a server that is stopped for the whole copy, so the disks do not change while they are read.
- **Rescue system:** a system that IBM starts in memory on a Classic server, so its disks can be read while its own system is not running. Powering the server off discards it.
- **Worker:** the temporary VPC server that reads the disk, writes it to the new volume and converts the guest. `v2vd` deletes it when the move ends.
- **Transit Gateway:** an IBM Cloud service that connects a VPC to Classic infrastructure over the private network.
- **Used blocks:** the blocks of an ext4 file system that its bitmaps mark as in use. The move copies these blocks, not the whole disk.
- **Profile:** the size of a VPC server, such as `bx3d-8x40` (8 vCPU, 40 GB memory).
- **Move id:** the eight-character id of a move, such as `c4b7d804`. Your move has its own id; use it wherever the page shows `c4b7d804`.

## Before you begin

- A working `v2vd` with a Classic source, a control server in a VPC that the Transit Gateway connects to Classic, an access group and a worker image: [Set up v2vd to move IBM Cloud Classic servers to VPC](setup-v2vd-for-classic-moves.md). This page uses the names from that page: the VPC `v2v-lab-vpc`, the subnet `v2v-lab-subnet`, the security group `v2v-lab-sg`, and the SSH key `v2v-lab-key`.
- A computer that runs the `v2v` command, the IBM Cloud CLI with the `sl` plug-in, and a browser. Set the address of the control server, its certificate fingerprint and your API key for the command line. Replace the values with your own:

```sh
export V2V_URL=https://<control server address>:8443
export V2V_TLS_FINGERPRINT=<certificate fingerprint of v2vd>
export IC_API_KEY=<your API key>
```

- A Classic bare metal server that runs Linux, is started, and has its root password recorded in Classic. [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md) lists what refuses a plan. A Windows bare metal server is refused.
- A decision about the target. A Classic source moves to a VPC virtual server only. The plan for a VPC bare metal server as the target is refused with the message "a move onto a bare metal server reads only from these sources so far: hyperv, ocpv, ova, vsphere".

The Classic server in this page is `v2v-lab-lbm`, Ubuntu 24.04 with UEFI firmware, in the Frankfurt data centre `fra02`. Its Classic id is 3152744. Its two 4 TB drives sit behind a hardware RAID 1 volume, so the system sees one disk of 4,000,225,165,312 bytes. The VPC is `v2v-lab-vpc`, zone `eu-de-3`, in resource group `vsphere-2-vpc-rg`.

## Step 1: Record the checksums on the Classic server

The checksums on the Classic server are the reference for the new server. Record them before the move, because the move leaves the Classic server off. The command reaches the Classic server through the control server, because the private address of a Classic server is reachable from the control server and not from your computer. It writes the checksum of every regular file under `/etc`, `/home`, `/root`, `/opt` and `/usr/local` to a file on your computer. Replace the key files and the addresses with your own:

```sh
ssh -o IdentitiesOnly=yes -i <Classic server key file> -o ProxyCommand="ssh -o IdentitiesOnly=yes -i <control server key file> -W %h:%p ubuntu@<control server address>" root@<Classic private address> 'find /etc /home /root /opt /usr/local -type f -exec sha256sum {} +' > before.sha
wc -l before.sha
```

The file holds 928 lines, one for each file:

```
928 before.sha
```

## Step 2: Read the disk the server shows

A Classic server with a RAID volume lists its drives in Classic, but the system sees one disk. The plan lists the disk that the system sees. Check what the system shows before you plan:

```sh
ssh -o IdentitiesOnly=yes -i <Classic server key file> -o ProxyCommand="ssh -o IdentitiesOnly=yes -i <control server key file> -W %h:%p ubuntu@<control server address>" root@<Classic private address> 'hostname; df -h /; lsblk -b -o NAME,SIZE,FSTYPE,MOUNTPOINT; uname -r'
```

The output shows one disk, `sda`, of 4,000,225,165,312 bytes with four partitions: the EFI system partition, `/boot`, swap, and `/` of 3.6 TB with 4.3 GB used:

```
v2v-lab-lbm
Filesystem      Size  Used Avail Use% Mounted on
/dev/sda4       3.6T  4.3G  3.4T   1% /
NAME            SIZE FSTYPE MOUNTPOINT
sda    4000225165312        
├─sda1     262144000 vfat   /boot/efi
├─sda2    1073741824 ext2   /boot
├─sda3    1073741824 swap   [SWAP]
└─sda4 3997813440512 ext4   /
6.8.0-155-generic
```

## Step 3: Make the plan with the v2v command

`v2vd` saves every plan it makes, and the web interface lists the saved plans. Make the plan with the command. Each option names one thing:

- `--source classic-bm` reads the server from the Classic API.
- `--vm 3152744` is the Classic id of the server.
- `--profile bx3d-8x40` is the size of the new virtual server. Without it the plan proposes the smallest profile that covers the server's CPU and memory, which for this server is a 48-core size.
- `--subnet`, `--security-group` and `--ssh-key` name the subnet of the new server, the security group of the new server and the worker, and the SSH key of the region.
- `--worker-prebuilt` says that the worker image already holds every package.
- `--tag project:vsphere-2-vpc` is a tag on every resource the move makes.
- `-o plans/classic-lbm-p3.yaml` is the file the plan is written to.

```sh
mkdir -p plans
v2v plan --source classic-bm --vm 3152744 --profile bx3d-8x40 --subnet v2v-lab-subnet --security-group v2v-lab-sg --ssh-key v2v-lab-key --worker-prebuilt --tag project:vsphere-2-vpc -o plans/classic-lbm-p3.yaml
```

The command checks the plan and prints four warnings and the line that names the plan file. The plan has one disk, `device-0` of 4.0 TB, because the system sees the RAID volume as one disk. The time warning gives the time if the whole disk were read, and says that a mostly empty ext4 disk takes a fraction of that. The angle-bracket values in the output replace values that were removed from the page:

```
warning: the Classic server v2v-lab-lbm.<domain> keeps billing, with its licence, until its owner cancels it in Classic; the tool never cancels it, and VPC bills the new server's own licence from its stock image, so the server is paid for twice until you cancel the Classic one (note-classic-double-licence)
warning: the Classic server v2v-lab-lbm.<domain> is off for the whole copy: for its 4.0 TB of disks, up to 17.4 hours at 64 MB/s or up to 5.0 hours at 224 MB/s if the whole disk is read, plus the rescue start, the conversion and the start of the new server; an ext4 disk that is mostly empty is copied in a fraction of this, because only used blocks are copied, and the plan cannot know how much is used before the rescue login; the rates were measured on paths inside VPC, not from a Classic rescue system, so the real time may differ (note-classic-cold-stop)
warning: the new server's card gets a MAC address VPC chooses (the source's: <MAC addresses of the four cards>); Linux network settings that name the old address are rewritten, but software licensed to a MAC address must be licensed again (plan-mac-changes)
warning: the Classic server v2v-lab-lbm has a hardware RAID 1 volume over 2 drives, which the system sees as one disk: the plan lists it as one disk, device-0 of 4.0 TB, and not as the drives Classic lists; if the rescue system shows other disks, give them in the plan file with the sizes it shows, and the move accepts them when they match what Classic reports (note-classic-raid)
wrote plans/classic-lbm-p3.yaml: move v2v-lab-lbm to v2v-lab-lbm on bx3d-8x40, 1 disks
```

Open **Saved plans** in the web interface. The plan is the first row, with source `classic-bm`. Select **Check again** to check it against the account as it is now, then select **Open** to read it at the **Review** step.

![The Saved plans page lists the plan for v2v-lab-lbm in its first row, with source classic-bm, and a Check again button and an Open link at the end of the row.](images/classic-bm-01-saved-plans.png)

**Check again** answers "No reason to refuse" and lists the plan's warnings:

![Check again shows that v2vd would accept the plan now, then the first two warnings.](images/classic-bm-02-check-again.png)

**Open** shows the plan at the **Review** step: the Classic server, that its disks are read from IBM's rescue system, the cold mode, the profile `bx3d-8x40` and the summary of one disk, no refusals and four warnings:

![The Review step lists the source, the Classic server, the mode, the region and zone, the subnet, the server profile, the stock image, the licence, the SSH key, the security groups and the worker.](images/classic-bm-03-review.png)

## Step 4: Start the move

A cold move of a Classic server needs no action on the server first. The move stops the Classic server itself and starts it in its rescue system, and the server stays off for the whole copy. It has to stay off because a running system writes to its disk. The copy reads the disk from the rescue system, and a disk that changes during the read would give a copy that no system ever had. Start the move with the plan from Step 3:

```sh
v2v move start --cold plans/classic-lbm-p3.yaml
```

The command prints the id of the move and returns. The move runs in `v2vd`, so closing your shell does not stop it. In the web interface the same step is **Open** on the saved plan, then **Next** to the **Start** step, then **Start move**. The run of this page started the move from the web interface:

![The Start step of the saved plan ends with the Start move button, below the four warnings of the plan.](images/classic-bm-04-start-move-button.png)

Select **Start move**. The move page opens at once. Its Steps table shows `1-plan-check` as `running`:

![The page of the move just after the start shows the status running and one step, 1-plan-check, running.](images/classic-bm-05-move-started.png)

## Step 5: Watch the move

Follow the move on the move page. The **Resources** tab lists what the move has made so far (the SSH key, the worker, its address and the target volume), and the **Log** tab shows the move's log while step `6-fetch` runs, with a progress line about every 15 seconds. The first progress line shows the size of the disk. The later lines show the number of bytes the move will write, which is far less than the disk:

![The Resources tab while the move runs lists the per-move SSH key, the worker boot volume (planned), the worker address and instance (created) and the target volume v2v-c4b7d804-boot (created).](images/classic-bm-07-resources-running.png)

![The Log tab lists each step with its start and end time. Step 6-fetch started, and its first lines say write 0 of 4000225165312 bytes, then write 109051904 of 73512452096 bytes.](images/classic-bm-06-log-running.png)

The same information is in the command line:

```sh
v2v move status c4b7d804
```

The status is `running` while steps remain and `succeeded` when the move has ended. Step 7 shows the final output of this command.

Table 1 lists the steps of the whole move and their times. The rescue system took 12 minutes 59 seconds to start on this server. On a Classic virtual server in another move it took about 5 minutes 25 seconds. The server was off from step `5-stop-source` until the new server ran, about 20 minutes.

| Step | What it does | Time |
|---|---|---|
| `1-plan-check` | Checks the plan against the account and the Classic server | 6 s |
| `2-worker` | Creates the worker, a temporary VPC server | 2 min 27 s |
| `3-volumes` | Creates the boot volume | 37 s |
| `4-attach` | Attaches the volume to the worker | 1 s |
| `5-stop-source` | Stops the Classic server and starts it in its rescue system | 28 s |
| `5-rescue-login` | Waits until the rescue system answers and signs in | 12 min 59 s |
| `6-fetch` | Lists the used blocks and copies them to the volume | 3 min 52 s |
| `7-convert` | Converts the guest for VPC | 1 min 19 s |
| `8-detach` | Detaches the volume from the worker | 7 s |
| `9-vsi` | Creates the new server on the volume | 17 s |
| `10-confirm` | Waits until the new server answers | 47 s |

Table: Steps of move c4b7d804 and their times, as the Steps table of the Overview tab shows them. The whole move took 23 minutes 2 seconds.

![The Steps table of the Overview tab shows steps 1-plan-check to 11-finish, each done, with start and end times and the time each took.](images/classic-bm-07-steps-done.png)

## Step 6: Read what the move copied

The copy does not read the whole 4.0 TB disk. The worker reads the partition table, and for each ext4 partition it lists the blocks that the file system marks as in use. It copies those blocks and, for a partition that is not ext4, the whole partition. It does not read the inode tables that the file system never wrote. The move log prints one line for the disk when the copy ends:

```
disk device-0: partition at byte 1048576: read whole: unsupported type; ext4 partition at byte 263192576: listed 228999168 of 228999168 used bytes, fsck of the copy clean; partition at byte 1336934400: read whole: unsupported type; ext4 partition at byte 2410676224: listed 6126555136 of 68556632064 used bytes, did not read 62430076928 bytes of unwritten inode tables (a boot disk still writes zeros for those inside its first 64 GiB), fsck of the copy clean; will write 73512452096 bytes of 4000225165312 (7901020160 copied from the source, 65611431936 zeroed); wrote 73512452096 bytes (7901020160 copied, 65611431936 zeroed) in 202.4 seconds
```

Table 2 shows what the move did to each partition of `sda`.

| Partition (start byte) | Type | What the move did |
|---|---|---|
| 1,048,576 | vfat, the EFI system partition | Read whole: the type is not ext4 |
| 263,192,576 | ext2, `/boot` | Listed 228,999,168 of 228,999,168 used bytes; the check of the copy was clean |
| 1,336,934,400 | swap | Read whole: the type is not ext4 |
| 2,410,676,224 | ext4, `/` of 3.6 TB | Listed 6,126,555,136 of 68,556,632,064 used bytes and did not read 62,430,076,928 bytes of unwritten inode tables; the check of the copy was clean |

Table: Partitions of `sda` as the move listed them

The move wrote 73,512,452,096 bytes in 202.4 seconds, about 363 MB/s. Of these, 7,901,020,160 bytes (7.9 GB) were copied from the server and 65,611,431,936 bytes (65.6 GB) were zeros. The zeros fill the gaps between the partitions and the unwritten inode tables in the first 64 GiB of the volume, so no data that an earlier user of the storage left there becomes part of the guest. Together the writes are 1.8% of the disk.

The root file system lists 68.6 GB as used, although it holds 4.3 GB of files. An ext4 file system of 3.6 TB with one inode for every 16 KiB has about 250 million inodes, and their tables take about 64 GiB. The file system marks the tables as in use although it never wrote them. An earlier run of this move read them and wrote 134.9 GB. The move now leaves the unwritten tables out of the list of blocks to read, so it read 7.9 GB, and the copy took 3 minutes 52 seconds in place of 16 minutes 26 seconds. The zeros are still written, because the first 64 GiB of a boot disk is cleared.

## Step 7: Check what the move did to the guest

When the move has finished, `v2v move status` shows `succeeded` and the notes of the move. The notes say that the convert step found Ubuntu 24.04, rewrote the network for the one VPC card and enabled the serial console login, and that cloud-init is not installed in the guest.

```sh
v2v move status c4b7d804
```

The output of the run:

```
move c4b7d804 of v2v-lab-lbm: succeeded
started 2026-12-07T16:08:50Z
steps:
  1-plan-check   6s
  2-worker       2m27s
  3-volumes      37s
  4-attach       1s
  5-stop-source  28s
  5-rescue-login 12m59s
  6-fetch        3m52s
  7-convert      1m19s
  8-detach       7s
  9-vsi          17s
  10-confirm     47s
  11-finish      1s
resources:
  ssh-key   v2v-c4b7d804-key             deleted      r010-a97958da-2b36-47e3-af77-4ac3d4526efe
  volume    v2v-c4b7d804-worker-boot     deleted      
  reserved-ip v2v-c4b7d804-worker-ip       deleted      02d7-ed4dcffa-07cb-4447-b502-7750fe53387e
  instance  v2v-c4b7d804-worker          deleted      02d7_f87a0c51-1b55-49b1-88a9-7d2a26872b58
  volume    v2v-c4b7d804-boot            kept         r010-ceeef0c9-a0bf-4b04-8f62-f18166935730
  instance  v2v-c4b7d804-tmp             deleted      02d7_ab382f20-8c5b-4557-b036-815ba16c7b0d
  instance  v2v-lab-lbm                  kept         02d7_bfa76760-5fa1-477a-b0f8-cf7fc23ba567
note: the Classic server v2v-lab-lbm was stopped (stopped) and started into its rescue system
note: disk device-0 of the Classic server was read from its rescue system and written, 4000225165312 bytes
note: the volume was cleared after the data of disk device-0 (2097152 bytes zeroed), so nothing an earlier user of the storage left there is read as part of the guest
note: the guest's disk holds Ubuntu 24.04, matching the stock image ibm-ubuntu-24-04-5-minimal-amd64-3
note: the guest read found that cloud-init does not set up the network: it is not installed (no /usr/bin/cloud-init); enable links found in the guest: none
note: the Classic guest's network was rewritten for the one VPC card, which takes its address by DHCP: the private card is bond0; the public card, Classic's fixed routes and any bond of the private ports are gone from /etc/netplan/01-netcfg.yaml, /etc/netplan/50-cloud-init.yaml (originals in /var/lib/v2v/net-backup)
note: serial console login was enabled in the guest: the kernel argument console=ttyS0,115200 was added next to any console= arguments the guest had, and serial-getty@ttyS0 was enabled, so the VPC serial console shows a login prompt; with ttyS0 last, the emergency shell and disk passphrase prompts appear on the serial console
note: the Classic server v2v-lab-lbm was powered off after the move succeeded, so two copies never run; it still bills in Classic until you cancel it there
```

On the move page, the Overview tab shows the new server and the Steps table, and the Resources tab shows what the move kept and deleted:

![The Overview tab of the finished move shows the status succeeded, the run time 23 min 2 s, the new server's name, zone, subnet, profile, address and instance id, and the Source panel with the move id and the start and end times.](images/classic-bm-08-overview-done.png)

![The Resources tab of the finished move shows the SSH key, the worker boot volume, the worker address, the worker and the temporary instance as deleted, and the boot volume v2v-c4b7d804-boot as kept, part of the new server.](images/classic-bm-09-resources-done.png)

The move deletes the worker and everything it made for itself. It keeps the new server and its boot volume, because they are the result.

## Step 8: Check the new server

The new server keeps the accounts and the authorised SSH keys of the Classic guest, so the key that signs in to the Classic server signs in to the new server. Run the command on your computer, through the control server, at the private address of the new server. It prints the host name, the file system of `/`, the kernel, the disks, the card and the system release. Replace the key files and the addresses with your own:

```sh
ssh -o IdentitiesOnly=yes -i <Classic server key file> -o ProxyCommand="ssh -o IdentitiesOnly=yes -i <control server key file> -W %h:%p ubuntu@<control server address>" root@<new server address> 'hostname; df -h /; uname -r; lsblk -o NAME,SIZE,FSTYPE,MOUNTPOINT; ip -br addr; uptime; grep -E "^(PRETTY_NAME|NAME)=" /etc/os-release'
```

The new server answered 1 minute after its start. The output shows the same host name, the same kernel and the same four partitions as the Classic server, with `/` as the fourth partition of `vda`. The disks `vdb`, `vdc` and `vdd` are not disks of the Classic server; VPC attaches them to the new server, and the move does not use them. The output lists the card as `bond0`, with an address from the VPC subnet:

```
v2v-lab-lbm
Filesystem      Size  Used Avail Use% Mounted on
/dev/vda4       3.6T  4.4G  3.4T   1% /
6.8.0-155-generic
NAME     SIZE FSTYPE  MOUNTPOINT
vda      3.6T         
├─vda1   250M vfat    /boot/efi
├─vda2     1G ext2    /boot
├─vda3     1G swap    [SWAP]
└─vda4   3.6T ext4    /
vdb    242.1G         
vdc      368K iso9660 
vdd       44K swap    
lo               UNKNOWN        127.0.0.1/8 ::1/128 
bond0            UP             <new server address>/26 metric 100 <IPv6 address> 
 10:32:34 up 1 min,  1 user,  load average: 0.02, 0.01, 0.00
PRETTY_NAME="Ubuntu 24.04.5 LTS"
NAME="Ubuntu"
```

Run the same `find` command from Step 1 on the new server, write the result to `new.sha`, and compare the two lists by file name. The new server listed 909 files. Of the 928 files from Step 1, 901 are equal, 4 differ, and 23 are not on the new server. The new server also has 4 files that the Classic server did not have. All the differences are edits that the conversion makes on purpose:

- The 4 files that differ are `/etc/default/grub`, `/etc/initramfs-tools/modules`, `/etc/ld.so.cache` and `/etc/netplan/01-netcfg.yaml`.
- The 23 files that are gone are the VMware tools and `open-vm-tools` files, the old netplan file from cloud-init, and the persistent network rules.
- The 4 files that were added are `/etc/initramfs-tools/modules.augsave`, `/etc/modprobe.d/virt-v2v-added.conf`, `/etc/udev/rules.d/70-v2v-net.rules` and `/root/virt-sysprep-firstboot.log`.

No file under `/home`, `/opt` or `/usr/local` differs. The Classic server holds only the system's own files, 4.3 GB, so this compares system files and not application data.

## Step 9: Start the Classic server again

After a successful move the tool powers the Classic server off, so that two copies of the guest never run. The server stays off until you start it. Powering off discards the rescue system, so the next power on starts the server's own system. The Classic server still bills until its owner cancels it in Classic. The tool never cancels it. Start it only if you need it, for example to compare files:

```sh
ibmcloud sl hardware power-on 3152744
```

The server answered over SSH after about 6 minutes. Run the command from Step 1 again and write the result to `after.sha`. The 928 checksums equal the list from Step 1, so the move did not change the Classic server's disk.

Two copies of the guest run now, one in Classic and one in VPC. Power the Classic server off again when you have finished, or cancel it in Classic if you do not need it.

## Next steps

Clean up what you made. The new server and its boot volume bill by the hour in VPC until you delete them. Delete the server, then list the instances and volumes to check that the server and the volume named `v2v-<your move id>-boot` are gone:

```sh
ibmcloud is instance-delete v2v-lab-lbm -f
ibmcloud is instances
ibmcloud is volumes --resource-group-name vsphere-2-vpc-rg
```

If the volume remains, delete it with `ibmcloud is volume-delete`. The Classic bare metal server keeps billing, with its licence, until its owner cancels it in Classic. In the lab it costs about USD 2 an hour. `v2vd` keeps the saved plan and the move record, and they cost nothing. The plan file `plans/classic-lbm-p3.yaml` on your computer is only a copy of the saved plan, and you can delete it.

- [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md)
- [Move a Classic virtual server to IBM Cloud VPC with v2v](tutorial-classic-vsi.md), the cold move of a virtual server
- [Find out why a move failed in v2v and what to do next](failed-move.md)
- [Understand how v2v copies a disk to IBM Cloud VPC](how-a-disk-is-copied.md), for how the used-block copy chooses the blocks it copies
