# Move a Windows Classic server to IBM Cloud VPC with v2v

Plan with the v2v command, start in the web interface, and watch a cold move of a Windows Server 2022 Classic server into a VPC server.

Time: 1 hour 15 minutes, including the wait for the move. The move took about 57 minutes for a server with two disks that total 200 GiB.

By the end you have a VPC virtual server that holds the same C: and E: drives as the Classic virtual server, with the same files. You also know that the tool powers the Classic server off, how to read the new Administrator password, and how to start the Classic server again.

![The control server in the VPC checks the plan, creates a worker and two volumes, shuts the Classic virtual server in fra02 down and asks Classic to capture an image. Classic exports the image to a bucket of the move in Object Storage. The worker downloads the image files from the bucket, converts them and writes them to the volumes. The control server starts the new virtual server on the volumes, deletes the worker, the image and the bucket, and powers the Classic server off.](images/classic-windows-vsi-move.drawio.svg)

[Download the editable diagram](images/classic-windows-vsi-move.drawio.svg). Bold labels show what the move creates. Each number in the diagram matches a numbered step below. The diagram uses the VPC server icon for the Classic server, because the IBM2 set has no icon for a Classic virtual server.

The diagram shows the path in seven numbered steps. They group the thirteen steps of Table 1 in Step 5.

1. The control server, which runs `v2vd`, checks the plan.
1. The control server creates the worker, a temporary VPC server, and the two volumes.
1. The control server shuts the Classic server down and asks Classic to capture an image of its disks. Classic exports the image to a bucket that the move made in Object Storage.
1. The worker downloads each disk file of the image from the bucket.
1. The worker converts each file to a raw disk, converts the guest for VPC, and writes the disks to the volumes.
1. The control server starts the new server on the volumes and deletes the worker, the image and the bucket.
1. The control server powers the Classic server off.

## Terms used in this page

- **Control server:** the always-on VPC virtual server that runs `v2vd`. Other pages call it the control VSI.
- **Classic virtual server:** a virtual server in IBM Cloud Classic infrastructure. Its Classic id is the number that `ibmcloud sl vs list` shows in the `id` column.
- **VPC virtual server:** a virtual server in an IBM Cloud Virtual Private Cloud (VPC). It boots from a boot volume and has data volumes.
- **v2vd:** the server program that plans and runs moves. It runs on the control server.
- **v2v:** the command that talks to `v2vd`. A move started with `v2v` or in the web interface is the same move.
- **Plan:** a file that says what a move creates: the new server's name, profile, image, subnet, security groups and SSH key, and the worker. `v2v plan` checks it and writes it.
- **Cold move:** a move that copies the disks of a server that is stopped for the whole copy, so the disks do not change while they are read.
- **Image template:** a copy of a Classic server's disks that Classic keeps as an image in your account. A Windows Classic server is read this way, because a rescue system cannot be used for it. Capturing the template shuts the server down for a few minutes.
- **Bucket of the move:** an Object Storage bucket that `v2vd` makes for one move, in the Object Storage instance that `v2vd` is set up with. Classic exports the image into it, and `v2vd` deletes it when the move ends.
- **Worker:** the temporary VPC server that downloads the image files, converts them and writes the disks to the new volumes. `v2vd` deletes it when the move ends.
- **Transit Gateway:** an IBM Cloud service that connects a VPC to Classic infrastructure over the private network.
- **Classic source:** the connection that `v2vd` holds to the Classic API of your account. `v2v sources list` shows it with the name `classic`. The option `--source classic-vsi` of `v2v plan` is not that name: it says that the machine is a Classic virtual server.
- **Access group:** the IBM Cloud IAM group whose members may sign in to `v2vd`.
- **Profile:** the size of a VPC server, such as `cx3d-2x5` (2 vCPU). The plan chooses the smallest profile that covers the Classic server's CPU and memory.
- **Stock image:** the IBM-provided image that gives the new server its operating system licence. The move writes the Classic disks over it.
- **Move id:** the eight-character id of a move, such as `eb613506`. Your move has its own id; use it wherever the page shows `eb613506`.
- **Saved plan:** a plan that `v2vd` keeps. The web interface lists saved plans and can start one.
- **Remote desktop (RDP):** the Windows service on TCP port 3389 that gives a graphical sign-in. **WinRM** is the Windows service on TCP port 5985, and 5986 with TLS, that runs PowerShell commands from another computer.
- **Xen services:** the Windows services that Classic's hypervisor, Xen, needs. VPC runs the guest on a different hypervisor, so the move switches them off.
- **Certificate fingerprint:** the SHA-256 value of the certificate that `v2vd` serves. The `v2v` command compares it with the certificate it receives.

## Before you begin

- A working `v2vd` with a Classic source, a control server in a VPC that the Transit Gateway connects to Classic, an access group, a worker image, and the Object Storage settings for reading by image: [Set up v2vd to move IBM Cloud Classic servers to VPC](setup-v2vd-for-classic-moves.md). Step 8 of that page sets `CLASSIC_COS_INSTANCE`, the Object Storage instance that holds the bucket of the move, and `CLASSIC_COS_API_KEY`, an API key with the Writer role on that instance. This page uses the names from that page: the VPC `v2v-lab-vpc`, the subnet `v2v-lab-subnet`, the security group `v2v-lab-sg` and the SSH key `v2v-lab-key`.
- A security group for the new server that allows TCP 3389 (remote desktop) or 5985 (WinRM) from the control server ([Step 9 of the set-up page](setup-v2vd-for-classic-moves.md#step-9-allow-the-control-server-to-reach-the-new-windows-server)). The last step of the move waits until the new server answers on one of these ports from the control server. A group that allows neither makes that step wait. The plan warns about this and names the group; the tool does not read the group's rules.
- A computer that runs the `v2v` command, the IBM Cloud CLI and a browser. The `ibmcloud`, `v2v` and `ssh` commands in this page run on that computer. The `ping` and `nc` commands run on the control server, and the PowerShell commands run on a Windows server, in a PowerShell window of a remote desktop session.
- The IBM Cloud CLI plug-ins `sl`, `vpc-infrastructure` and `cloud-object-storage`, and a login that sets the region and the resource group. Every `ibmcloud` command in this page needs it:

```sh
ibmcloud login --apikey @<API key file> -r eu-de -g vsphere-2-vpc-rg
```

- An IBM Cloud API key of a user, or a service ID, that is in `v2vd`'s access group. The web interface and the `v2v` command both use it.
- A Classic virtual server that runs Windows Server 2016, 2019, 2022 or 2025 and is started. [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md) lists what refuses a plan.
- Files on the Classic server to compare after the move, made with any tool. This page uses `C:\v2v-test\payload-c.bin`, `E:\v2v-test\payload-e.bin` and a `marker.txt` on each drive.
- The address of the control server, its certificate fingerprint and the key, set for the command line. Replace the values with your own; Step 6 of the set-up page shows where each comes from:

```sh
export V2V_URL=https://<control server address>:8443
export V2V_TLS_FINGERPRINT=<certificate fingerprint of v2vd>
export IC_API_KEY=<your API key>
```

The Classic server in this page is `v2v-lab-win`, Windows Server 2022 Standard, with a 100 GB boot disk (C:), a 100 GB data disk (E:), a 2 GB disk that holds only the paging file, and a 64 MB configuration disk, in the Frankfurt data centre `fra02`. Its Classic id is 160612158. The VPC is `v2v-lab-vpc`, zone `eu-de-3`, in resource group `vsphere-2-vpc-rg`. Times in the move's output are UTC. The Classic API shows times in US Central time, six hours behind UTC, so a Classic time of 06:44:49-06:00 is 12:44:49 UTC.

## Step 1: Record the checksums on the Classic server

The checksums on the Classic server are the reference for the new server. Record them before the move, because the move shuts the Classic server down and leaves it off. Find the Administrator password that Classic records for the server, and sign in to the server by remote desktop at its private address. The private address is reachable from the control server and not from your computer, so open an SSH tunnel through the control server first and point the remote desktop client at `localhost:3389`:

```sh
ibmcloud sl vs credentials 160612158
ssh -N -L 3389:<Classic private address>:3389 -i v2v-lab-key ubuntu@<control server address>
```

In a PowerShell session on the Classic server, run the command. It prints the checksums of the files, the marker, and the drives:

```powershell
Get-FileHash C:\v2v-test\payload-c.bin,E:\v2v-test\payload-e.bin,C:\v2v-test\marker.txt,E:\v2v-test\marker.txt | ft Hash,Path -a -Wrap; Get-Content C:\v2v-test\marker.txt; Get-Volume | ft DriveLetter,FileSystemLabel,Size -a
```

The output lists four checksums, the marker, and the drives C:, D: (label `PAGEFILES ONLY`) and E: (label `DATA`). Keep the checksums for Step 7:

```
Hash                                                             Path                     
----                                                             ----                     
D29CCF316B95D4A3F0A3E689D6F5405222CDC6C0AA9746B996BF3EA55A6FCE9B C:\v2v-test\payload-c.bin
264707ACA1CDCC51E16968D298DAE5F01C013D77E4E86C58BE96536F98310890 C:\v2v-test\marker.txt   
DB4EFDDA6BA00EF7C6235B5788263C68788165DA99FB4312379776736776DBDD E:\v2v-test\payload-e.bin
264707ACA1CDCC51E16968D298DAE5F01C013D77E4E86C58BE96536F98310890 E:\v2v-test\marker.txt   

v2v lab marker 2026-12-05T10:24:35.4002867Z

DriveLetter FileSystemLabel         Size
----------- ---------------         ----
          D PAGEFILES ONLY    2146402304
          E DATA            107372081152
          C                 107372081152
```

## Step 2: Sign in and check the Classic source

The web interface is served by `v2vd`. It sets a session cookie with the `Secure` attribute, so the browser keeps the cookie only for an `https://` address or for `localhost`. Open the address of the control server, `https://<control server address>:8443`, or open `https://localhost:8443/` through an SSH tunnel to the control server ([Plan and watch a VM move in the v2vd web interface](web-interface.md) describes both). `v2vd` serves a self-signed certificate unless you set one, so the browser warns about it. Compare the fingerprint in the warning with the one in `V2V_TLS_FINGERPRINT`, then accept it.

Enter your IBM Cloud API key and select **Sign in**. `v2vd` exchanges the key with IBM Cloud IAM, checks that you are in its access group, sets the session cookie and keeps neither the key nor the token.

![The v2vd sign-in page asks for an IBM Cloud API key and has a Sign in button.](images/classic-windows-vsi-01-sign-in.png)

After the sign-in, the Moves list opens. Next, check that `v2vd` can read the Classic source. A Classic source is one that `v2vd` reads from the Classic API. Without it, a plan for a Classic server is refused. List the sources from the command line:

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

![The Sources page lists a vCenter source and a Classic source. Both have the tag Reachable and are active.](images/classic-windows-vsi-02-sources.png)

## Step 3: Make the plan with the v2v command

Make the plan. Each option names one thing:

- `--source classic-vsi` reads the server from the Classic API.
- `--vm 160612158` is the Classic id of the server, from the `id` column of `ibmcloud sl vs list`.
- `--subnet v2v-lab-subnet` is the name of the VPC subnet that the new server goes in. `ibmcloud is subnets` lists the names.
- `--security-group v2v-lab-sg` is the name of a security group in that subnet's VPC. The new server and the worker both get it. It must allow SSH from the control server for the worker, and TCP 3389 or 5985 from the control server for the new server. `ibmcloud is security-groups` lists the names.
- `--ssh-key v2v-lab-key` is the name of an RSA SSH key in the region. The new server's Administrator password can be read only with its private key. `ibmcloud is keys` lists the names.
- `--worker-prebuilt` says that the worker image, which `v2vd` is set up with, already holds every package, so the worker needs no package source.
- `--tag project:vsphere-2-vpc` is a tag on every resource the move makes.
- `-o plans/classic-win1.yaml` is the file the plan is written to. Create the folder `plans` first.

The command checks the plan, prints every warning, and writes the plan to a file. `v2vd` saves the plan too, so the web interface lists it:

```sh
mkdir -p plans
v2v plan --source classic-vsi --vm 160612158 --subnet v2v-lab-subnet --security-group v2v-lab-sg --ssh-key v2v-lab-key --worker-prebuilt --tag project:vsphere-2-vpc -o plans/classic-win1.yaml
```

The output lists the warnings and the line that names the plan file. The tool printed these lines in one run. The plan has two disks, because it leaves out the 2 GB paging-file disk and the 64 MB configuration disk. The warning about the capture prints 215 GB because the tool prints decimal gigabytes; that is the same amount as the 200 GiB of the two disks. The plan reads the server by image and names the stock image `ibm-windows-server-2022-full-standard-amd64-43`, which carries the licence of the new server:

```
warning: the Classic server v2v-lab-win.v2v.lab keeps billing, with its licence, until its owner cancels it in Classic; the tool never cancels it, and VPC bills the new server's own licence from its stock image, so the server is paid for twice until you cancel the Classic one (note-classic-double-licence)
warning: the Classic server v2v-lab-win.v2v.lab is shut down, captured and powered off again by the tool; Classic starts it by itself when the capture ends, and anything it writes between the end of the capture and the second power off is lost, because the image holds the disks as they were when the capture began (note-classic-image-write-loss)
warning: the Classic server v2v-lab-win.v2v.lab is off from its shutdown until the new server runs: the capture of its 215 GB of disks takes it down for about 4 to 6 minutes, the tool then powers it off again, Classic exports the image (at most about 64 minutes at 56 MB/s) and the worker downloads and converts it (at most about 72 minutes at 50 MB/s); the capture time and the two rates were measured once on a Windows Server 2022 server (S-515) and are an upper bound for the copy, because the image holds only the used part of a disk (note-classic-image-stop)
warning: reading the Classic server v2v-lab-win.v2v.lab by image makes an image template in the Classic account and a bucket in the Object Storage instance for the length of the move; both are deleted when the move ends and bill for storage until then (note-classic-image-cost)
warning: the Administrator password of the new server for v2v-lab-win.v2v.lab is a new one: Classic's password no longer works. VPC sets a random one at first boot, which only the private key that matches the SSH key v2v-lab-key can read, with ibmcloud is instance-initialization-values; keep that private key (note-classic-windows-password)
warning: the clock of the new Windows server for v2v-lab-win.v2v.lab can start several hours ahead (it was 6 hours ahead in one move, a Classic zone against VPC's UTC); set the time zone, then the time, before the server takes part in anything that depends on it (note-classic-windows-clock)
warning: the new server's card gets a MAC address VPC chooses (the source's: <MAC address of the private card>, <MAC address of the public card>); Linux network settings that name the old address are rewritten, but software licensed to a MAC address must be licensed again (plan-mac-changes)
warning: the Classic server has a swap disk, device 1 (160612158-SWAP), which the plan leaves out: an image holds no data of it, and the new server makes its own paging space (note-classic-swap-left)
warning: the Classic server has a configuration disk, device 7 (v2v-lab-win - Metadata, 64 MB), which the plan leaves out: VPC makes its own configuration disk for the new server, so it is not copied (note-classic-config-disk-left)
warning: Classic reports the boot disk of the Classic server as 100 GB, but the real disk is a little larger, so the new boot volume is 101 GB; the other volumes keep the size Classic reports (note-classic-boot-volume-larger)
wrote plans/classic-win1.yaml: move v2v-lab-win to v2v-lab-win on cx3d-2x5, 2 disks
```

A plan made now also prints a warning with the code `note-classic-windows-reach`: the confirm step reaches the new Windows server from the control server on remote desktop (TCP 3389) or WinRM (TCP 5985) and waits until one answers, so the security group of the new server must allow one of them from the control server. The tool does not check the rules.

The plan shuts the Classic server down, so a person who uses it loses it for the length of the move. The third warning gives the time: the capture takes the server down for about 4 to 6 minutes, and the export and the download follow. The server stays off from its shutdown until the new server runs, because the tool powers it off again when Classic starts it after the capture. [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md) explains each warning.

## Step 4: Open the saved plan and start the move

Select **Saved plans** in the navigation of the web interface. The page lists the plans newest first. The plan from Step 3 is the first row, with source `classic-vsi`. Select **Check again** in the first row. `v2vd` checks the plan against the account as it is now. The page shows "No reason to refuse" and then lists the warnings.

![The Saved plans page lists the plan for v2v-lab-win from the source classic-vsi in the first row, above plans for v2v-lab-lin. Each row has Check again and Open.](images/classic-windows-vsi-03-saved-plans.png)

![Under the first plan, a notice says no reason to refuse and v2vd would accept this plan now. The warnings follow, starting with the double licence warning.](images/classic-windows-vsi-04-plan-check.png)

Select **Open** in the first row. The page opens the plan at the **Review** step, with the new server's name, profile, stock image, licence, SSH key, security groups and worker, and the two disks. The **Summary** panel counts the disks, the refusals and the warnings. Select **Next**. The **Start** step shows the mode, which is the plan's and cannot change here, and lists the warnings. Select **Start move**. This shuts down the Classic server for the whole copy.

The page opens the move page for the new move, `eb613506`, with the status `running`.

## Step 5: Watch the move

The **Log** tab of the move page grows as the move writes it. The log shows each step start and finish. This screenshot was taken while Classic exported the image to the bucket of the move.

![The Log tab shows time-stamped lines from move start to the start of step 6-export. The capture step ran from 12:44:48 to 12:54:53.](images/classic-windows-vsi-07-log-export.png)

The same move shows in the `v2v` command. The status is `running` while steps remain and `succeeded` when the move has finished:

```sh
v2v move status eb613506
```

While the export runs, the Classic account holds an image template and the Object Storage instance holds the bucket of the move. List both:

```sh
ibmcloud sl call-api SoftLayer_Account getBlockDeviceTemplateGroups --mask "id,name,createDate"
ibmcloud cos buckets --ibm-service-instance-id <Object Storage instance id>
```

The output names the image and the bucket after the move id. Classic shows the template time in US Central time (06:44:49-06:00 is 12:44:49 UTC); the bucket time is UTC. The bucket is the one made at the start of the export step. The other bucket is the install bucket of the set-up:

```
[
	{
		"createDate": "2026-12-05T06:44:49-06:00",
		"id": 13295004,
		"name": "v2v-eb613506-img"
	}
]
2 buckets found in your account:

Name                        Date Created (UTC)   
v2v-eb613506-5b685b8d8e87   Dec 05, 2026 at 12:54:55   
v2v-lab-install-b727d53c    Dec 05, 2026 at 00:37:06   
```

Table 1 lists the steps and the times of this move, as the status output shows them. Times are from one run.

| Step | What it does | Time |
|---|---|---|
| `1-plan-check` | Checks the plan against the account and the Classic server | 5 s |
| `2-worker` | Creates the worker, a temporary VPC server | 2 min 31 s |
| `3-volumes` | Creates the boot volume and the data volume | 2 min 55 s |
| `4-attach` | Attaches the volumes to the worker | 16 s |
| `5-stop-source` | Shuts down the Classic server | 18 s |
| `5-capture` | Captures an image template of both disks | 10 min 5 s |
| `6-export` | Classic exports the image to the bucket of the move | 6 min 39 s |
| `6-fetch` | Downloads the two disk files and writes them to the volumes | 24 min 4 s |
| `7-convert` | Converts the guest for VPC | 2 min 21 s |
| `8-detach` | Detaches the volumes from the worker | 6 s |
| `9-vsi` | Creates the new server on the volumes | 17 s |
| `10-confirm` | Waits until the new server answers | 6 min 47 s |
| `11-finish` | Deletes the worker, the image template and the bucket | 1 s |

Table: Steps of move eb613506 and their times

In one run the capture step took 10 min 5 s, the limit of its wait, although the image was ready earlier and the server stayed halted. The tool now ends the wait when the image is ready, no Classic transaction is working on the server and the server has stayed halted for two polls (30 seconds), and a cancel ends it at the next poll, which is 15 seconds at most. A move made now has a shorter capture step than the table shows. The confirm step in one run took 6 min 47 s because it waited for the security group: it ended after the ports 3389 and 5985 were allowed from the control server, which is why the plan warns about the rules.

## Step 6: Read the resources and the notes of the move

The full status of the move ends with the resources and the notes. The notes are the record of what the move did to the disks and to the guest:

```sh
v2v move status eb613506
```

The output shows `succeeded`, then the resources and the notes. The worker, its two volumes, its reserved address, the temporary SSH key and a temporary server named `v2v-eb613506-tmp` are `deleted`. The two volumes of the new server and the new server are `kept`, because they are the result of the move. The captured output leaves out two lines that the tool now words differently. The list after the output explains them:

```
move eb613506 of v2v-lab-win: succeeded
started 2026-12-05T12:38:42Z
resources:
  ssh-key   v2v-eb613506-key             deleted      r010-00000000-0000-4000-8000-000000000012
  volume    v2v-eb613506-worker-boot     deleted      
  volume    v2v-eb613506-worker-scratch  deleted      
  reserved-ip v2v-eb613506-worker-ip       deleted      02d7-00000000-0000-4000-8000-000000000013
  instance  v2v-eb613506-worker          deleted      02d7_00000000-0000-4000-8000-000000000014
  volume    v2v-eb613506-boot            kept         r010-00000000-0000-4000-8000-000000000015
  volume    v2v-eb613506-data0           kept         r010-00000000-0000-4000-8000-000000000016
  instance  v2v-eb613506-tmp             deleted      02d7_00000000-0000-4000-8000-000000000017
  instance  v2v-lab-win                  kept         02d7_00000000-0000-4000-8000-000000000018
note: disks of the Classic server share one size (device-0, device-2); the rescue system's disks were matched to the plan's in name order, and the conversion checks the result
note: disk device-0 of the Classic server was read from its rescue system and written, 107374182400 bytes
note: the volume was cleared after the data of disk device-0 (1073741824 bytes zeroed), so nothing an earlier user of the storage left there is read as part of the guest
note: disk device-2 of the Classic server was read from its rescue system and written, 107374182400 bytes
note: the volume was cleared after the data of disk device-2 (0 bytes zeroed), so nothing an earlier user of the storage left there is read as part of the guest
note: the guest's disk holds Windows Server 2022, matching the stock image ibm-windows-server-2022-full-standard-amd64-43
```

- The three notes in the plan check that say "rescue system" (the same-size note and the two disk-written notes) are from the earlier run, made before the tool had its own wording for this route. The tool now says "the exported image files' disks were matched to the plan's in name order" and "was read from the exported image file in Object Storage and written", because this move never started a rescue system: it read the disks from the image files that Classic exported to Object Storage. The captured output is unchanged from the earlier run. The Classic server was shut down so that Classic could capture an image of its disks, and the move records that in the note `note-classic-image-source-shut-down`: "the Classic server v2v-lab-win was shut down so that Classic could capture an image of its disks".
- Classic leaves a server halted after a capture, so a running server is powered off a second time by the tool when Classic starts it. The last note of a move is `note-classic-source-powered-off` when the tool powered the server off after success, and `note-classic-source-already-off-after-move` when the server was already off. The tool reads the power state first, so an already halted server gives no warning. The text of both is in [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md).
- Each disk was written as 107374182400 bytes, the size of the disk in the image, and the volume was cleared after the data, so nothing from the volume's earlier use is part of the guest.
- The disk `device-1`, the 2 GB paging-file disk, is not in the notes: the plan leaves it out.

## Step 7: Check the new server

The new server's Administrator password is a new one. VPC sets a random password at first boot, and only the private key that matches the SSH key on the server can read it. Read it with the key file of the SSH key `v2v-lab-key`:

```sh
ibmcloud is instance-initialization-values v2v-lab-win --private-key @v2v-lab-key
```

The output lists the key and the encrypted password, and a `Password` row with the clear password. Keep that password and the private key; the Classic password no longer works.

Sign in as `Administrator` with the password, by remote desktop on port 3389 or in a PowerShell session on the server, from a host that the security group lets in. The new server has no floating IP; reach its private address from the control server, with an SSH tunnel as in Step 1 (`ssh -N -L 3389:<new server address>:3389 -i v2v-lab-key ubuntu@<control server address>`), and sign in at `localhost:3389`. Run the command in PowerShell on the new server. It prints the host name, the system, the time, the checksums of the files written on the Classic server, the drives, the card's address, and the Xen services:

```powershell
hostname; (Get-CimInstance Win32_OperatingSystem).Caption; (Get-Date).ToUniversalTime().ToString("o"); (Get-TimeZone).Id; Get-FileHash C:\v2v-test\payload-c.bin,E:\v2v-test\payload-e.bin,C:\v2v-test\marker.txt,E:\v2v-test\marker.txt | ft Hash,Path -a -Wrap; Get-Content C:\v2v-test\marker.txt; Get-Volume | ft DriveLetter,FileSystemLabel,FileSystem,Size -a; Get-NetIPAddress -AddressFamily IPv4 | ? IPAddress -notmatch "^127|^169" | ft InterfaceAlias,IPAddress -a; Get-Service | ? Name -match "^(xen|WinRM|cloudbase)" | ft Name,Status,StartType -a
```

The output shows the host name `v2v-lab-win`, Windows Server 2022 Standard, four checksums, the marker written on the Classic server, the drives C: and the E: drive with the label `DATA`, the card's address from the VPC subnet, and the Xen services stopped and disabled:

```
v2v-lab-win
Microsoft Windows Server 2022 Standard
2026-12-05T13:36:30.3124111Z
Central Standard Time

Hash                                                             Path                     
----                                                             ----                     
D29CCF316B95D4A3F0A3E689D6F5405222CDC6C0AA9746B996BF3EA55A6FCE9B C:\v2v-test\payload-c.bin
DB4EFDDA6BA00EF7C6235B5788263C68788165DA99FB4312379776736776DBDD E:\v2v-test\payload-e.bin
264707ACA1CDCC51E16968D298DAE5F01C013D77E4E86C58BE96536F98310890 C:\v2v-test\marker.txt   
264707ACA1CDCC51E16968D298DAE5F01C013D77E4E86C58BE96536F98310890 E:\v2v-test\marker.txt   

v2v lab marker 2026-12-05T10:24:35.4002867Z

DriveLetter FileSystemLabel FileSystem         Size
----------- --------------- ----------         ----
          E DATA            NTFS       107372081152
          C                 NTFS       108445822976

InterfaceAlias IPAddress    
-------------- ---------    
Ethernet 5     <new server address>

Name            Status StartType
----            ------ ---------
cloudbase-init Stopped Automatic
WinRM          Running Automatic
xenagent       Stopped  Disabled
xenbus_monitor Stopped  Disabled
XenInstall     Stopped  Disabled
XenSvc         Stopped  Disabled
```

The four checksums equal the ones you recorded on the Classic server in Step 1. The move switches the Xen services off, because VPC runs the guest on a different hypervisor than Classic. The drive D: of the Classic server, which held only the paging file, is not on the new server.

The plan's clock warning says the new server's clock can start several hours ahead. In one run it did not: the UTC time that the new server showed matched real time. The time zone, `Central Standard Time`, is the one the Classic guest had, so the local time shows six hours behind UTC, the same offset as the Classic API's times. Check the zone and the time on your own server before it takes part in anything that depends on them.

To check that the new server answers from the control server, run on the control server (`ssh -i v2v-lab-key ubuntu@<control server address>`):

```sh
ping -c 3 <new server address>
nc -zv -w 3 <new server address> 3389
```

The server answers the ping and the ports 3389, 5985 and 5986 accept connections:

```
--- <new server address> ping statistics ---
3 packets transmitted, 3 received, 0% packet loss, time 2083ms
rtt min/avg/max/mdev = 0.399/0.462/0.520/0.049 ms
Connection to <new server address> 3389 port [tcp/ms-wbt-server] succeeded!
Connection to <new server address> 5985 port [tcp/*] succeeded!
Connection to <new server address> 5986 port [tcp/*] succeeded!
```

## Step 8: Start the Classic server again and compare

The tool powers the Classic server off after the move, so two copies of the guest never run unless you start it. Check the power state:

```sh
ibmcloud sl call-api SoftLayer_Virtual_Guest getPowerState --init 160612158
```

The state is `HALTED`:

```
{
	"keyName": "HALTED",
	"name": "Halted"
}
```

To compare the two copies, start the Classic server:

```sh
ibmcloud sl call-api SoftLayer_Virtual_Guest powerOn --init 160612158
```

The call returns `true`:

```
true
```

The server answered on its own system 70 seconds after the call. Run the checksums on the Classic server, in PowerShell with the Classic Administrator password from Step 1:

```powershell
hostname; (Get-CimInstance Win32_OperatingSystem).LastBootUpTime.ToUniversalTime().ToString("o"); Get-FileHash C:\v2v-test\payload-c.bin,E:\v2v-test\payload-e.bin,C:\v2v-test\marker.txt | ft Hash,Path -a -Wrap; Get-Service xenagent | ft Name,Status -a
```

The checksums equal those of the new server, and the Xen agent runs, because this is the Classic guest on its own system:

```
v2v-lab-win
2026-12-05T13:38:24.5000000Z

Hash                                                             Path                     
----                                                             ----                     
D29CCF316B95D4A3F0A3E689D6F5405222CDC6C0AA9746B996BF3EA55A6FCE9B C:\v2v-test\payload-c.bin
DB4EFDDA6BA00EF7C6235B5788263C68788165DA99FB4312379776736776DBDD E:\v2v-test\payload-e.bin
264707ACA1CDCC51E16968D298DAE5F01C013D77E4E86C58BE96536F98310890 C:\v2v-test\marker.txt   

Name      Status
----      ------
xenagent Running
```

Two copies of the guest now run, one in Classic and one in VPC, because this step started the Classic server by hand. Power the Classic server off again when the comparison is done.

## Next steps

Clean up what you made. The command removes the new server, and VPC also removes the two volumes that the move made, because they are attached to it as its boot and data volumes:

```sh
ibmcloud is instance-delete v2v-lab-win -f
```

List the instances and the volumes afterwards to check that `v2v-lab-win` and the two volumes named `v2v-<your move id>-boot` and `-data0` are gone. If the volumes remain, delete each with `ibmcloud is volume-delete`:

```sh
ibmcloud is instances
ibmcloud is volumes --resource-group-name vsphere-2-vpc-rg
```

Then remove the security group rules that you added for this move (`ibmcloud is security-group-rule-delete v2v-lab-sg <rule id>`; `ibmcloud is security-group-rules v2v-lab-sg` lists the ids), and close the SSH tunnels. A move that succeeds deletes its image template and its bucket. Check that none is left: list them with the two commands of Step 5. Classic deletes a template some minutes after the request, so a template can show for a short time. `v2vd` keeps the saved plan and the move record, and they cost nothing. The Classic server keeps billing, with its licence, until its owner cancels it in Classic. The tool never cancels it. To remove the control server and what the set-up page made, follow the next steps of that page.

- [Set up v2vd to move IBM Cloud Classic servers to VPC](setup-v2vd-for-classic-moves.md)
- [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md)
- [Plan and watch a VM move in the v2vd web interface](web-interface.md)
- [Find out why a move failed in v2v and what to do next](failed-move.md)
- [Understand how v2v copies a disk to IBM Cloud VPC](how-a-disk-is-copied.md), for the image export that a Windows Classic move uses
