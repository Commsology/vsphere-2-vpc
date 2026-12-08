# Move a Classic virtual server to IBM Cloud VPC with v2v

Plan with the v2v command, start in the v2vd web interface, and watch a cold move of a Linux Classic virtual server's disks into a new VPC virtual server.

Time: 1 hour, including the wait for the move. The move took 16 minutes 3 seconds for a server with three disks that total 52 GiB.

By the end you have a VPC virtual server that holds the same disks as the Classic virtual server, with the same files. You also know that the tool powers the Classic server off after the move, and how to start it again to compare.

![The control server in the VPC checks the plan, creates a worker and three volumes, and stops the Classic virtual server in fra02 and starts it in its rescue system. The worker reads the three disks across the Transit Gateway and writes them to the volumes, then converts the guest. The control server starts the new virtual server on the volumes, deletes the worker and powers the Classic server off.](images/classic-vsi-move.drawio.svg)

[Download the editable diagram](images/classic-vsi-move.drawio.svg). Bold labels show what the move creates. Each number in the diagram matches a numbered step below. The diagram uses the VPC server icon for the Classic server, because the IBM2 set has no icon for a Classic virtual server.

The diagram shows the path in seven numbered steps. They group the twelve steps of Table 1 in Step 6.

1. The control server, which runs `v2vd`, checks the plan.
1. The control server creates the worker, a temporary VPC server, and the three volumes.
1. The control server stops the Classic server and starts it in its rescue system, through the Classic API.
1. The worker reads the three disks across the Transit Gateway.
1. The worker writes the disks to the volumes.
1. The worker converts the guest for VPC.
1. The control server starts the new server on the volumes, deletes the worker, and powers the Classic server off.

## Terms used in this page

- **Control server:** the always-on VPC virtual server that runs `v2vd`. Other pages call it the control VSI.
- **Classic virtual server:** a virtual server in IBM Cloud Classic infrastructure. It has local disks, a private address and a public address. Its Classic id is the number that `ibmcloud sl vs list` shows in the `id` column.
- **VPC virtual server:** a virtual server in an IBM Cloud Virtual Private Cloud (VPC). It boots from a boot volume and has data volumes.
- **v2vd:** the server program that plans and runs moves. It runs on the control server.
- **v2v:** the command that talks to `v2vd`. A move started with `v2v` or in the web interface is the same move.
- **Plan:** a file that says what a move creates: the new server's name, profile, image, subnet, security groups and SSH key, and the worker. `v2v plan` checks it and writes it.
- **Cold move:** a move that copies the disks of a server that is stopped for the whole copy, so the disks do not change while they are read.
- **Rescue system:** a system that IBM starts in memory on a Classic server, so its disks can be read while its own system is not running. Powering the server off discards it.
- **Worker:** the temporary VPC server that reads the disks, writes them to the new volumes and converts the guest. `v2vd` deletes it when the move ends.
- **Transit Gateway:** an IBM Cloud service that connects a VPC to Classic infrastructure over the private network.
- **Classic source:** the connection that `v2vd` holds to the Classic API of your account. `v2v sources list` shows it with the name `classic`. The option `--source classic-vsi` of `v2v plan` is not that name: it says that the machine is a Classic virtual server.
- **Access group:** the IBM Cloud IAM group whose members may sign in to `v2vd`.
- **Profile:** the size of a VPC server, such as `cx3d-2x5` (2 vCPU). The plan chooses the smallest profile that covers the Classic server's CPU and memory.
- **Stock image:** the IBM-provided image that gives the new server its operating system licence. The move writes the Classic disks over it.
- **Move id:** the eight-character id of a move, such as `5bddf7dd`. Your move has its own id; use it wherever the page shows `5bddf7dd`.
- **Saved plan:** a plan that `v2vd` keeps. The web interface lists saved plans and can start one.
- **Certificate fingerprint:** the SHA-256 value of the certificate that `v2vd` serves. The `v2v` command compares it with the certificate it receives.

## Before you begin

- A working `v2vd` with a Classic source, a control server in a VPC that the Transit Gateway connects to Classic, an access group and a worker image: [Set up v2vd to move IBM Cloud Classic servers to VPC](setup-v2vd-for-classic-moves.md). This page uses the names from that page: the VPC `v2v-lab-vpc`, the subnet `v2v-lab-subnet`, the security group `v2v-lab-sg`, and the SSH key `v2v-lab-key`, whose private key file `v2v-lab-key` signs in to the control server.
- A computer that runs the `v2v` command, the IBM Cloud CLI and a browser. Every command in this page runs on that computer. The commands that sign in to a server reach it through the control server, because the private address of a Classic or new server is reachable from the control server and not from your computer.
- The IBM Cloud CLI plug-ins `sl` and `vpc-infrastructure`, and a login that sets the region and the resource group. Every `ibmcloud` command in this page needs it:

```sh
ibmcloud login --apikey @<API key file> -r eu-de -g vsphere-2-vpc-rg
```

- An IBM Cloud API key of a user, or a service ID, that is in `v2vd`'s access group. The web interface and the `v2v` command both use it.
- A Classic virtual server that runs Linux and is started. Its root password must be recorded in Classic. [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md) lists what refuses a plan.
- Files on the Classic server to compare after the move. This page uses `/data/payload.bin`, `/root/payload-root.bin` and `/data/marker.txt`.
- The address of the control server, its certificate fingerprint and the key, set for the command line. Replace the values with your own; Step 6 of the set-up page shows where each comes from:

```sh
export V2V_URL=https://<control server address>:8443
export V2V_TLS_FINGERPRINT=<certificate fingerprint of v2vd>
export IC_API_KEY=<your API key>
```

The Classic server in this page is `v2v-lab-lin`, Ubuntu 24.04, with a 25 GB boot disk, a 2 GB swap disk and a 25 GB data disk, in the Frankfurt data centre `fra02`. Its Classic id is 160612154. The VPC is `v2v-lab-vpc`, zone `eu-de-3`, in resource group `vsphere-2-vpc-rg`.

## Step 1: Record the checksums on the Classic server

The checksums on the Classic server are the reference for the new server. Record them before the move, because the move leaves the Classic server off. The command reaches the Classic server through the control server. Replace the key file of the Classic server and the addresses with your own:

```sh
ssh -o IdentitiesOnly=yes -i <Classic server key file> -o ProxyCommand="ssh -o IdentitiesOnly=yes -i v2v-lab-key -W %h:%p ubuntu@<control server address>" root@<Classic private address> 'cat /data/marker.txt; sha256sum /data/payload.bin /root/payload-root.bin /data/marker.txt'
```

The command prints the marker file and the three checksums. Keep the checksums for Step 8:

```
v2v lab marker 2026-12-05T00:59:22Z
c780b448f11c4e8360742fc695d683b06c28b16fb76da9316fdd982d4bec34d4  /data/payload.bin
1ed7e4d42fd1f17942b06ceffd631d6dd8ecce413aca9238fa3a18bd55fc78ed  /root/payload-root.bin
9f68538ca301b2c3a93aaf28d134e0a7370c8f874c16894fcd798cec47a37e60  /data/marker.txt
```

## Step 2: Sign in to the web interface

The web interface is served by `v2vd`. It sets a session cookie with the `Secure` attribute, so the browser keeps the cookie only for an `https://` address or for `localhost`. Open the address of the control server, `https://<control server address>:8443`, or open `https://localhost:8443/` through an SSH tunnel to the control server ([Plan and watch a VM move in the v2vd web interface](web-interface.md) describes both). `v2vd` serves a self-signed certificate unless you set one, so the browser warns about it. Compare the fingerprint in the warning with the one in `V2V_TLS_FINGERPRINT`, then accept it.

Enter your IBM Cloud API key and select **Sign in**. `v2vd` exchanges the key with IBM Cloud IAM, checks that you are in its access group, sets the session cookie and keeps neither the key nor the token.

![The v2vd sign-in page asks for an IBM Cloud API key and has a Sign in button.](images/classic-vsi-01-sign-in.png)

After the sign-in, the page opens the **Moves** list.

## Step 3: Check that v2vd can read the Classic source

A Classic source is one that `v2vd` reads from the Classic API. Without it, a plan for a Classic server is refused. List the sources from the command line:

```sh
v2v sources list
```

The output lists a source of kind `classic` that answered the last reachability check. The lab's `v2vd` also has a vSphere source, `vcenter`:

```
NAME     KIND     ADDRESS                                   CERTIFICATE  DEFAULT  STATE   REACHABLE
vcenter  vcenter  https://vcenter.example.com               pinned       yes      active  yes
classic  classic  https://api.softlayer.com                 ca           yes      active  yes
```

Select **Sources** in the navigation of the web interface. The page lists the same two sources, and the `classic` source has the tag **Reachable**.

![The Sources page lists a vCenter source and a Classic source. Both have the tag Reachable and are active.](images/classic-vsi-02-sources.png)

## Step 4: Make the plan with the v2v command

`v2vd` saves every plan it makes, and the web interface lists the saved plans. Make the plan with the command. Each option names one thing:

- `--source classic-vsi` reads the server from the Classic API.
- `--vm 160612154` is the Classic id of the server, from the `id` column of `ibmcloud sl vs list`.
- `--subnet v2v-lab-subnet` is the name of the VPC subnet that the new server goes in. `ibmcloud is subnets` lists the names.
- `--security-group v2v-lab-sg` is the name of a security group in that subnet's VPC. The new server and the worker both get it, and it must allow SSH from the control server. `ibmcloud is security-groups` lists the names.
- `--ssh-key v2v-lab-key` is the name of an SSH key in the region. `ibmcloud is keys` lists the names.
- `--worker-prebuilt` says that the worker image, which `v2vd` is set up with, already holds every package, so the worker needs no package source.
- `--tag project:vsphere-2-vpc` is a tag on every resource the move makes.
- `-o plans/classic-lin7.yaml` is the file the plan is written to. Create the folder `plans` first.

```sh
mkdir -p plans
v2v plan --source classic-vsi --vm 160612154 --subnet v2v-lab-subnet --security-group v2v-lab-sg --ssh-key v2v-lab-key --worker-prebuilt --tag project:vsphere-2-vpc -o plans/classic-lin7.yaml
```

The command checks the plan and prints every warning. The output shows six warnings and the line that names the plan file. The plan has three disks, because it leaves out the 64 MB configuration disk and the CD device. The warning about the copy prints the disk total as 56 GB, in decimal gigabytes; that is the 52 GiB of the three disks:

```
warning: the Classic server v2v-lab-lin.v2v.lab keeps billing, with its licence, until its owner cancels it in Classic; the tool never cancels it, and VPC bills the new server's own licence from its stock image, so the server is paid for twice until you cancel the Classic one (note-classic-double-licence)
warning: the Classic server v2v-lab-lin.v2v.lab is off for the whole copy: for its 56 GB of disks, about 15 minutes at 64 MB/s or about 4 minutes at 224 MB/s, plus the rescue start, the conversion and the start of the new server; the rates were measured on paths inside VPC, not from a Classic rescue system, so the real time may differ (note-classic-cold-stop)
warning: the new server's card gets a MAC address VPC chooses (the source's: <MAC address of the private card>, <MAC address of the public card>); Linux network settings that name the old address are rewritten, but software licensed to a MAC address must be licensed again (plan-mac-changes)
warning: the Classic server has a configuration disk, device 7 (v2v-lab-lin - Metadata, 64 MB), which the plan leaves out: VPC makes its own configuration disk for the new server, so it is not copied (note-classic-config-disk-left)
warning: Classic reports the boot disk of the Classic server as 25 GB, but the real disk is a little larger, so the new boot volume is 26 GB; the other volumes keep the size Classic reports (note-classic-boot-volume-larger)
warning: the Classic server has a CD device, device 3 (the rescue ISO that stays mounted after a rescue), which the plan leaves out because it is not a disk (note-classic-cd-left)
wrote plans/classic-lin7.yaml: move v2v-lab-lin to v2v-lab-lin on cx3d-2x5, 3 disks
```

The second warning gives the time of the copy at two rates. In the move below the copy of the disks took 5 minutes 10 seconds, faster than the 64 MB/s rate. The Classic server was off from the move's fifth step until the new server ran. About 11 minutes of that was the start of the rescue system and the copy, and the rest was the conversion and the start of the new server: the steps from `5-stop-source` to `10-confirm` in Table 1 total about 12 minutes 37 seconds. The angle-bracket values in the output, such as the MAC addresses, replace values that were removed from the page. [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md) explains each warning.

## Step 5: Open the saved plan and start the move

Select **Saved plans** in the navigation of the web interface. The page lists the plans newest first. The plan from Step 4 is the first row, with source `classic-vsi`. Select **Check again** in the first row. `v2vd` checks the plan against the account as it is now. The page shows "No reason to refuse" and then lists the warnings.

![The Saved plans page lists plans for v2v-lab-lin from the source classic-vsi. Each row has Check again and Open.](images/classic-vsi-04-saved-plans.png)

![Under the first plan, a notice says no reason to refuse and v2vd would accept this plan now. The warnings follow, starting with the double licence warning.](images/classic-vsi-05-plan-check.png)

Select **Open** in the first row. The page opens the plan at the **Review** step, with the new server's name, profile, stock image, SSH key, security groups and worker. The **Summary** panel counts the disks, the refusals and the warnings. Select **Next**. The **Start** step shows the mode, which is the plan's and cannot change here, and lists the warnings. Select **Start move**. This stops the Classic server for the whole copy.

The page opens the move page for the new move, `5bddf7dd`, with the status `running`.

## Step 6: Watch the move

The **Log** tab of the move page grows as the move writes it. The log shows each step start and finish and the first note, that the Classic server was started into its rescue system.

![The Log tab shows time-stamped lines from move start to the start of step 5-rescue-login, including the note that the Classic server v2v-lab-lin was started into its rescue system.](images/classic-vsi-08-log-running.png)

The same move shows in the `v2v` command. The status is `running` while steps remain and `succeeded` when the move has finished:

```sh
v2v move status 5bddf7dd
```

Table 1 lists the steps and the times of this move, as the status output and the **Overview** tab show them.

| Step | What it does | Time |
|---|---|---|
| `1-plan-check` | Checks the plan against the account and the Classic server | 5 s |
| `2-worker` | Creates the worker, a temporary VPC server | 2 min 22 s |
| `3-volumes` | Creates the boot volume and two data volumes | 39 s |
| `4-attach` | Attaches the volumes to the worker | 17 s |
| `5-stop-source` | Stops the Classic server and starts it in its rescue system | 2 s |
| `5-rescue-login` | Waits until the rescue system answers and signs in | 5 min 25 s |
| `6-fetch` | Reads the three disks and writes them to the volumes | 5 min 10 s |
| `7-convert` | Converts the guest for VPC | 1 min 2 s |
| `8-detach` | Detaches the volumes from the worker | 7 s |
| `9-vsi` | Creates the new server on the volumes | 15 s |
| `10-confirm` | Waits until the new server answers | 36 s |
| `11-finish` | Deletes the worker and its temporary resources | 1 s |

Table: Steps of move 5bddf7dd and their times

![The Steps table of the Overview tab lists steps 1-plan-check to 10-confirm with start, end and time. Every status is done.](images/classic-vsi-09-steps-done.png)

## Step 7: Read the resources and the notes of the move

When the move has finished, the top of the move page shows the status `succeeded`, the move's time, and the name, zone, profile and subnet of the new server.

![The move page of move 5bddf7dd shows the status succeeded, a cold move from classic-vsi, the new server v2v-lab-lin in zone eu-de-3 on subnet v2v-lab-subnet with profile cx3d-2x5.](images/classic-vsi-10-overview-done.png)

The **Resources** tab lists every resource the move made. The worker, its boot volume, its reserved address, the temporary SSH key and a temporary server named `v2v-5bddf7dd-tmp` are `deleted`. The three volumes and the new server are `kept`, because they are the result of the move.

![The Resources tab lists the temporary SSH key, worker boot volume, reserved address and worker as deleted, and the new boot volume as kept, part of the new server.](images/classic-vsi-11-resources-done.png)

The full status of the move in the `v2v` command lists the same resources, and then the notes. The notes are the record of what the move did to the disks and to the guest:

```sh
v2v move status 5bddf7dd
```

The output shows `succeeded`, then the resources and the notes. This is the captured output without its step lines and without its last note, which Step 9 explains:

```
move 5bddf7dd of v2v-lab-lin: succeeded
started 2026-12-05T05:22:51Z
resources:
  ssh-key   v2v-5bddf7dd-key             deleted      r010-00000000-0000-4000-8000-000000000004
  volume    v2v-5bddf7dd-worker-boot     deleted      
  reserved-ip v2v-5bddf7dd-worker-ip       deleted      02d7-00000000-0000-4000-8000-000000000005
  instance  v2v-5bddf7dd-worker          deleted      02d7_00000000-0000-4000-8000-000000000006
  volume    v2v-5bddf7dd-boot            kept         r010-00000000-0000-4000-8000-000000000007
  volume    v2v-5bddf7dd-data0           kept         r010-00000000-0000-4000-8000-000000000008
  volume    v2v-5bddf7dd-data1           kept         r010-00000000-0000-4000-8000-000000000009
  instance  v2v-5bddf7dd-tmp             deleted      02d7_00000000-0000-4000-8000-000000000010
  instance  v2v-lab-lin                  kept         02d7_00000000-0000-4000-8000-000000000011
note: the Classic server v2v-lab-lin was stopped (stopped) and started into its rescue system
note: disks of the Classic server share one size (device-0, device-2); the rescue system's disks were matched to the plan's in name order, and the conversion checks the result
note: disk device-0 of the Classic server was read from its rescue system and written, 26843701248 bytes
note: the volume was cleared after the data of disk device-0 (1073586176 bytes zeroed), so nothing an earlier user of the storage left there is read as part of the guest
note: disk device-1 of the Classic server was read from its rescue system and written, 2147483648 bytes
note: the volume was cleared after the data of disk device-1 (2097152 bytes zeroed), so nothing an earlier user of the storage left there is read as part of the guest
note: disk device-2 of the Classic server was read from its rescue system and written, 26843545600 bytes
note: the volume was cleared after the data of disk device-2 (0 bytes zeroed), so nothing an earlier user of the storage left there is read as part of the guest
note: the guest's disk holds Ubuntu 24.04, matching the stock image ibm-ubuntu-24-04-5-minimal-amd64-3
note: the guest read found that cloud-init sets up the network: it is installed and nothing in the guest turns it off; enable links found in the guest: /etc/systemd/system/cloud-init.target.wants/cloud-init-local.service, /etc/systemd/system/cloud-init.target.wants/cloud-init.service
note: the Classic guest's network was rewritten for the one VPC card, which takes its address by DHCP: the private card is named and set up by cloud-init at first boot (it was eth0); the public card, Classic's fixed routes and any bond of the private ports are gone from /etc/netplan/50-cloud-init.yaml (originals in /var/lib/v2v/net-backup)
note: serial console login was enabled in the guest: the kernel argument console=ttyS0,115200 was added next to any console= arguments the guest had, and serial-getty@ttyS0 was enabled, so the VPC serial console shows a login prompt; with ttyS0 last, the emergency shell and disk passphrase prompts appear on the serial console
```

The notes say what the move did:

- The rescue system's disks are matched to the plan's by size, in name order, because the Classic disks `device-0` and `device-2` have the same size. The conversion checks the result.
- In this run each disk was written whole, because the build used here copied every byte. A later build copies only the blocks that each ext4 file system uses and reads other partitions, such as swap, whole. A later run of the same server with that build wrote 39.5 GB of the 55.8 GB of disks and took 3 minutes 37 seconds for the fetch step, against 5 minutes 10 seconds here. See [Understand how v2v copies a disk to IBM Cloud VPC](how-a-disk-is-copied.md). The volume is cleared after the disk's data, so nothing that an earlier user of the storage left there is part of the guest. The boot volume is larger than the disk, so 1073586176 bytes after the disk were zeroed.
- The guest is Ubuntu 24.04, the same as the stock image that gives the new server its licence.
- The network of the guest is rewritten for the one VPC card, which takes its address by DHCP. The public card of Classic and its fixed routes are gone.
- Serial console login is enabled, so the VPC serial console shows a login prompt.

## Step 8: Check the new server's disks

The new server keeps the accounts and the authorised SSH keys of the Classic guest, so the key that you used to sign in to the Classic server signs in to the new server. Run the command on your computer, through the control server, at the private address that the **Overview** tab shows. It prints the host name, the marker file, the checksums of the three files, the disks, and the address of the card:

```sh
ssh -o IdentitiesOnly=yes -i <Classic server key file> -o ProxyCommand="ssh -o IdentitiesOnly=yes -i v2v-lab-key -W %h:%p ubuntu@<control server address>" root@<new server address> 'hostname; cat /data/marker.txt; sha256sum /data/payload.bin /root/payload-root.bin /data/marker.txt; lsblk -o NAME,SIZE,TYPE,MOUNTPOINT; ip -br addr show scope global'
```

The output shows the host name `v2v-lab-lin`, the marker, three checksums equal to the ones from Step 1, the boot disk `vda` with `/boot` and `/` mounted, the 25 GB data disk `vdd` mounted on `/data`, and the swap disk. The new server has one card, `ens3`, with an address from the VPC subnet:

```
v2v-lab-lin
v2v lab marker 2026-12-05T00:59:22Z
c780b448f11c4e8360742fc695d683b06c28b16fb76da9316fdd982d4bec34d4  /data/payload.bin
1ed7e4d42fd1f17942b06ceffd631d6dd8ecce413aca9238fa3a18bd55fc78ed  /root/payload-root.bin
9f68538ca301b2c3a93aaf28d134e0a7370c8f874c16894fcd798cec47a37e60  /data/marker.txt
NAME    SIZE TYPE MOUNTPOINT
vda      26G disk 
├─vda1    1G part /boot
└─vda2   25G part /
vdb    60.5G disk 
vdc      10G disk 
└─vdc1    2G part [SWAP]
vdd      25G disk /data
vde     368K disk 
vdf      44K disk [SWAP]
ens3             UP             <new server address>/26 metric 100
```

The disk `vdc` holds the Classic server's 2 GB swap disk on a 10 GB volume, as the plan's disk line shows. The disks `vdb`, `vde` and `vdf` are not disks of the Classic server. VPC attaches them to the new server, and the move does not use them.

## Step 9: Start the Classic server again and compare

After a successful move the tool powers the Classic server off, so that two copies of the guest never run. The move records the note `note-classic-source-powered-off`: "the Classic server v2v-lab-lin was powered off after the move succeeded, so two copies never run; it still bills in Classic until you cancel it there". If the power off fails, the move still succeeds and records the warning `classic-source-power-off-failed`, and you power the server off by hand. Powering off discards the rescue system, so the next power on starts the server's own system ([Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md) describes this).

To compare the two copies, start the Classic server with the Classic API call `powerOn`:

```sh
ibmcloud sl call-api SoftLayer_Virtual_Guest powerOn --init 160612154
```

When the server answers, run the checksums on it, through the control server as in Step 1, and read where its root file system is:

```sh
ssh -o IdentitiesOnly=yes -i <Classic server key file> -o ProxyCommand="ssh -o IdentitiesOnly=yes -i v2v-lab-key -W %h:%p ubuntu@<control server address>" root@<Classic private address> 'findmnt -n -o SOURCE /; cat /data/marker.txt; sha256sum /data/payload.bin /root/payload-root.bin /data/marker.txt'
```

The root file system is `/dev/xvda2`, the Classic guest's own boot partition, and the three checksums equal the checksums from Step 1 and from the new server in Step 8:

```
/dev/xvda2
v2v lab marker 2026-12-05T00:59:22Z
c780b448f11c4e8360742fc695d683b06c28b16fb76da9316fdd982d4bec34d4  /data/payload.bin
1ed7e4d42fd1f17942b06ceffd631d6dd8ecce413aca9238fa3a18bd55fc78ed  /root/payload-root.bin
9f68538ca301b2c3a93aaf28d134e0a7370c8f874c16894fcd798cec47a37e60  /data/marker.txt
```

Both servers now run the same guest with the same files. Two copies of the guest are running, one in Classic and one in VPC, because this step started the Classic server by hand. Power the Classic server off again when the comparison is done, with `ibmcloud sl call-api SoftLayer_Virtual_Guest powerOff --init 160612154`.

The **Moves** list shows the move with the status `succeeded` and the address of the new server.

![The Moves list shows move 5bddf7dd and move 523731ee as succeeded cold moves from classic-vsi, and earlier moves that fell back or failed.](images/classic-vsi-12-moves-list.png)

## Next steps

Clean up what you made. The command removes the new server, and in one run VPC also removed the three volumes that the move had made, because they were attached to it as its boot and data volumes:

```sh
ibmcloud is instance-delete v2v-lab-lin -f
```

List the instances and the volumes afterwards to check that `v2v-lab-lin` and the three volumes named `v2v-<your move id>-boot`, `-data0` and `-data1` are gone. If the volumes remain, delete each with `ibmcloud is volume-delete`:

```sh
ibmcloud is instances
ibmcloud is volumes --resource-group-name vsphere-2-vpc-rg
```

The Classic server keeps billing, with its licence, until its owner cancels it in Classic. The tool never cancels it. `v2vd` keeps the saved plan and the move record, and they cost nothing. The plan file `plans/classic-lin7.yaml` on your computer is only a copy of the saved plan, and you can delete it. To remove the control server and what the set-up page made, follow the next steps of that page.

- [Set up v2vd to move IBM Cloud Classic servers to VPC](setup-v2vd-for-classic-moves.md)
- [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md)
- [Plan and watch a VM move in the v2vd web interface](web-interface.md)
- [Find out why a move failed in v2v and what to do next](failed-move.md)
- [Understand how v2v copies a disk to IBM Cloud VPC](how-a-disk-is-copied.md), for the used-block copy and the whole-disk copy that a cold Classic move uses
