# Add a second vCenter, or another source, to v2vd

Give one `v2vd` more than one source to move servers from, with Terraform or `install.sh`, set each source's login, and check that the control VSI reaches it.

![One v2vd moves servers from several sources. One v2vd plans and runs moves from every source it lists. Each source has its own login and its own sources-file entry.](images/several-sources.drawio.svg)

[Download the editable diagram](images/several-sources.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. One v2vd plans and runs moves from every source it lists
2. Each source has its own login and its own sources-file entry

A **source** is one connection that `v2vd` reads servers from: a vCenter, a Veeam Backup & Replication (VBR) server, a Hyper-V host or an OpenShift Virtualization cluster. Before this page, `v2vd` had at most one of each, set by the `GOVC_*`, `VBR_*`, `HYPERV_*` and `OCPV_*` variables. Those variables still work. This page adds sources that you name yourself, such as `london-vc` and `paris-vc`.

## Terms used in this page

- **Source:** a named connection with a kind (`vcenter`, `vbr`, `hyperv`, `ocpv` or `classic`), an address and the settings of its kind. OVA files are not a source: they have no connection to hold.
- **Sources file:** a YAML file, `/etc/v2vd-sources.yaml` on the control VSI, that lists the sources. `V2V_SOURCES_FILE` names it. It holds no secret: addresses, certificate fingerprints, certificates and host pins only.
- **Legacy source:** a source made from the old variables. It is named after its kind: `vcenter`, `vbr`, `hyperv`, `ocpv` or `classic`. Those five names are reserved, so a source you name cannot use them.
- **Default source:** the source a request goes to when it names none. A kind with one source has it as its default. With several, mark one `default: true`; the legacy source counts as marked.
- **Host pin:** a line in `/etc/hosts` of the control VSI that gives a host name an address, for a VPC whose resolver does not know the name.

## Before you begin

- A working control VSI, installed as in [Install v2vd with Terraform](install-with-terraform.md) or [Install v2vd with no internet access](install-without-internet.md).
- For each new source, from the control VSI's subnet: a route to it, the address of its API (and for a vCenter its certificate's SHA-256 fingerprint), and a login that may read it.
- For a vCenter, a route from the VPC to its ESXi hosts on TCP 902, and a way to resolve the host names. `v2vd` cannot check this when it starts. It is found when a move's worker starts. See Step 6.

## The rules for a source

- A name is 1 to 63 characters: lower-case letters, digits and hyphens, starting with a letter or digit. It is unique across all kinds.
- `url` starts with `https://` (a `url` with no scheme is read as https; `http://` and any other scheme is refused) and carries no login (`user:password@` is refused).
- A `vcenter` source needs `thumbprint`. A `hyperv` source needs `share`.
- `ca_pem` and `insecure_tls` are not set together.
- At most one source of each kind is `default`.
- `ip` is for a `vcenter` source only. It pins the host name in `url` to that address. Two sources that use one host name must give it the same address.

Terraform checks all of these before it plans, and each failure has its own message. `v2vd` checks the file again when it starts.

## Option A: add a source with Terraform

### Step 1: Add it to `sources`

In `deploy/terraform/terraform.tfvars`, set `sources`. This adds a second vCenter to a control VSI that already has one in `vcenter_url`:

```hcl
sources = [
  {
    name       = "paris-vc"
    kind       = "vcenter"
    url        = "https://vc-paris.example.com/sdk"
    thumbprint = "12:34:...:AB"
    ip         = "10.40.0.7"
  },
]
```

Leave `vcenter_url` and the other old variables as they are. The first vCenter keeps its name, `vcenter`, and its logins. To give it a name of your own instead, see "Rename the first source".

Each entry takes the fields of Table 1.

| Field | Used by | Meaning |
|---|---|---|
| `name`, `kind`, `url` | all | The source's name, kind and API address. A `classic` source can leave `url` out, which means the public Classic API address. |
| `thumbprint` | `vcenter` | SHA-256 fingerprint of the vCenter's certificate. Required. |
| `ip` | `vcenter` | Pins the host name in `url` to this IPv4 address on the control VSI. |
| `ca_pem` | `vbr`, `hyperv`, `ocpv` | The server's public certificate, inline, as PEM text. |
| `insecure_tls` | `vbr`, `hyperv`, `ocpv` | Accept any certificate. Use only on a lab network. `v2vd` logs a warning at every start. |
| `allow_rescue` | `classic` | `false` forbids `v2vd` from starting a Classic server's rescue system. The default is `true`. Written to the sources file as `allowRescue` only when `false`. |
| `share` | `hyperv` | The SMB path that holds the host's VM folders. Required. |
| `smb_no_encryption` | `hyperv` | Mount the share without SMB 3 encryption. Lab hosts only. |
| `default` | all | The default source of its kind. |

*Table 1. The fields of a `sources` entry.*

### Step 2: Check the plan

```text
cd deploy/terraform && terraform plan
```

**The plan replaces the control VSI.** The sources file and `V2V_SOURCES_FILE` are part of the control VSI's user data, and any change to user data replaces the VSI. Changing `vcenter_url` does the same today, so `sources` and `vcenter_url` behave alike. The replacement keeps its address and its data volume, and so its records and every login. A cold or Veeam move that is running when the VSI is replaced is not resumed. Run `v2v move list` first, and apply only when no cold or Veeam move is running.

**With moves running, do not change `sources` in Terraform.** Edit the sources file on the control VSI and reload `v2vd` instead, as in "Change sources while moves run". Then, at a time when no cold or Veeam move runs, bring the `sources` variable in line with the file and apply. Until you do, the next replacement of the control VSI writes the file from Terraform again and drops what you added by hand.

### Step 3: Apply

```text
terraform apply
```

The control VSI writes the sources file to its data volume, at `/var/lib/v2vd/etc/sources.yaml`, beside the env file, in a folder owned by root. `/etc/v2vd-sources.yaml` links to it, so a later replacement finds the file where it was. `terraform output sources_file` shows what was written.

### Step 4: Set the new source's login

`terraform output sources_credentials_commands` lists one command for each source. Run each one. Each reads the login from your keyboard, hidden, and writes it to the control VSI's env file:

```text
ssh -t ubuntu@<control_vsi_ip> sudo v2v-set-credentials vcenter --source paris-vc
```

A `vcenter`, `vbr` or `hyperv` source takes a user name, then a password. An `ocpv` source takes a service account token, and a `classic` source takes the account's IBM Cloud API key. The source's variables are `V2V_SRC_<NAME>_USERNAME` and `_PASSWORD`, or `_TOKEN`, with the name in upper case and hyphens as underscores: `paris-vc` gives `V2V_SRC_PARIS_VC_PASSWORD`. `v2vd` does not start until every source in the file has its login.

No login is ever a Terraform variable, so none reaches the state file.

## Option B: add a source with `install.sh`

### Step 1: Write the sources file

On your laptop or the control VSI, write `sources.yaml`:

```yaml
sources:
  - name: paris-vc
    kind: vcenter
    url: https://vc-paris.example.com/sdk
    thumbprint: "12:34:...:AB"
    ip: 10.40.0.7
```

The keys are `name`, `kind`, `url`, `thumbprint`, `ip`, `caPem`, `insecureTls`, `share`, `smbNoEncryption` and `default`. They are the fields of Table 1, with the camel-case spelling for the three that have more than one word. `caPem` holds the certificate inline, as a block:

```yaml
    caPem: |
      -----BEGIN CERTIFICATE-----
      ...
      -----END CERTIFICATE-----
```

### Step 2: Add the login to the env file

The env file you give `install.sh` replaces `/etc/v2vd.env`, so it must hold every login. Add the new source's login to it, using the variable names of the sources file:

```text
V2V_SRC_PARIS_VC_USERNAME=<user name>
V2V_SRC_PARIS_VC_PASSWORD=<password>
```

The env file holds secrets. Keep it out of any archive and out of version control.

### Step 3: Install

```sh
sudo ./install.sh --sources sources.yaml v2vd v2vd.env v2v
```

`--sources` copies the file to `/etc/v2vd-sources.yaml` (mode 0644, owner root) and sets `V2V_SOURCES_FILE` in the env file. Without `--sources`, a file already at that path is kept and the env file is made to name it, so an upgrade does not drop your sources.

When `v2vd` is running and only the sources or their logins change (the same `v2vd` binary and unit file, and no other setting changed in the env file), `install.sh` reloads `v2vd`, and running moves go on. Any other change restarts it. A restart cancels and tidies any cold move in flight and ends a Veeam move as interrupted; warm moves are resumed. Run `v2v move list` first when you also upgrade `v2vd` or change another setting.

The install without internet takes the same option. The bundle never holds a sources file. Copy `sources.yaml` to the control VSI beside the bundle, and run `sudo ./install.sh --sources sources.yaml v2vd v2vd.env v2v` as in Step 7 of [Install v2vd with no internet access](install-without-internet.md).

### Add a login to a running control VSI

If the control VSI is already running and the sources file is in place, set the login with `v2v-set-credentials`, as in Option A, Step 4. With one source of a kind, the command needs no `--source`, and it writes the same variables as before (`GOVC_USERNAME` and `GOVC_PASSWORD` for the legacy vCenter). With several of one kind and no `--source`, it stops, lists the names and changes nothing.

When `v2vd` is running, `v2v-set-credentials` applies a source's login with `systemctl reload v2vd`: running moves go on and `v2vd` is not restarted. When `v2vd` is not running, the command starts it. `v2v-set-credentials ibm` (the IBM Cloud API key) still restarts `v2vd`.

## Step 5: Check that `v2vd` started

```text
ssh ubuntu@<control_vsi_ip> sudo journalctl -u v2vd -n 50
```

`v2vd` refuses to start when the sources file does not parse, a name is not valid or is used twice, a kind is unknown, a source lacks a setting or its login, `ca_pem` and `insecure_tls` are both set, or two sources of one kind are `default`. It prints one error that lists every fault, naming each source and setting and never a value.

Two names for one address are allowed, with a warning. They share one set of limits, because they are one server.

## Limits with several sources

Each source address has limits of its own, and the total does not grow:

- **vCenter:** the running moves hold at most 48 NFC connections on each vCenter, 8 for each disk. A move on one vCenter is never refused for what another vCenter holds.
- **VBR server:** at most two Veeam moves run at once from each VBR server.
- **In total:** at most `V2V_MAX_MOVES` moves (10 by default) run at once, whatever their sources. A batch across five vCenters still runs ten at a time.
- **The same VM:** the same moref on two vCenters is two VMs, and both may move at once. The same VM reached through two names for one address is one VM, and a second move of it is refused.

A move refused for a limit is not queued. The refusal keeps its code (`nfc-connections-over-limit`, `vbr-moves-at-limit`, `move-vm-in-use`) and names the source. A batch's first wave is checked against each source's limit, and every source over its limit is named.

## Step 6: Prove one move before a batch

For a vCenter, `v2vd` reaches each ESXi host on TCP 902 and resolves its name from the worker. Whether the VPC can do that for the second vCenter's hosts is your network. Move one small VM from the new vCenter first. If the worker cannot reach the host, that move fails at the worker's start and names the host.

## Pin a vCenter's host name

If the VPC's resolver does not know the vCenter's name, set `ip`. The control VSI then pins the host name in `url` to that address in `/etc/hosts` before every start of `v2vd`. A host name has one address on one machine, so two sources that use one host name with two different addresses are refused. `vcenter_ip` and the `ip` of a source count together: they must agree for the same host.

## Rename the first source

To give the first vCenter a name of your own, add it to `sources` with the same address and `default = true`, set its login under the new name, remove the old `vcenter_*` variables, and apply. Plans that have no source name and old records keep working, because the address finds the source.

## When a source does not answer

`v2vd` starts when at least one vCenter source passes its start check, and logs a warning for each that does not. While it runs, each listing, plan and move opens its own connection to its own source, so a source that does not answer fails only the work that needs it:

- A listing or plan for that source is refused with `source-unreachable`, which names the source. A vCenter login that gets no answer is given up after 30 seconds. The other sources list and plan as before.
- A batch with an entry for that source is refused whole, and the refusal names every such entry. Remove those entries and start the rest, or wait for the source to answer.
- A move already running on another source goes on, and can be cancelled.

`v2v sources list` and `GET /api/v1/sources` show each source's last check.

## Change sources while moves run

A restart cancels cold moves in flight, so a change to the sources or their logins goes in by a **reload**, which does not stop running moves:

```text
sudo systemctl reload v2vd
```

A reload makes `v2vd` read two files again: the sources file, and the env file `/etc/v2vd.env` for the source settings and logins only (the `GOVC_*`, `VBR_*`, `HYPERV_*`, `OCPV_*`, `CLASSIC_*` and `V2V_SRC_*` variables, and `V2V_SOURCES_FILE`). The control VSI keeps the sources file at `/var/lib/v2vd/etc/sources.yaml` when Terraform made it, or at `/etc/v2vd-sources.yaml` when `install.sh` did; `/etc/v2vd-sources.yaml` works for both. Edit them as root. On a control VSI that Terraform made, both names in `/etc` are links to files on the data volume: edit the file each link points to (`readlink -f /etc/v2vd.env`), because an editor that replaces the link writes a plain file in `/etc`, which the next replacement of the control VSI loses. Keep `/etc/v2vd.env` a plain file of mode 0640, owner root, group `v2vd`, or the reload cannot read it; `v2v-set-credentials` and `install.sh` refuse to write it through a link.

After every reload, check the log:

```text
sudo journalctl -u v2vd -n 20
```

- **The reload applied.** The log has one line `sources reloaded: added ...; changed ...; removed ...`, naming each source and never a value, followed by the sources now in force.
- **The reload was refused.** A fault in either file leaves the sources in force unchanged. The log has one `sources-reload-refused` error that lists every fault, as a start does, with no value. Fix the file and reload again.
- **A setting needs a restart.** A reload does not apply the IBM Cloud API key, the listen address, `V2V_MAX_MOVES`, the access group or the TLS files. If one of them changed in the env file, the log names it with `setting-needs-restart` and the reload applies the sources anyway. The setting takes effect at the next `systemctl restart v2vd`.

A reload does not check that a new source answers. As at start, `v2v sources list` shows whether each source answered its last check.

A control VSI installed before this version has a unit file with no reload, and `systemctl reload v2vd` fails with "Job type reload is not applicable". Install this version once, at a time when no cold move runs, to get it.

### Add a source

1. Add the entry to the sources file, with the fields of Table 1 in camel case (Option B, Step 1). If the env file has no `V2V_SOURCES_FILE` line, because the control VSI had no sources file yet, add `V2V_SOURCES_FILE=/etc/v2vd-sources.yaml` to `/etc/v2vd.env`.
2. Set its login: `sudo v2v-set-credentials vcenter --source paris-vc`. The command reloads `v2vd` itself.

The new source can be listed and moved from at once. Running moves are not touched.

### Change a source

Edit its entry (address, certificate rule or share), or set a new login with `v2v-set-credentials`, then reload. The change applies to new listings, plans and moves only. A move that is running keeps the settings it started with and finishes on them.

A later step of an old move, such as a cancel or a resumed warm copy, connects with the settings in force at that time. If the source's address changed, that step is refused with `source-address-mismatch`, because a VM is known only inside its own server. Put the address back and reload to let the move go on.

## Remove a source while moves run

Delete its entry from the sources file and reload. A source with no running move goes at once. A source that still has running moves is kept as **removing**:

- The moves already running on it go on, and can be cancelled and tidied as normal.
- It takes no new work: a listing, plan or move that names it is refused with `source-removing`, which names it.
- `v2v sources list` shows it as `removing`.
- When its last move ends, it goes, and the log says so. A move that `v2v --local` ends in another process is seen at the next reload or the next end of a move in `v2vd`.

When a source has gone, the log says `source <name> has left the sources, and its login V2V_SRC_<NAME>_* is still in the env file`. `v2vd` runs as the `v2vd` user and cannot write the env file, which root owns, so the login lines stay until you remove them. Run, as root:

```text
sudo v2v-set-credentials forget paris-vc
```

The command removes only that source's `V2V_SRC_<NAME>_USERNAME`, `_PASSWORD` and `_TOKEN` lines, through the same safe writer as every other change to the env file. It refuses a name that is still in the sources file, and the legacy names (`vcenter`, `vbr`, `hyperv`, `ocpv`), and then changes nothing. Run it only after the log line appears: for a source that still has running moves, that is when the last move ends.

A restart is different: it cannot keep a source that the file no longer has, and refuses to resume a move on it with `source-removed`. With Terraform or `install.sh` with a new `v2vd`, remove a source only after its last move ends.

## Give one source its own networks and datastores

Two vCenters can call different networks by the same name, or have datastores with different roles. A mapping can hold a block for one source under `sources`. The shared `networks` and `datastores` stay as they are, and apply to every source with no block of its own.

```yaml
name: lab
networks:
  "VM Network": v2v-london-subnet
datastores:
  ds1: general-purpose
resourceGroup: vsphere-2-vpc-rg
tags: ["project:vsphere-2-vpc"]
sources:
  paris-vc:
    networks:
      "VM Network": v2v-paris-subnet
    datastores:
      ds1: 5iops-tier
```

For a VM, `v2vd` looks a network or datastore up in this order: the value in the plan request, then the block of the VM's source, then the shared table. The resource group and tags are always the shared ones. A mapping file with no `sources` block reads and works as before.

Save the file with `v2v mapping save <file>` or `PUT /mappings/<name>`. Saving is refused with `mapping-source-unknown`, naming the source, when a block names a source that is not configured. If a source is removed after the mapping was saved, the mapping still works: `v2vd` writes one line to its log naming the mapping and the source, and ignores that block.

The Mappings page of the web interface does not show or edit the `sources` block. When you edit a mapping on the page and save it, the page sends the block back as it loaded it, so it is kept. To change the block, use the file or the API.

## Next steps

- [Install v2vd with Terraform](install-with-terraform.md).
- [Look up the settings of v2vd](settings.md).
