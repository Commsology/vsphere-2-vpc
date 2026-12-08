# Find out why a move failed in v2v and what to do next

Find a failed move, read its status for the step that failed and the reason, look up the reason by its code, and make a new plan or start the move again.

![Find the failed step, its reason code and the next action. Read the status of the move. The status names the step that failed and a reason code to look up. Make a new plan or start the move again.](images/failed-move.drawio.svg)

[Download the editable diagram](images/failed-move.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. Read the status of the move
2. The status names the step that failed and a reason code to look up
3. Make a new plan or start the move again

A move that fails or is cancelled still runs its last step, which removes what the move created. A Veeam move keeps nothing after a failure, except a new server that failed its confirm step. The move stays in the list with the status `failed`, and its record stays under the data directory.

## Terms used in this page

- **Failed step:** the step of the move that stopped it, for example `3-present` for a Veeam move.
- **Error code:** the short name of a message, for example `veeam-move-interrupted`. Every refusal, warning and failure of v2v has one.

## Before you begin

- `V2V_URL` and a login set in the command line you use, or `--local`. [Settings](settings.md) lists them.
- The move's id. `v2v move start` prints it first, and `v2v move list` lists every move with its id, machine, source, mode, status and start time, newest first, and for bare metal moves the server, profile, drives, driver step and the time a kept server is deleted.

## Step 1: Read the status

```sh
v2v move status <id>
```

The output shows the steps, the resources and the outcome. A failed move shows the status `failed`, the failed step and the reason. `v2v move status <id> -o json` shows the same record as JSON, with the error text and its code.

## Step 2: Look up the reason

Every message has an error code. A refusal or error printed by `v2v` ends with a line `see` and a link to the code's entry on v2vd's help pages. Make the change the entry names, make the plan again and start the move again.

For a Veeam move, these failures need a new plan or a change in VBR:

- `vbr-disk-size-changed` and `vbr-disk-missing`: VBR's disks for the restore point differ from the plan. Make the plan again.
- `boot-layout-efi-on-bios-profile` and `boot-layout-bios-on-uefi-profile`: the profile starts the guest with the wrong firmware. Choose a third-generation profile such as `bx3d` for an EFI guest, or a second-generation profile such as `bx2` for a BIOS guest.
- `vbr-publish-unknown`: the tool holds no mount id for a presentation that VBR may still hold. In VBR, find the publish session whose reason is `v2v move <id>` and unpublish it. Then run `v2v move release <id> --publish-withdrawn`. That records that you withdrew the publish by hand and finishes the tidy-up. The tool makes no call to VBR for this, so it takes your word.
- `veeam-move-interrupted`: `v2vd` stopped while the move was restoring, whether it was stopped or restarted by `systemctl` or ended without warning. The stop withdraws the VBR presentation at once and leaves the rest. The next start of `v2vd` ends the move, removes what it made and gives it this code. If `v2vd` is stopped and not started again, the worker, the volumes and the reserved address stay until you start it, or until you run `v2v --local move resume <id>`. Start the move again.

## Step 3: Check a server that did not answer

When a new server does not answer in step `10-confirm`, the move fails with `target-not-answering`. Before the server is deleted or stopped, `v2vd` saves the last 256 KiB of the server's serial console output, with secrets removed, as `console.log` in the move's folder. The error message says whether the output was saved. To read it, open the move in the web interface and select **Show console** in the **Serial console** section. Move records that you export include the file.

A vSphere move falls back to the source VM and deletes the new server. A Veeam move stops the new server and keeps it, with its volumes, so you can look at it in the IBM Cloud console. The kept server and volumes are billed until you delete them. When you have finished, delete them:

```sh
v2v move release <id>
```

## Step 4: Handle a bare metal server after a failure

A bare metal server is billed from its order until it is deleted, stopped or not. What the tool does depends on when the move failed:

- **Before the source was stopped, or on a cancel before switchover:** the tool stops the server hard and deletes it at once. The source VM keeps running.
- **After the source was stopped, before the server restarts (stop, final pass, conversion):** the tool powers the source back on and deletes the server at once, because the guest never ran on it and there is nothing to diagnose there. The reason is in the move's record, and the conversion log is in the move folder.
- **At the restart or confirm step:** the tool powers the source back on, saves the console output, stops the server hard and keeps it stopped for `keepFailedHours` (default 2), then deletes it. A server the move reused (see [Move a vSphere VM, an OVA file, a Hyper-V VM or an OpenShift Virtualization VM to an IBM Cloud VPC bare metal server](bare-metal.md)) is stopped and left in place instead: it is never deleted, and it still bills. The server is stopped at once so that two copies of one VM never run together.
- **A cancel after the server passed confirm:** the tool keeps the server, because it works and may hold new writes.

An OVA file has no source VM, so the tool powers nothing on; the server is deleted or kept by the same rules, and the OVA file is untouched.

A Hyper-V VM keeps running until the server is ordered, started and ready to take the disks; only then does the tool shut the VM down, so the VM is off for the copy and not for the server's start. If the move fails after the shutdown and before the server restarts, the tool deletes the server and starts the VM again, but only a VM the tool shut down. If it fails at the restart or confirm step, the guest has already run on the server, so the tool stops the server hard and keeps it stopped for `keepFailedHours`, and then starts the VM again, so two copies of one machine never run at once. A cancel after the server passed its confirm step, and a success, leave the VM off.

An OpenShift Virtualization VM follows the same rules. The tool also deletes the VM's export in every case, before it starts the VM, because an export holds the VM's volumes open and can keep it from starting. The VM is started again with the run state it had (`Always`, `RerunOnFailure` or the older `running` field); a VM on `Manual` is left stopped, and the move's warnings say so.

The move page and `v2v move status <id>` show a kept server's deletion time and its cost so far. To delete it at once, run `v2v move release <id>`. To keep it longer, run `v2v move keep <id> --hours <n>`, up to 24 hours from the failure. If a delete fails for 20 minutes, the move reports `bm-delete-failed` with the server's name: delete the server in IBM Cloud.

## Next steps

- [Move a Veeam backup to IBM Cloud VPC with v2v](veeam-moves.md) describes what a Veeam move does when it fails or is cancelled.
- [Move a vSphere VM, an OVA file, a Hyper-V VM or an OpenShift Virtualization VM to an IBM Cloud VPC bare metal server](bare-metal.md)
