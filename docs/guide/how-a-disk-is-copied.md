# Understand how v2v copies a disk to IBM Cloud VPC

v2v copies a disk by whole-disk copy, used-block copy, changed-block copy or image conversion. See what each reads, when v2v uses it and how long it takes.

![v2v copies a disk four ways. A whole-disk copy reads a vSphere VM on an NFS datastore. A used-block copy reads a stopped Classic server in its rescue system. A changed-block copy reads a running Classic Linux server through an agent. An image copy reads an OVA file, a Hyper-V VM, an OpenShift VM or a Windows Classic server's image. In every case a worker in a VPC writes the copy to the target volumes. v2v has no file-level copy.](images/how-a-disk-is-copied.drawio.svg)

[Download the editable diagram](images/how-a-disk-is-copied.drawio.svg). Bold labels show what v2v creates and grey labels show your sources. Each number on an arrow matches a line of the key. The diagram uses the VPC server icon for a Classic server, because the IBM2 set has no icon for a Classic server.

Key to the diagram:

1. Whole-disk copy: the worker reads every byte of the disk.
1. Used-block copy: the worker reads the used blocks of each ext4 file system and the rest of the disk.
1. File-level copy: v2v does not copy files, so no arrow.
1. Changed-block copy: an agent sends the used blocks, then each block that changes, while the server runs.
1. Export, convert, import: the worker downloads an image file and converts it onto the volume.

Every move ends the same way. A worker, a temporary VPC server, writes the disk to a volume that the move made. Then the worker converts the guest so that it starts on VPC. The five methods differ in what the worker reads from the source, how much it reads, and whether the source can keep running while it reads.

## Terms used in this page

- **Worker:** the temporary VPC server that reads or receives the disks, writes them to the new volumes and converts the guest. `v2vd` deletes it when the move ends.
- **Block:** a fixed-size run of bytes on a disk. A disk is a numbered sequence of blocks. A block is in use when a file system or the guest has put data in it.
- **Extent:** a run of blocks given by where it starts and how long it is. A list of extents says which parts of a disk to copy.
- **Cold move:** a move that copies the disks of a source that is stopped for the whole copy.
- **Warm move:** a move that copies a source while it runs, then stops it, copies the last changes and starts the new server.
- **Rescue system:** a small operating system that IBM Cloud Classic starts a server in, in place of the server's own system, so that its disks can be read while the guest is not running.
- **Block bitmap:** a table in an ext4 file system with one bit for each block, set when the file system uses the block.
- **Changed-block tracking:** a record of which blocks of a disk were written since a point in time. VMware calls its own record changed block tracking (CBT).
- **Agent:** a program that `v2vd` copies to a Classic server and starts there. It reads the server's disks and sends blocks to the worker.
- **Stock image:** the IBM-supplied operating system image that a VPC boot volume starts from. It sets which operating system licence VPC bills.
- **Pass:** one copy of the blocks that changed since the last pass.

## Compare the methods

Table 1 puts the four methods that v2v uses next to the one it does not. Each method is described in its own section after the table.

| Method | What it reads | Can the source keep running? | Copy time grows with | Used for |
|---|---|---|---|---|
| Whole-disk copy | Every byte of the disk | Cold: no. Warm: yes. | The size of the disk | vSphere disks on NFS, partitions that v2v cannot list |
| Used-block copy | The blocks in use, plus the start of a boot disk | Cold: no. Warm: yes. | The used data, plus the zeros written on a boot disk | vSphere disks on VMFS, Classic Linux cold moves, the first copy of a Classic warm move |
| File-level copy | Files | Not applicable | Not applicable | Not used by v2v |
| Changed-block copy | Only the blocks written since the last pass | Yes, until the final pass | The data that changes between passes | Warm moves of vSphere VMs and Classic Linux servers |
| Export, convert, import | An image file of the disk | Depends on the source | The size of the image file | OVA, Hyper-V, OpenShift Virtualization, Windows Classic |

Table 1: The five methods

## Method 1: Whole-disk copy

A whole-disk copy reads every byte of a disk from the first byte to the last and writes it to the target volume. It needs nothing from the guest, so it works for any file system, any partition layout and any guest.

### What it reads

The whole disk, including free space and blocks that were never written.

### What it writes

Every byte of the disk. A used-block copy that cannot list a partition writes that partition the same way.

### When v2v uses it

- A vSphere disk on an NFS datastore. vSphere cannot say which blocks of such a disk are in use, so the first copy reads the disk whole. A disk for which vSphere has no change ID is read whole for the same reason.
- A partition that a used-block copy cannot list: XFS, swap, a vfat partition, a partition inside LVM or software RAID, a partition type v2v does not know, an ext4 file system that v2v refuses (see Method 2), and an ext4 file system whose copy fails the check after the copy.

### Time and downtime

The copy time is the disk size divided by the speed of the path. A vSphere disk on NFS was read at about 143 MB/s per disk over 8 connections across regions. A Classic server's disk was read at about 200 MB/s. The Classic plan warns with an upper bound: a 4.0 TB disk read whole takes up to 17.4 hours at 64 MB/s or up to 5.0 hours at 224 MB/s. A cold move keeps the source stopped for all of that time. A warm vSphere move reads the first copy while the VM runs, so only the changes made after the first copy add to the stop.

### Limits

The time is the same for an empty disk and a full one.

## Method 2: Used-block copy

A used-block copy reads and writes only the blocks that hold data. It needs a list of those blocks. v2v gets the list from three places, and each one is checked before the copy trusts it.

### What it reads

The blocks in use, and a few areas that a file system needs even when no file uses them: the file system's own tables, and the first mebibyte of each partition. For the rest of the disk outside an ext4 partition, such as the partition table, it reads the whole area.

### What it writes

The same blocks. A volume that is new and blank reads as zeros, so the blocks that v2v does not write need no copy. A boot volume is different. It starts from a stock image, which leaves the stock image's data in the first 64 GiB of the volume. On a boot disk v2v therefore writes zeros over every gap inside the first 64 GiB. Beyond 64 GiB the volume is blank, and v2v writes nothing there.

### Where the list comes from

- **vSphere on VMFS.** vSphere reports the areas of a disk that are in use. The list is exact. v2v writes zeros to the gaps of the boot disk.
- **Classic cold move, ext4.** The worker reads the partition table and the block bitmaps of each ext4 partition itself. It does not mount the partition and does not ask the kernel for a list. It adds the file system's metadata areas and the first mebibyte of the partition. It checks bitmap checksums when the file system has them.
- **Classic warm move, first copy.** The agent asks the Linux kernel for the extents of each mounted file system. A list that holds fewer bytes than the file system reports as used is not believed, and the agent reads the partition whole.

### When a used-block copy falls back to a whole-disk copy

The worker reads a partition whole, and writes the reason to the move log, in these cases:

- The partition is XFS, swap, vfat or any type other than ext4, or it sits inside LVM or software RAID.
- The ext4 file system has a journal that needs recovery, an error flag, a feature v2v does not know, bigalloc, a bad bitmap checksum, a read error, no journal and a dirty state, or a block count in the bitmaps that differs from the file system's free count by more than 256 blocks plus 0.1 per cent.
- The worker has no `e2fsck`. Without it the copy cannot be checked, so every ext4 partition is read whole.
- After the copy, a read-only `e2fsck -fn` on the written partition reports a problem. The partition is copied again, whole.

The partition table of a disk may be unreadable. Then the worker reads the whole disk. A refusal for one partition does not make the other partitions of the disk whole.

### Time and downtime

The copy time is the used data divided by the speed, plus the time to write zeros to the gaps of a boot disk, plus the time of the check. A Classic cold move keeps the server stopped for all of it. A lab move of a Classic virtual server with three disks that total 56 GB wrote 39.5 GB instead of 55.8 GB, and the copy step took 3 minutes 37 seconds instead of 4 minutes 40 seconds. A lab move of a Classic bare metal server with one 4.0 TB disk copied 70.3 GB and zeroed 64.6 GB, which is 3.4 per cent of the disk, and the copy step took 16 minutes 26 seconds.

### Limits

- Only ext4 has a reader for Classic cold moves. XFS is read whole until an XFS reader exists.
- The list of the 4.0 TB server's root file system was 68.5 GB for 4.3 GB of files. The cause is not confirmed. A 3.6 TB ext4 file system with the default of one inode for each 16 KiB has about 250 million inodes, whose tables take about 64 GiB. The block bitmaps count those tables as used even if the file system never wrote them. [Issue 681](https://github.com/neil1taylor/vsphere-2-vpc/issues/681) tracks confirming this and skipping the tables.
- The 64 GiB of zeros on a boot disk is written, not skipped. A small disk gains little from a used-block copy.

## Method 3: File-level copy

A file-level copy walks the files of a file system and copies each one, as `rsync` does. v2v does not copy a guest this way, for any source. It reads and writes disks.

- A file-level copy runs from inside the guest and needs a login to it. The first design of v2v kept that out of scope, because it needs an agent in every guest and tests against every operating system update. The Classic warm move adds an agent, but the agent reads blocks, not files.
- Tools that find changes by watching files do not say where on the disk a change is. The design of the Classic agent rejected the Linux file event interfaces (`fanotify` and `inotify`) and the NTFS change journal as the tracker for that reason. It uses the NTFS change journal only to narrow the first look after a reboot of a Windows guest.

Some other migration tools sync at file level. RackWare RMM does. Its sync engine logs in to each guest over SSH, or over SMB for Windows. [IBM's guide to moving Classic Block Storage and File Storage to VPC](https://cloud.ibm.com/docs/classic-to-vpc?topic=classic-to-vpc-data-migration-classic-to-vpc) gives `rsync` as the way to copy the data of a Classic network storage volume. A Classic server's attached Block Storage or File Storage volume is not a disk of the server, and v2v does not copy it. The plan refuses a server with such a volume until you set `classic.acceptNetworkStorageLeft: true`, which says the volume stays in Classic.

## Method 4: Changed-block copy

A changed-block copy is the method of a warm move. The first copy runs while the source runs. Then repeated passes copy only the blocks that were written since the last pass. The last pass runs after the source stops.

### What it reads

The first copy is a used-block copy or a whole-disk copy. Each pass after that reads only the blocks that the tracker marked as written.

### How blocks are tracked

- **A vSphere VM.** vCenter keeps a change ID for each disk. v2v takes a snapshot for each pass, asks vSphere which areas changed between the snapshot of the last pass and the new one, reads those areas through the NFC protocol and removes the snapshot. Nothing is installed in the guest. A change in the size of a disk, or a reset of change tracking, makes the next copy a full copy.
- **A Classic Linux server.** An agent runs in the guest. It loads a small eBPF program into the kernel, which marks every block that a write completes on, in a table in kernel memory. The agent sends the marked blocks to the worker over TLS, every 10 seconds by default. A kernel older than 5.14 gets no tracker. After a reboot, a crash, lost marks or on such a kernel, the agent reads every block of each disk locally, hashes it and sends only the blocks whose hash differs from the hash the worker kept. That costs one read of the disk on the source, not a transfer, and on a kernel older than 5.14 the final stop includes that read.

### Switchover and downtime

1. You start the switchover.
1. v2v runs catch-up passes until the next pass is predicted to take less than the final-pass limit. The default limit is 5 minutes for a vSphere move and 60 seconds for a Classic agent move. After 8 catch-up passes (the default) that are still too long, v2v abandons the switchover without stopping the source, and the timed copies carry on.
1. v2v stops the source. A vSphere VM is shut down through VMware Tools, or powered off if Tools does not respond. On a Classic server, the agent freezes every mounted file system, so that no write is acknowledged and lost, and sends the last blocks.
1. The worker converts the guest, and v2v creates and starts the new server.

The stop is the final pass, the conversion, and the start of the new server. In lab moves the stop of a vSphere Linux VM was 1 minute 45 seconds, the stop of a Windows VM was 4 minutes 10 seconds to 4 minutes 32 seconds, and the stop of a Classic Linux server was about 2 minutes 17 seconds to 2 minutes 36 seconds.

### Limits

- The agent move works only for Linux Classic servers and only to a VPC virtual server. A Windows agent is not built, and a plan for an agent move to a bare metal target is refused.
- The agent dials out from the Classic server to the worker on TCP port 9443, so the Classic server and the worker must reach each other, for example through a Transit Gateway.
- The first copy of a Classic server's disk that the kernel's list cannot cover is read whole. The lab move in the warm tutorial read both partitions whole.
- A vSphere warm move needs change tracking on the VM, and the VM must have no snapshots when v2v switches it on.

## Method 5: Export image, convert, import

This method reads a disk image file, converts the file to a raw disk and writes it to the volume. The source's own tools make the file. v2v does not read the running guest.

### What it reads

One image file for each disk: a VMDK from an OVA file, a VHDX from a Hyper-V host, a disk image from an OpenShift Virtualization export, or a VHD from a Classic image export.

### What it writes

The raw disk. `qemu-img convert` does the writing. On a bare metal target it also writes the zeros (`-S 0`), so every byte of the drive is written.

### How each source gives the file

- **OVA.** You give the HTTPS address of the OVA file, and a SHA-256 checksum if you have one. The worker downloads the whole file to a scratch volume, checks it and converts each VMDK onto its volume with `qemu-img`. The source machine is not involved.
- **Hyper-V.** The worker mounts the host's SMB share read-only and converts each VHDX with `qemu-img`. The VM must be off. The plan can ask v2v to shut it down.
- **OpenShift Virtualization.** v2v stops the VM, or you stop it first, then asks the cluster for an export of the VM. The worker downloads each disk image from the export and writes it as the bytes arrive. Nothing is stored first, and a compressed image is checked end to end.
- **Windows Classic server.** A Windows server cannot be read from a rescue system. v2v shuts the server down and asks Classic to capture an image template of its disks. Classic exports the image to a bucket that the move made in Object Storage. The worker downloads each VHD from the direct Object Storage endpoint and converts it onto the volume. Capturing the template takes the server down for about 4 to 6 minutes. After that the tool powers it off again and it stays off until the new server runs.

### Time and downtime

The copy time is the size of the image file divided by the speed of the download and the conversion. For a Windows Classic server the plan estimates 56 MB/s for the export and 50 MB/s for the read. The lab move of a server with 200 GiB of disks took about 57 minutes. A source that is a file, an OVA, has no downtime. Hyper-V, OpenShift Virtualization and Windows Classic sources are off for the copy.

### Limits

The copy is a whole-image copy, so the time depends on the image size, not on the used data. The move needs room for the image: a scratch volume for an OVA, a bucket for a Classic image. A Windows Classic server moves only to a VPC virtual server.

## Which method each move path uses

Table 2 maps every move path to its method. The conversion of the guest follows the copy in every path and is not part of the copy.

| Move path | Copy method | Source during the copy | Page |
|---|---|---|---|
| vSphere cold, datastore on VMFS | Used-block copy from the list that vSphere gives; zeros on the boot disk | VM off | [Move a machine with several disks using v2v on IBM Cloud](several-disks.md) |
| vSphere cold, datastore on NFS | Whole-disk copy | VM off | [Move a machine with several disks using v2v on IBM Cloud](several-disks.md) |
| vSphere warm | First copy as in the two rows above, then changed-block copy through vCenter's change IDs | VM runs until the final pass | [Plan and watch a VM move in the v2vd web interface](web-interface.md) |
| vSphere to a VPC bare metal server | The same copy as to a virtual server, with zeros written to every gap, so the drive equals the disk | As above | [Move a VM to an IBM Cloud VPC bare metal server with v2v](bare-metal.md) |
| Classic Linux virtual server, cold | Used-block copy of ext4 partitions, whole-disk copy of the rest | Stopped, in the rescue system | [Move a Classic virtual server to IBM Cloud VPC with v2v](tutorial-classic-vsi.md) |
| Classic Linux server, warm | Used-block or whole first copy, then changed-block copy through an agent | Runs until the final pass | [Move a running Classic Linux server to VPC with v2v](tutorial-classic-linux-warm.md) |
| Classic Windows virtual server | Export image, convert, import | Off from the capture | [Move a Windows Classic server to IBM Cloud VPC with v2v](tutorial-classic-windows-vsi.md) |
| Classic bare metal server, Linux, cold | Used-block copy of ext4 partitions, whole-disk copy of the rest | Stopped, in the rescue system | [Move a Classic bare metal server to VPC with v2v](tutorial-classic-bm.md) |
| OVA file | Export image, convert, import | A file; no source machine | [Move a VM to an IBM Cloud VPC bare metal server with v2v](bare-metal.md) for a bare metal target |
| Hyper-V VM | Export image, convert, import | VM off | [Move a VM to an IBM Cloud VPC bare metal server with v2v](bare-metal.md) for a bare metal target |
| OpenShift Virtualization VM | Export image, convert, import | VM off | [Move a VM to an IBM Cloud VPC bare metal server with v2v](bare-metal.md) for a bare metal target |
| Veeam backup | `virt-v2v` reads the presented restore point and converts as it writes; v2v gives it no block list | The backed-up machine is not touched | [Move a Veeam backup to IBM Cloud VPC with v2v](veeam-moves.md) |

Table 2: The copy method of each move path

A Classic source cannot move to a VPC bare metal server, and a Veeam backup cannot either. Only vSphere, OVA, Hyper-V and OpenShift Virtualization sources can.

## Next steps

- [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md), to see the time warning that each Classic plan gives
- [Move Classic servers to VPC with v2v: four tutorials](tutorials-index.md)
- [Find out why a move failed in v2v and what to do next](failed-move.md)
