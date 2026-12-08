# Plan and watch a VM move in the v2vd web interface

Open the v2vd web page, sign in with your IBM Cloud API key, then plan, start and watch a move, and ask for switchover, cancel or release.

![The v2vd web page plans, starts and watches moves. You sign in and plan, start or watch a move on the page. v2vd reads the machine from its source. The worker copies the disks while the page shows progress.](images/web-interface.drawio.svg)

[Download the editable diagram](images/web-interface.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. You sign in and plan, start or watch a move on the page
2. v2vd reads the machine from its source
3. The worker copies the disks while the page shows progress

The web page is served by `v2vd`, the same server the `v2v` command talks to. Both use the same moves and the same plans, so a move started in the page shows in `v2v move status`, and the reverse.

## Terms used in this page

- **Move:** one run that copies a machine from vSphere or from a Veeam backup into a new VPC virtual server.
- **Plan:** the saved description of a move: the new server's name, profile, subnet and address, and every disk. `v2vd` makes a plan and checks it. The page shows it.
- **Cold move:** a move of a VM that is already powered off. It copies the disks and starts the new server. It does not stop or change the source VM.
- **Warm move:** a move that copies the disks while the source VM keeps running, then repeats the copy, and stops the VM only at switchover.
- **Switchover:** the point where a warm move stops the source VM, copies the last changes and starts the new server.
- **Release:** the deletion of the resources that a move kept for diagnosis: the volumes of a move that fell back to the source, or the stopped server and volumes of a Veeam move whose new server did not answer.
- **Worker:** the temporary VPC server that copies the disks. `v2vd` deletes it when the move ends.
- **Serial console:** the text console of a VPC server, where the operating system prints its boot messages. VPC allows one serial console session per server.
- **Session:** your sign-in to the page. It lasts 8 hours, and a restart of `v2vd` does not end it.

## Before you begin

- A running `v2vd` with at least one source set, as described in [Settings](settings.md).
- The access group that `V2V_ACCESS_GROUP_ID` names. Your IBM Cloud user must be a member of it.
- An IBM Cloud API key of your own. The page uses it once, to sign you in.
- Shell access to the control VSI, or a certificate that your browser trusts for `v2vd`'s address.

## Step 1: Open the page

The page sets its session cookie with the `Secure` attribute, so the browser sends the cookie only to an `https://` address, or to `localhost`. Use one of two ways to reach the page.

Through an SSH tunnel from your laptop. The tunnel carries port 8443 on your laptop to port 8443 on the control VSI, where `v2vd` listens by default:

```sh
ssh -L 8443:localhost:8443 <control VSI>
```

Then open `https://localhost:8443/` in the browser. `v2vd` serves a self-signed certificate unless you set one, so the browser warns about it. Accept the warning for this address. `v2vd` prints the certificate's fingerprint when it starts, and you can compare it with the one the browser shows.

With a certificate the browser trusts. Set `V2V_TLS_CERT` and `V2V_TLS_KEY` to a certificate whose name is the address you open, restart `v2vd`, and open that address. [Settings](settings.md) describes both variables.

## Step 2: Sign in

Enter your IBM Cloud API key and select **Sign in**. `v2vd` exchanges the key with IBM Cloud IAM, checks that you are in the access group, and sets the session cookie. The page and `v2vd` keep neither the key nor the token. A user who is not in the access group is refused, with a link to the help entry for the reason.

After 8 hours the session ends. The page then shows the sign-in page with the notice "Your sign-in has expired". Sign in again. A move that was running carries on while you are signed out, because `v2vd` runs it, not the page.

`v2vd` keeps sessions in its data directory, in a file sealed with a key it made at its first start (`sessions.enc` and `sessions.key`, both readable only by the service user). The file holds a hash of each session cookie, never the cookie, so a copy of the data directory gives no sign-in that can be used. A restart of `v2vd` therefore signs nobody out: the move page reconnects when `v2vd` answers again. If that file cannot be read, for example because the key file was deleted, everyone signs in again once. Export never includes either file.

## How the page is laid out

The page is laid out like the IBM Cloud console. The header shows the product name, the `v2vd` version, your e-mail address and the **Sign out** button. The navigation on the left lists **Moves**, **Plan a move**, **Batches**, **Saved plans**, **Mappings**, **Sources** and **Settings**. On a narrow screen the navigation is hidden; open it with the menu button at the left of the header.

## Step 3: Plan a move

Select **Plan a move** in the navigation, or open `/plan`. The steps show along the top of the page, the step's fields on the left, and a **Summary** panel on the right that lists what is chosen so far and, once the plan exists, the new server, its profile and subnet, and how many refusals and warnings the plan has. **Next** and **Back** are at the foot of the **Summary** panel. The page asks for five things in order:

1. **Source and machine.** Choose a vSphere VM, or a Veeam machine and its restore point. The page offers only the sources that `v2vd` has settings for. To list only the VMs in one vCenter inventory folder and its subfolders, type the folder, such as `/DC1/vm/apps`, in **vCenter folder** and select **List VMs**. Leave the field empty to list every VM.
2. **Network.** Choose the region and the subnet of the new server, then its security groups and its address.
   - **Security groups** are the groups of the new server. With none chosen, the VPC's default security group applies. **The worker uses the same security groups** is selected by default. Clear it to choose the worker's own groups under **Security groups of the worker**. The worker's groups must let `v2vd` reach the worker on SSH.
   - **Address of the new server** offers **Keep the VM's address** for a vSphere VM whose VMware Tools reports one, **Type an address**, and **Let the subnet choose an address**. VBR does not report the address of a backed-up machine, so a Veeam move offers only the last two.
3. **Proposed plan.** Choose the **Target**: **Virtual server** or **Bare metal server**. For bare metal, choose a profile from the list, which shows each profile's cores, memory, drives, whether the subnet's zone has capacity now (and which zones do), and its price per hour and per day. The page offers the choice for every source and shows `v2vd`'s refusal as it is when the source cannot move to bare metal (a vSphere VM, an OVA file, a Hyper-V VM or an OpenShift Virtualization VM can). Also choose the **Network card driver** (`same-kernel`, `newer-kernel` or `refuse`) and the **Hours to keep a failed server** (empty uses 2, 0 deletes it at once, at most 24). A bare metal server bills by the hour from the order until it is deleted, and the page says so. Changing the target, profile, driver or hours drops the plan, because the drives depend on them. Then choose cold or warm for a vSphere VM. A Veeam move is always cold, and asks for its firmware, its boot disk, and a reason when VBR marks the restore point Suspicious or Infected. Choose the **Licence**: `ibm` (IBM's licence, charged with IBM's stock image) or `keep` (the guest's own licence, which needs a BYOL image). Select **Allow duplicate licence charges** to let `keep` run on IBM's stock image of the guest's operating system, which charges for the licence twice. Choose the **SSH key** to put on the new server, from the keys in the region (the temporary keys moves make for their workers are not listed); a Windows server needs an RSA key, and a Linux server without one can be reached only with the accounts the guest already has. Then select **Propose plan**. `v2vd` makes the plan, and the page shows the new server's name, profile, image, SSH key and disks, with every warning and every refusal. For a bare metal plan each disk has a **Drive** choice (the boot drive or a secondary drive of the profile) in place of the volume size and storage profile, and the page sends back your choice with the drive's size. Each warning and refusal has a help link. Edit a field and `v2vd` checks the plan again. The fields that are often set wrongly have an information button beside them that explains the field.
4. **Review.** The page shows the whole plan. **Download plan** saves it as a file that `v2v move start` accepts. **Next** is available only when the last check had no refusal.
5. **Start.** The page shows the plan's mode, which cannot change here. Select **Start move** to start the move.

The page sends back the plan as `v2vd` made it, with only the fields you edited changed. A field that the page does not show reaches `v2vd` unchanged.

## Step 4: Open a saved plan

Every plan `v2vd` makes is saved. Select **Saved plans** in the navigation to list them, newest first, with the machine, source, new server, subnet, time and the user who made each one.

- **Check again** sends the saved plan to `v2vd`, which checks it against the account as it is now. The page lists every refusal with its help link, or shows "No reason to refuse" with any warnings. A subnet that was deleted since the plan was made is refused.
- **Open** opens the plan at the Review step. From there the plan can be started without making it again. A plan opened this way cannot be proposed again, because the page holds no machine or subnet choice for it. To change the machine or the subnet, plan the move again.

## Step 5: Watch a move

For a bare metal move, the page also shows the server-hours and the cost so far. For a kept failed server it shows the deletion time, with **Delete now** and **Keep longer**. The moves list marks bare metal moves. See [Find out why a move failed in v2v and what to do next](failed-move.md).

After the start, the page opens the move. **Moves** in the navigation lists every move, 10 to a page. **Search moves** finds moves by machine, new server, address, mode, source, status or who started them, and the refresh button reads the list again. Select a machine's name to open its move page. The menu at the end of each row offers **Open** and **Export**.

The move page shows the machine's name and the move's status at the top, with the **Actions...** menu on the right. Under them are the notices that apply to the whole move, and these tabs:

- **Overview**: **The new server** (its name, zone, subnet, profile, address and instance id), **Source** (where the move comes from, its mode, the move id and its times) and **Steps** (each step with its start, end and any error);
- **Passes**, for a warm move only: the copy passes of each disk, the predicted stop time and, after switchover, the measured stop time;
- **Console**: the serial console, described in Step 6;
- **Log**: the log, which grows as the move writes it;
- **Resources**: **Resources created**, every resource the move made, with its state. A resource that a finished move left in your account is marked `delete by hand`. A resource kept for diagnosis is marked `kept: still billing` until you release it;
- **Warnings**: the warnings `v2vd` gave for the move, with their number in the tab's name.

A failed move also says what to do next, with a link to the help entry for its error, and **See the log** opens the **Log** tab.

The page updates itself. If the connection to `v2vd` drops, the page checks the session and reconnects. If the session has ended, it shows the sign-in page and returns to the same move after you sign in.

**Export** in the **Actions...** menu of the move page downloads the move's records as one `.tar.gz` file. On the **Moves** page, select moves and select **Export selected** to download the records of all of them as one `.tar.gz` file, `v2v-records-<time>.tar.gz`. If no file arrives, check whether the browser blocked the download: some browsers ask before a page downloads a second file. [Export move records](export-records.md) describes the file.

## Step 6: Read the serial console

The **Serial console** section, on the **Console** tab of the move page, reads the console of the new server, or of the worker, when you ask. Choose **New server** or **Worker** in **Server**.

- **Show console** reads the console for a few seconds and shows its last 256 KiB. It only listens: it does not take the console from someone who has it open, and it types nothing into the server. Select **Refresh console** to read it again. If someone else has the console open, the page says so with a link to the help entry. VPC ends an idle console session after 10 minutes, and any session after 60 minutes.
- **Wake console** waits for the console to connect (it prints "Connected to domain ... Escape character is ^]"), sends a return, the Enter key, so a login prompt prints, and shows what the console printed in the 5 seconds after it. The answer takes up to 8 seconds. Whatever runs on the console receives that keypress, so the page asks you to confirm first. The panel reads the serial console, the same console as `ibmcloud is instance-console`. A login prompt shows only when the guest runs a login on its first serial port. A Linux move now sets that up: the guest fix adds `console=ttyS0,115200` to the kernel command line, after any `console=` arguments the guest already has, and enables `serial-getty@ttyS0`. The move's notes say when it did. If it could not (for example the guest has no systemd, or the boot loader is not GRUB), the move's warnings say why. Blank lines and no prompt after **Wake console** then mean the guest has no login on the serial port; the server can still be running normally.

Because `ttyS0` is the last console, it is the guest's main console: the emergency shell and password prompts, such as a disk encryption passphrase, appear on the serial console and not on the VNC console. The guest fix leaves a one-line result file, `/var/lib/v2v/serial-console.result`, in the guest; the guest ignores it.

For a bare metal server the console is read through the server's controller and takes no keys from the page, so there is no **Wake console** for it. While the move runs the page reads it live; for a move that ended without success, **Read** offers the saved copy or the live console as for any server.

When a new server does not answer in its confirm step, `v2vd` saves its console output before the server is deleted or stopped, and the copy stays after the server is gone. For a move that ended without success, **Read** chooses what **Show console** shows: **Saved copy**, the default, or **Live console**, the console as it is now. Choose **Live console** to read a kept server that you started again.

## Step 7: Ask for switchover

The **Actions...** menu of the move page holds the actions that the move's state allows, and **Export**. A running warm move offers **Switchover**. Select it and confirm. `v2vd` then stops the source VM, copies the last changes and starts the new server. Cold moves have no **Switchover** action, because a cold move is for a VM that is already powered off.

## Step 8: Cancel a move

A running move offers **Cancel move** in the **Actions...** menu. The confirmation says what cancelling does for that move:

- A cold move cancelled before the new server passes its confirm step removes the new server, its volumes and the move's snapshot of the source VM. The source VM is not changed.
- A Veeam move cancelled before the new server passes its confirm step removes everything the move made, including the restore point that VBR presented.
- A warm move cancelled before the stop removes what it made in VPC and leaves the source VM running. A warm move cancelled after the stop also removes what it made in VPC; check the log afterwards for whether the source VM is running again.
- A move that `v2vd` is running, whose new server has passed its confirm step, keeps the new server, and the move finishes.

A move that was interrupted when `v2vd` stopped shows its reason, and offers **Resume** in the **Actions...** menu, when `v2vd` could not continue it by itself. Select **Resume** and confirm to run the move again from the step where it stopped.

## Step 9: Release what a move kept

The **Actions...** menu offers **Release** when a move kept resources for diagnosis and `v2vd` accepts a release of them:

- a move that fell back to the source VM, which keeps the new server's volumes;
- a Veeam move whose new server did not answer in its confirm step, which keeps the stopped server and its volumes.

The kept resources are billed until they are deleted, and the move's next step says so. The confirmation lists the ledger entries whose state is `kept`. Release deletes exactly those. The source VM is not changed. Once nothing is kept, the action goes. Any other move has no **Release** action, and `v2vd` refuses the request if it comes another way.

A bare metal move whose server failed its restart or confirm step shows a **Kept server** section on the **Overview** tab. It says when `v2vd` deletes the server (the plan's **Hours to keep a failed server** from the failure). The server bills until it is deleted. **Release** deletes it now, and **Keep longer** asks for a number of hours from now; `v2vd` refuses more than 24 hours from the failure. Both ask for confirmation first. The move page of any bare metal move also shows the target kind, the server's id, when it was ordered, and a **Billing** note. The moves list marks a bare metal move with a **Bare metal** tag. The **Billing** note shows the server-hours so far, from the order until the delete, and an estimate of the cost so far at the hourly price the catalog gave when the move started (shown as unknown when it gave none). The bill is IBM's.

## Step 10: Confirm a publish withdrawn in VBR

When `v2vd` lost VBR's answer to the publish of a Veeam move's restore point, `v2vd` holds no mount id for it, and VBR may still present the restore point. The move page then says so and offers **The publish was withdrawn in VBR** in the **Actions...** menu. In VBR, find the publish session whose reason is `v2v move <id>` and unpublish it. Then select **The publish was withdrawn in VBR** and confirm. `v2vd` records that you withdrew it and finishes the tidy-up. `v2vd` makes no call to VBR for this, so it takes your word.

## Several sources

**Sources** in the navigation lists every source `v2vd` reads from: its name, kind, address, certificate rule, whether it answered the last reachability check, whether it is the default of its kind, and its state. A source that did not answer has a red **Not reachable** tag with the problem under it. The check is a name lookup and a connection to the port; it does not sign in.

When no kind has more than one source (one vCenter, one VBR server and so on), the other pages look as they did before several sources. When some kind has more than one source, these things change:

- **Start a batch** lists the VMs under a heading for each vCenter. Each vCenter is read by its own request. If one does not answer, its section shows the error and a **Retry** button, and the other sections stay usable. You can tick VMs in several sections, because a VM is told apart by its vCenter as well as its id. Each entry the page sends names its vCenter as `sourceName`.
- **Moves** gets a **Source name** column and a **Source** filter over the table. A move made before several sources existed shows "before several sources" and appears only under **All sources**.
- The **Source** column of the table still says the kind (vSphere, Veeam and so on).
- **Plan a move** shows a **Source name** list under **Source** when the chosen kind has more than one source. The default is selected. The VM list and the plan are made for the source you choose; changing it clears the chosen VM and drops any proposed plan.
- **Batch** pages show a **Source name** column, so each entry names its source.

## Step 11: Look at the settings

**Settings** in the navigation lists the settings that `v2vd` was started with, such as the default region, how many moves run at once, and how many Veeam moves run at once for each VBR server. The page is read-only and shows no login details. To change a setting, change it where `v2vd` is started and start it again.

## What the page cannot do yet

- Move many VMs at once. Batches come with the batch feature of `v2v`.
- Save and reuse a mapping of networks or profiles.
- Choose the worker's image, profile or boot volume size. `v2vd` uses its defaults; to change them, download the plan, edit it and start it with `v2v move start`.

Use `v2v` for these.

## Next steps

- [Find out why a move failed in v2v and what to do next](failed-move.md)
- [Look up the environment settings of v2vd and the v2v command](settings.md)
