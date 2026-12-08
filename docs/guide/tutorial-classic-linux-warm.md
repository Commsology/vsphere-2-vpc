# Move a running Classic Linux server to VPC with v2v

Start a warm move of a running Linux Classic server with v2v, write to it during the copy, switch over, and compare the files on the new VPC server.

Time: about 1 hour, including the waits. The move took 14 minutes 45 seconds for a server with three disks that total 52 GiB. The Classic server was stopped for 2 minutes 36 seconds.

By the end you have a VPC virtual server that holds the same disks as the Classic virtual server, with the same files, including a file that you wrote while the move ran. You also know what the switchover does, and what happens when it does not finish.

![The control server pushes the agent to the Classic virtual server over SSH. The agent copies the disks over TLS through the Transit Gateway to the worker. The worker writes the blocks to three volumes. A final pass with every file system frozen sends the last changes and powers the Classic server off, and the new VPC server then starts from the volumes.](images/classic-linux-warm-move.drawio.svg)

[Download the editable diagram](images/classic-linux-warm-move.drawio.svg). Bold labels show what the move creates. Each number in the diagram matches a numbered step below. The diagram uses the VPC server icon for the Classic server, because the IBM2 set has no icon for a Classic virtual server.

The diagram shows five numbered steps.

1. The control server pushes the agent to the Classic server over SSH.
1. The agent copies the blocks in use of every disk, then the blocks that changed, over TLS to the worker.
1. The worker writes the blocks to three volumes.
1. At the switchover the agent freezes every file system, sends the last changes and powers the server off.
1. The new server starts from the volumes.

## Terms used in this page

- **Warm move:** a move that copies a server while it runs, then stops it, copies the last changes and starts the new server.
- **Agent:** a small program that `v2vd` copies to the running Classic server and starts there. It reads the disks and sends them to the worker. `v2vd` removes it when the move ends.
- **Tracker:** a kernel program, loaded by the agent, that marks every block of a disk that is written. It lets a pass send only the changed blocks.
- **Pass:** one copy of the blocks that changed since the last pass.
- **Switchover:** the last part of a warm move. The agent freezes every file system, sends the last changes (the final pass), the worker confirms, and the agent powers the server off.
- **Watchdog:** a timer in the agent. If the worker does not confirm the final pass in time, the agent thaws the file systems and the server goes on running.
- **Worker:** the temporary VPC server that receives the blocks, writes them to the new volumes and converts the guest. `v2vd` deletes it when the move ends.
- **Control server:** the VPC server that runs `v2vd`.
- **v2vd:** the server program that plans and runs moves. **v2v** is the command that talks to it.
- **Compare:** a check that reads the source and the copy again and finds blocks that differ. At the switchover it also tests the tracker: a block that differs without a mark makes the disk untrusted, and every later pass then compares the whole disk.

## Before you begin

- A running `v2vd` with a Classic source ([Install v2vd on a control VSI with Terraform](install-with-terraform.md) and [Set up v2vd for Classic moves](setup-v2vd-for-classic-moves.md)).
- A Classic Linux server that is started. The server in this page runs Ubuntu 24.04 with kernel 6.8, has 2 vCPUs, and has a boot disk of 25 GB, a swap disk of 2 GB and a data disk of 25 GB, in the Frankfurt data centre `fra02`. Its Classic id is `160612154`.
- `v2vd` must reach the server over SSH as `root` with the root password that Classic recorded for it, and the server must reach TCP port 9443 of the worker. The move opens that port in the security group for the length of the move and removes the rule at the end.
- A VPC subnet, a security group and an SSH key in the region, and the worker image set on `v2vd`.
- Set the address, the certificate fingerprint and the key for the command line. Replace the values with your own:

```sh
export V2V_URL=https://<control server address>:8443
export V2V_TLS_FINGERPRINT=<certificate fingerprint of v2vd>
export IC_API_KEY=<your API key>
```

## Step 1: Put a known load on the server

Run these commands on the Classic server. The files `payload.bin`, `payload-warm.bin`, `rate-test.bin`, `rate-test2.bin` and `payload-root.bin` hold random data and were made before the move. Two programs keep writing for the whole move: one appends a line with the time to `/data/append.log` about nine times a second, and one rewrites random blocks of `/data/churn.bin`.

```sh
sha256sum /data/payload.bin /data/payload-warm.bin /data/rate-test.bin /data/rate-test2.bin /root/payload-root.bin
```

The checksums are the reference for the end of the move:

```
c780b448f11c4e8360742fc695d683b06c28b16fb76da9316fdd982d4bec34d4  /data/payload.bin
14e4ee8fc5297385498698ca4249c6e4b257fa1c5ba787af712196df2f3d3510  /data/payload-warm.bin
03a8966cecbcc69580aee01d8d0165b3cabd37b3f6e22e524845fa24374a1967  /data/rate-test.bin
9b524a86c682e06bf26c677dd3f1882fbf0badfb0286108d13aa3439bcca7df6  /data/rate-test2.bin
1ed7e4d42fd1f17942b06ceffd631d6dd8ecce413aca9238fa3a18bd55fc78ed  /root/payload-root.bin
```

## Step 2: Make the plan

Run this on your workstation. `--source classic-vsi` reads the server from the Classic API, and `--warm` makes the plan a warm move that the in-guest agent copies. The command reads the server's disks, sizes, addresses and power state, proposes a profile, and writes the plan file. The warnings say what the move does to the Classic server and what the plan leaves out:

```sh
v2v plan --warm --source classic-vsi --vm 160612154 --subnet v2v-lab-subnet --security-group v2v-lab-sg --ssh-key v2v-lab-key --worker-prebuilt --tag project:vsphere-2-vpc -o plans/classic-lin-warm.yaml
```

```
warning: the Classic server v2v-lab-lin.v2v.lab keeps billing, with its licence, until its owner cancels it in Classic; the tool never cancels it, and VPC bills the new server's own licence from its stock image, so the server is paid for twice until you cancel the Classic one (note-classic-double-licence)
warning: the Classic server v2v-lab-lin.v2v.lab keeps running while its 56 GB of disks are copied by the agent the tool installs on it. At the switchover the agent drops inbound traffic to it and freezes its filesystems for the final pass, so writers wait until the pass is confirmed, and then the tool powers it off; it is not started again unless the move falls back. Nothing acknowledged before the freeze is lost, and the server is unreachable from the start of the switchover until the new server is confirmed (note-classic-agent-stop)
warning: the new server's card gets a MAC address VPC chooses (the source's: <MAC address>, <MAC address>); Linux network settings that name the old address are rewritten, but software licensed to a MAC address must be licensed again (plan-mac-changes)
warning: the Classic server has a configuration disk, device 7 (v2v-lab-lin - Metadata, 64 MB), which the plan leaves out: VPC makes its own configuration disk for the new server, so it is not copied (note-classic-config-disk-left)
warning: Classic reports the boot disk of the Classic server as 25 GB, but the real disk is a little larger, so the new boot volume is 26 GB; the other volumes keep the size Classic reports (note-classic-boot-volume-larger)
warning: the Classic server has a CD device, device 3 (the rescue ISO that stays mounted after a rescue), which the plan leaves out because it is not a disk (note-classic-cd-left)
wrote plans/classic-lin-warm.yaml: move v2v-lab-lin to v2v-lab-lin on cx3d-2x5, 3 disks
```

The warning about the copy prints 56 GB because the tool adds up the disk sizes and prints decimal gigabytes; 56 GB is the same amount as the 52 GiB in the introduction (25 + 2 + 25 GiB).

The plan file needs no edits. It has `mode: warm` and `sourceMode: agent`, three disks (the boot disk of 26 GB, a data disk of 10 GB and a data disk of 25 GB), and it leaves out the 64 MB configuration disk. Read the warnings before you start: the Classic server is stopped at the switchover and bills until you cancel it in Classic.

You can make the same plan in the web interface. Choose **Plan a move**, choose **Classic virtual server**, type the Classic id `160612154` and choose **Find server**. On the Network step, choose the subnet `v2v-lab-subnet` and the security group `v2v-lab-sg`. On the Proposed plan step, choose **Warm**, choose the SSH key `v2v-lab-key`, and choose **Propose plan**. The page shows the profile, the mode `warm`, three disks, no refusals and the six warnings:

![The Proposed plan step of Plan a move for the Classic server v2v-lab-lin, with Warm chosen. The summary shows profile cx3d-2x5, mode warm, 3 disks, 0 refusals and 6 warnings, and the first two warnings are shown.](images/classic-linux-warm-00-plan-a-move.png)

If you leave out the security group, `v2vd` refuses the plan: the worker would not accept SSH from the control server, because the VPC's default security group has no rule for it.

## Step 3: Start the move and watch the first copy

```sh
v2v move start --warm plans/classic-lin-warm.yaml
```

```
move 0f2897fc started; follow it with: v2v move status 0f2897fc
```

The id `0f2897fc` is the move. Every later command uses it. Watch the steps with `v2v move status 0f2897fc`, or in the web interface (the next step). Steps 1 to 4 make the worker, the three volumes and the connection, and step 5 pushes and starts the agent on the Classic server. Step 6 is the first copy. Step 7 is the passes: the agent makes one every 10 seconds, and the status shows how many were made and the bytes of the last one:

```
  1-plan-check   6s
  2-worker       2m12s
  3-volumes      34s
  4-attach       2s
  5-install-agent 6s
  6-agent-first-copy 4m58s
  7-agent-stream running
```

The first copy reads both partitions whole, because the kernel's list of the blocks in use of this server is shorter than the file system says. A first copy that trusted that list took about 2 minutes 30 seconds, and left parts of files as zeros on the new volumes.

## Step 4: Watch the passes in the web interface

Open the web interface (`https://<control server address>:8443`), sign in, and select the move `0f2897fc` in the **Moves** list. Select the **Passes** tab. The table lists every pass of every disk with its start, end, bytes and rate. The first pass is the first copy of the blocks in use: 25.0 GiB for the boot disk, 2.0 GiB for the swap disk and 25.0 GiB for the data disk. The later passes carry only what changed, a few hundred MiB at about 100 MiB/s on the data disk. **Predicted stop** is how long the switchover would stop the server if you started it now.

![The Passes tab of the running move 0f2897fc lists pass 1 of the three disks with 25.0 GiB, 2.0 GiB and 25.0 GiB, and pass 6 of each disk with 0.0 GiB and 0.3 GiB at 102.6 MiB/s. The predicted stop is 4 min 33 s.](images/classic-linux-warm-01-passes.png)

While the passes run, write a file on the Classic server and record its checksum. The appending program keeps going. Run this on the Classic server:

```sh
dd if=/dev/urandom of=/data/during-move.bin bs=1M count=256 status=none; sync
sha256sum /data/during-move.bin
```

```
03c61c19f790bd3dd1bd75ec735541699e2d50a9329e2fe43ac7618e4dc7d417  /data/during-move.bin
```

## Step 5: Do the switchover

In the web interface, select **Actions** at the top right of the move, then **Switchover**.

![The Actions menu of the running move lists Switchover, Cancel move and Export.](images/classic-linux-warm-02-actions-menu.png)

The page asks you to confirm. It says that the switchover stops the source server, copies the last changes and starts the new server, and that the server is stopped until the new server answers. Select **Yes, switch over**.

![A dialog titled Switch over now? has the buttons Not yet and Yes, switch over.](images/classic-linux-warm-03-switchover-dialog.png)

From the command line, the same request is:

```sh
v2v move switchover 0f2897fc
```

```
move 0f2897fc: switchover requested; v2vd reads it and goes on to stop the VM. Follow it with: v2v move status 0f2897fc
```

`v2vd` compares the disks, and the agent freezes every file system, sends the last changes and powers the server off. The compare found no block that the tracker had not marked, so the status has no warning about it. The status ends like this:

```
move 0f2897fc of v2v-lab-lin: succeeded
warm move: 9 passes made; last pass 37.6 MiB at 96.2 MiB/s
measured stop: 2m36s
  7-agent-stream 4m11s
  8-agent-catch-up 0s
  9-final-pass-requested 19s
  10-convert     1m18s
  11-detach      7s
  12-vsi         16s
  13-confirm     36s
  14-finish      1s
```

The **Overview** tab of the move shows the same result: the status **succeeded**, the new server's name, zone, subnet, profile, address and instance id, and the time the move took (14 minutes 45 seconds).

![The Overview tab of move 0f2897fc shows the status succeeded and the new server v2v-lab-lin in zone eu-de-3 with the subnet v2v-lab-subnet and the profile cx3d-2x5, with its address and instance id.](images/classic-linux-warm-05-move-succeeded.png)

The steps table lower on the page lists every step with its start, end and time. Step 9, the final pass, took 19 seconds.

![The Steps table of the finished move lists steps 1 to 13 as done, with the times 6 s, 2 min 12 s, 34 s, 2 s, 6 s, 4 min 58 s, 4 min 11 s, 0 s, 19 s, 1 min 18 s, 7 s, 16 s and 36 s.](images/classic-linux-warm-04-steps-finished.png)

The **Moves** list shows the finished move with the status **succeeded** and the address of the new server, first in the list, followed by the earlier moves that fell back, failed or were cancelled.

![The Moves list shows move 0f2897fc as succeeded with the new server v2v-lab-lin, above the moves 3b66ca63 (fell back at 9-final-pass-requested), b36a9b19 (failed at 1-plan-check), 8ba52265 (succeeded), 4d60212a and 9b84604f (fell back at 10-convert).](images/classic-linux-warm-06-moves-list.png)

The notes at the end of the status say that the Classic server was stopped after the final pass, so the agent could not be removed from it, and that the new server holds the agent too. Remove it on each server with `sudo v2v-guest uninstall`.

## Step 6: Compare the files on the new server

The new server is `v2v-lab-lin` in the VPC. Run the comparison on it. Use the address that the **Overview** tab, `v2v move status` or `ibmcloud is instance v2v-lab-lin` shows:

```sh
sha256sum /data/payload.bin /data/payload-warm.bin /data/rate-test.bin /data/rate-test2.bin /data/during-move.bin /root/payload-root.bin
```

All six checksums equal the ones from Step 1 and Step 4:

```
c780b448f11c4e8360742fc695d683b06c28b16fb76da9316fdd982d4bec34d4  /data/payload.bin
14e4ee8fc5297385498698ca4249c6e4b257fa1c5ba787af712196df2f3d3510  /data/payload-warm.bin
03a8966cecbcc69580aee01d8d0165b3cabd37b3f6e22e524845fa24374a1967  /data/rate-test.bin
9b524a86c682e06bf26c677dd3f1882fbf0badfb0286108d13aa3439bcca7df6  /data/rate-test2.bin
03c61c19f790bd3dd1bd75ec735541699e2d50a9329e2fe43ac7618e4dc7d417  /data/during-move.bin
1ed7e4d42fd1f17942b06ceffd631d6dd8ecce413aca9238fa3a18bd55fc78ed  /root/payload-root.bin
```

Two files kept changing while the move ran: the append log and `churn.bin`. Compare them with the source after the switchover. Start the Classic server again first. Run this on your workstation:

```sh
ibmcloud sl call-api SoftLayer_Virtual_Guest powerOn --init 160612154
```

On the Classic server, the checksums of `churn.bin` and `append.log` are the same as on the new server, and the last line of the log is the moment of the freeze (last time 22:56:17). The new server shows:

```
c367abc030e909efd73e47ef2a90777be5228783e43d1c94bb122a0a04ef7b75  /data/churn.bin
85c59a6567fb2687a4ac025f78fc21db3e0895b02431b1adf8e284fb895b50f8  /data/append.log
46854 /data/append.log
40459 22:56:17.827920010
```

Two copies of the guest are running now, one in Classic and one in VPC. Stop the Classic server again if you do not want both.

## Step 7: See what happens when the final pass is not confirmed

A move does not stop the server for good until the worker confirms the final pass. To see this, make a plan with a watchdog of 1 minute, by adding these lines at the end of the plan, and start a move from it:

```yaml
agent:
    finalPassSeconds: 60
    streamIntervalSeconds: 10
    watchdogMinutes: 1
```

Start the move, then do the switchover as in Step 5. After the file systems are frozen, make the worker unreachable. This run did it on the Classic server, with a rule that drops traffic to the worker port (`iptables -I OUTPUT 1 -p tcp --dport 9443 -j DROP`). A program on the server set the rule as soon as the append log stopped growing, because the freeze stops the writers. Nothing confirms the final pass.

The agent thaws the file systems after the watchdog time. The append log shows the freeze: the gap between two lines is 60.0 seconds, and the log runs on after it with no line lost:

```
gaps over 2 s: [('1', '21:41:19.547', 667.2), ('8941', '21:58:40.334', 60.0)]
```

The first gap is from the start of the writing program. The second gap is the freeze, from 21:57:40 to 21:58:40. The file that was written during the move still has its checksum (`ab37d163b196ffda82628f9336a2482ce637bde2997835b157709ef97a5b7ae7`), and the server did not restart. The status of the move says what failed:

```
9-final-pass-requested 1m31s  failed: the agent on the server could not stop the server: no report of the final pass came within the watchdog limit (it neither confirmed the final pass nor said it had thawed the server)
move 3b66ca63 of v2v-lab-lin: fell-back
```

The status also says that the server could not be thawed and must be thawed by hand. This was wrong in one run: the server was already thawed. Remove the rule that drops traffic to the worker, if you made one: `iptables -D OUTPUT -p tcp --dport 9443 -j DROP`.

## Step 8: Clean up

Delete the new server. In one run VPC removed the three volumes of the move with it, because they were its boot and data volumes. Run this on your workstation:

```sh
ibmcloud is instance-delete v2v-lab-lin -f
```

A move that falls back keeps its volumes so that you can look at them. Release them when you do not need them:

```sh
v2v move release 3b66ca63
```

```
move 3b66ca63: kept resources deleted
```

List the volumes and the instances in the resource group afterwards: none with `0f2897fc` or `3b66ca63` in its name remains.

## Next steps

- [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md)
- [Move a Classic virtual server to IBM Cloud VPC with v2v](tutorial-classic-vsi.md), the cold move of the same server
- [Find out why a move failed in v2v and what to do next](failed-move.md)
- [Understand how v2v copies a disk to IBM Cloud VPC](how-a-disk-is-copied.md), for the changed-block copy of a warm move
