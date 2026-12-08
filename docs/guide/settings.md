# Look up the environment settings of v2vd and the v2v command

The `v2vd` server and the `v2v` command line read environment variables. This page lists every one, with its default and whether it is required.

![Environment variables configure v2vd, and v2v on your computer. v2vd reads its settings when it starts. Each source setting names a place that v2vd moves machines from. The v2v command reads its address and certificate fingerprint from the environment.](images/settings.drawio.svg)

[Download the editable diagram](images/settings.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. v2vd reads its settings when it starts
2. Each source setting names a place that v2vd moves machines from
3. The v2v command reads its address and certificate fingerprint from the environment

Credentials come only from the environment, never from options. `v2vd` and `v2v` never print a secret value.

## Terms used in this page

- **Source group:** the variables that connect `v2vd` to one place a move reads from. The `GOVC_*` variables are the vCenter group, for a vSphere move. The `VBR_*` variables are the VBR group, for a Veeam move. The `HYPERV_*` variables are the Hyper-V group, for a Hyper-V move. The `OCPV_*` variables are the OpenShift Virtualization group, for a move of a VM from an OpenShift cluster. The `CLASSIC_*` variables are the Classic group, for a move of a Classic virtual server or Classic bare metal server.
- **Complete group:** a source group with every variable set that it needs. The vCenter group needs `GOVC_URL`, `GOVC_USERNAME`, `GOVC_PASSWORD` and `GOVC_THUMBPRINT`. The VBR group needs `VBR_URL`, `VBR_USERNAME` and `VBR_PASSWORD`. The Hyper-V group needs `HYPERV_URL`, `HYPERV_USERNAME`, `HYPERV_PASSWORD` and `HYPERV_SHARE`. The OpenShift Virtualization group needs `OCPV_API_URL` and `OCPV_TOKEN`. The Classic group needs `CLASSIC_API_KEY`.
- **Secret:** a value that `v2vd` and `v2v` redact from every line they print.

## Which source settings v2vd needs

`v2vd` needs at least one complete source group. With only the vCenter group it runs vSphere moves. With only the VBR group it runs Veeam moves. With only the Hyper-V group it plans Hyper-V moves (this version does not yet run them). With only the OpenShift Virtualization group it runs OpenShift Virtualization moves. With more than one group it does what each allows. With neither it does not start, and says so with `no-source-configured`. A command that needs a source group that `v2vd` does not have fails with `source-not-configured`.

## What an OpenShift Virtualization source needs: a certificate and two network paths

A move from an OpenShift Virtualization cluster uses two connections. Each has its own certificate and its own network path.

### The certificate for `OCPV_CA_FILE`

`OCPV_CA_FILE` (`ocpv_ca_pem` in Terraform, `ca_pem` in a sources file) names the file that holds the certificate that `v2vd` checks the cluster's API server against.

- The file must hold the certificate that the address in `OCPV_API_URL` presents.
- A private API address, such as `c113.private.eu-de.containers.cloud.ibm.com` on a ROVS cluster, presents the cluster's own certificate. It is issued to `CN=kubernetes` and signed by the cluster's own root authority. It does not present the public wildcard certificate that the public address presents. Give the file the chain that the private address presents.
- To read the chain that an address presents, connect to its host and port with a TLS client and save the certificates it sends. Check the issuer of each certificate before you use it.
- The file is not used for the disk download. The download checks the certificate that the cluster's export reports for its own route, which the tool reads from the export.

### Network path 1: `v2vd` to the API server

`v2vd` runs on the control VSI, so the control VSI must reach the host and port in `OCPV_API_URL`.

- A security group on the cluster must admit the control VSI's subnet. On one single-node cluster the group admitted TCP 443 and 6443 only from two other ranges, and a plan from the control VSI timed out.
- On a ROVS cluster the control VSI reached the private name over the IBM Cloud private service network. No Transit Gateway route and no rule on the virtual private endpoint gateway's group was needed.
- Check which port the private address uses before you write a rule for it.

### Network path 2: the worker to the export

The disks do not come through the API server. The worker downloads each disk from the export's route, `virt-exportproxy-openshift-cnv.<the cluster's ingress subdomain>`, on TCP 443.

- On the ROVS cluster that route is on the cluster's public load balancer. The worker, on the bare metal server, reached it through the subnet's public gateway, so the data did not use the private path.
- A VPC whose subnet has no public gateway has no path to that route unless you provide one. Check the path from a server in that subnet before you start a move.
- The plan check does not test this path. On one cluster the plan passed and the move then failed in its fetch step because the worker could not reach the export.
- A private-only VPC (the Terraform `private_only` setting): check the same path before you use it with an OpenShift Virtualization source.


## Name more sources in a sources file

`V2V_SOURCES_FILE` names a YAML file that lists more vCenters, VBR servers, Hyper-V hosts, OpenShift clusters and Classic accounts, each with a name, a kind (`vcenter`, `vbr`, `hyperv`, `ocpv` or `classic`), its `url` and its certificate rule. A `classic` source needs no `url` (it is the public Classic API unless you name another) and may set `allowRescue: false`. The file holds no login: each source's login is in the environment as `V2V_SRC_<NAME>_USERNAME`, `V2V_SRC_<NAME>_PASSWORD` or `V2V_SRC_<NAME>_TOKEN`, where `<NAME>` is the source's name in upper case with hyphens as underscores. A complete source group set by the `v2vd` variables is a source too, named `vcenter`, `vbr`, `hyperv`, `ocpv` or `classic`; the file cannot use those five names.

`v2vd` checks the file when it starts. A file it cannot read, a file that does not parse, a name that is not valid or is used twice, an unknown kind, a missing setting, both `caPem` and `insecureTls`, or two default sources of one kind stop `v2vd`, and one error lists every fault by source and setting. Two names for one address are allowed, with a warning in the log. At start `v2vd` writes each source, its kind, host and certificate rule to its log, and checks that each vCenter source answers: it does not start only when every source fails. `GET /api/v1/sources` and `v2v sources list` show the sources and whether each answered its last check.

A change to the sources or their logins goes in by a reload, which does not stop running moves: `systemctl reload v2vd`. `v2vd` reads the sources file and the env file named by `V2V_ENV_FILE` again and checks them as at start. A fault leaves the sources in force unchanged and logs one `sources-reload-refused` error that lists every fault. See [Several sources](several-sources.md) for adding, changing and removing a source while moves run.

## Give the control VSI a way to resolve the vCenter name

`v2vd` connects to the vCenter by the host name in `GOVC_URL`. A control VSI uses its VPC's DNS resolver, which does not know a private vCenter name such as `vcenter.lab.example`. Before you start `v2vd`, make that name resolve from the control VSI in one of two ways:

- Point the VPC at a DNS resolver that knows the name, for example a custom resolver in the VPC's DNS service that forwards the vCenter's zone to your DNS server.
- Add a line with the vCenter's address and name to `/etc/hosts` on the control VSI, for example `10.134.54.3 vcenter.lab.example`.

The control VSI also needs a network route to the vCenter's port (443 unless `GOVC_URL` gives another). At start `v2vd` looks up the name and opens a connection to that port. If either fails, `v2vd` reports `vcenter-name-unresolvable` or `vcenter-unreachable`. When the vCenter group is the only source group, `v2vd` then does not start. When the VBR group is set too, `v2vd` writes the problem to its log as a warning and starts, because Veeam moves do not need the vCenter.

## Open the web page of v2vd

`v2vd` serves its web page on the address in `V2V_LISTEN`, at the path `/`. The page sets its session cookie with the `Secure` attribute, so the browser sends the cookie only to an `https://` address or to `localhost`. From a laptop, run `ssh -L 8443:localhost:8443 <control VSI>` and open `https://localhost:8443/`. The self-signed certificate that `v2vd` makes when `V2V_TLS_CERT` is not set triggers a browser warning. Set `V2V_TLS_CERT` and `V2V_TLS_KEY` to a certificate that the browser trusts for the address you open, to avoid it. [Plan and watch a VM move in the v2vd web interface](web-interface.md) describes the page.

<a id="v2vd"></a>

## v2vd settings: IBM Cloud and vCenter

`v2vd` reads these when it starts. Change one, then restart `v2vd`.

| Variable | Default | Required | Description |
|---|---|---|---|
| `IC_API_KEY` | none | Yes | The IBM Cloud API key that `v2vd` uses. It creates and deletes the servers, workers and volumes of a move. Secret. |
| `GOVC_URL` | none | vCenter group | The address of the vCenter that holds the VMs to move, for example `https://vcenter.example.com`. |
| `GOVC_USERNAME` | none | vCenter group | The login `v2vd` uses on the vCenter. |
| `GOVC_PASSWORD` | none | vCenter group | The password of the vCenter login. Secret. |
| `GOVC_THUMBPRINT` | none | vCenter group | The SHA-256 fingerprint of the vCenter's certificate. `v2vd` trusts the vCenter only when its certificate matches. |

*Table 1. The `v2vd` variables for IBM Cloud and vCenter.*

## v2vd settings: Veeam Backup & Replication

| Variable | Default | Required | Description |
|---|---|---|---|
| `VBR_URL` | none | VBR group | The address of the Veeam Backup & Replication server whose backups `v2vd` moves, for example `https://vbr.example.com:9419`. |
| `VBR_USERNAME` | none | VBR group | The VBR login `v2vd` uses. It needs only the rights to read restore points and present them. |
| `VBR_PASSWORD` | none | VBR group | The password of the VBR login. It is read from the environment only and never shown, logged or recorded. Secret. |
| `VBR_CA_FILE` | none | No | Path to a PEM file with the certificate of the VBR server, or the authority that signed it. Set this or `VBR_INSECURE_TLS`, not both. With neither, the system's certificate authorities are used. |
| `VBR_INSECURE_TLS` | `false` | No | Set to `true` to accept any certificate from VBR. Use it only on a lab network. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value. |

*Table 2. The `v2vd` variables for Veeam Backup & Replication.*

## v2vd settings: Hyper-V

| Variable | Default | Required | Description |
|---|---|---|---|
| `HYPERV_URL` | none | Hyper-V group | The https address of the WinRM service of the Hyper-V host whose VMs `v2vd` moves, for example `https://hv.example.com:5986/wsman`. Only https is used. Set the Hyper-V variables to move Hyper-V VMs, as well as or instead of the others. |
| `HYPERV_USERNAME` | none | Hyper-V group | The Hyper-V host login `v2vd` uses over WinRM. It needs the rights to read, stop and start VMs. |
| `HYPERV_PASSWORD` | none | Hyper-V group | The password of the Hyper-V host login. It is read from the environment only and never shown, logged or recorded. Secret. |
| `HYPERV_SHARE` | none | Hyper-V group | The SMB path that holds the VM folders of the host, for example `\\hv.example.com\VMShare`. The worker reads a VM's disks from it. A VM with a disk outside it is refused when its plan is made. |
| `HYPERV_CA_FILE` | none | No | Path to a PEM file with the certificate of the Hyper-V host's WinRM service, or the authority that signed it. Set this, `HYPERV_CERT_SHA256` or `HYPERV_INSECURE_TLS`, not more than one. With none, the system's certificate authorities are used. |
| `HYPERV_CERT_SHA256` | none | No | The SHA-256 fingerprint of the Hyper-V host's own WinRM certificate: 64 hex digits, with or without colons. Only that certificate is accepted, even when it has no Subject Alternative Name (a Windows self-signed certificate has none, and Go refuses it as a CA file), and only within its validity dates. Set this, `HYPERV_CA_FILE` or `HYPERV_INSECURE_TLS`, not more than one. To get the fingerprint, run `openssl s_client -connect HOST:5986 </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256`, or on the host in PowerShell: `$c = Get-ChildItem Cert:\\LocalMachine\\My\\<thumbprint>; -join ([Security.Cryptography.SHA256]::Create().ComputeHash($c.RawData) | ForEach-Object { $_.ToString('X2') })`. The SHA-1 thumbprint that Windows shows is not accepted. |
| `HYPERV_INSECURE_TLS` | `false` | No | Set to `true` to accept any certificate from the Hyper-V host. Use it only on a lab network. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value. |
| `HYPERV_AUTH` | `basic` | No | How v2vd signs in to the Hyper-V host: `basic` (HTTP Basic over WinRM, and an NTLM mount of the share) or `kerberos`, for a host that allows Kerberos only. With `kerberos`, set `HYPERV_KRB_REALM` and `HYPERV_KRB_KDC`, give `HYPERV_URL` and `HYPERV_SHARE` by DNS name (an IP address is refused), and give `HYPERV_USERNAME` as the plain account name. The control VSI and the worker need TCP 88 to the domain controller, and clocks within 5 minutes of it. It is not case sensitive. v2vd does not start with any other value. |
| `HYPERV_KRB_REALM` | none | With `HYPERV_AUTH=kerberos` | With `HYPERV_AUTH=kerberos`, the Active Directory domain of the login, for example `corp.example.com`. It is used in capitals. Required with `kerberos`; v2vd refuses it with `basic`. |
| `HYPERV_HOST_ADDR` | none | No | With `HYPERV_AUTH=kerberos`, the IP address of the share's host, for example `10.250.108.70`. Kerberos needs the host's name, and the VPC's resolver may not know it, so the worker adds a line for that name and this address to `/etc/hosts` for the move and takes it out when the move ends. Without it the worker must resolve the name itself, or the move stops and says so. It does not change the control VSI, which needs its own pin or resolver. v2vd refuses it with `basic`. |
| `HYPERV_KRB_KDC` | none | With `HYPERV_AUTH=kerberos` | With `HYPERV_AUTH=kerberos`, the domain controller that issues tickets, as a host name or address with an optional port, for example `dc1.corp.example.com` or `10.0.0.5:88`. The default port is 88. Only TCP is used. Required with `kerberos`; v2vd refuses it with `basic`. |
| `HYPERV_SMB_NO_ENCRYPTION` | `false` | No | Set to `true` to let the worker mount the Hyper-V share without SMB encryption. By default the worker mounts it with SMB 3 encryption, so the disks are encrypted on the network; set this only for a lab host that refuses encryption, because it sends the disks unencrypted. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value. |

*Table 3. The `v2vd` variables for Hyper-V.*

## v2vd settings: OpenShift Virtualization and Classic

| Variable | Default | Required | Description |
|---|---|---|---|
| `OCPV_API_URL` | none | OpenShift Virtualization group | The https address of the API server of the OpenShift cluster whose OpenShift Virtualization VMs `v2vd` moves, for example `https://api.sno.example.com:6443`, with no path. Set the OpenShift Virtualization variables to move these VMs, as well as or instead of the others. |
| `OCPV_TOKEN` | none | OpenShift Virtualization group | The token of a service account of that cluster. It needs to get and list `virtualmachines`, `virtualmachineinstances`, `datavolumes` and `persistentvolumeclaims`, to patch `virtualmachines` (to stop and start a VM), to create, get and delete `virtualmachineexports` (`export.kubevirt.io`), and to get `secrets` (the export's token), in the namespace of each VM to move. It is read from the environment only and never shown, logged or recorded. Secret. |
| `OCPV_CA_FILE` | none | No | Path to a PEM file with the certificate of the cluster's API server, or the authority that signed it. Set this or `OCPV_INSECURE_TLS`, not both. With neither, the system's certificate authorities are used. |
| `OCPV_INSECURE_TLS` | `false` | No | Set to `true` to accept any certificate from the cluster's API server. Use it only on a lab network. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value. |
| `CLASSIC_API_KEY` | none | Classic group | An IBM Cloud API key of a user of the Classic account whose virtual servers and bare metal servers `v2vd` moves. The key reads the Classic API, so the user needs the Classic permission View Hardware Details (and its virtual server equivalent) for each server to move; the later steps of a Classic move need more, limited to the servers to be moved and never including Cancel Server. It is read from the environment only and never shown, logged or recorded. Secret. |
| `CLASSIC_ALLOW_RESCUE` | `true` | No | Set to `false` to forbid `v2vd` from starting a Classic server's rescue system, which a move from Classic needs to read the server's disks. With `false`, `v2vd` reads and plans Classic servers but never starts a rescue system. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. `v2vd` does not start with any other value. |
| `CLASSIC_COS_INSTANCE` | none | With `CLASSIC_COS_API_KEY` | The GUID of an IBM Cloud Object Storage instance. A plan that reads a Windows Classic virtual server by image capture (`classic.readWay: image`) exports the image to a bucket that the move makes in this instance, in the region of the new server, and deletes the bucket when the move ends. It applies to the Classic account of `CLASSIC_API_KEY`, not to a named account of the sources file. |
| `CLASSIC_COS_API_KEY` | none | With `CLASSIC_COS_INSTANCE` | An IBM Cloud API key with the Writer role on that instance. Classic uses it to write the exported image, and `v2vd` uses it to make and delete the move's bucket and to give the worker a short-lived token for the download. Secret: read from the environment only, never shown, logged or recorded. |

*Table 4. The `v2vd` variables for OpenShift Virtualization and Classic.*

## v2vd settings: sources file and source logins

| Variable | Default | Required | Description |
|---|---|---|---|
| `V2V_SOURCES_FILE` | none | No | Path to the sources file, YAML, that names more vCenters, VBR servers, Hyper-V hosts and OpenShift clusters beside the ones the `v2vd` variables set: for each, its name, kind, address and certificate rule, and never a login. Empty means no file: the `v2vd` variables are the only sources. Terraform and `install.sh` set it to `/etc/v2vd-sources.yaml`. `v2vd` does not start if the file cannot be read or has a fault, and its error lists every fault by source and setting. |
| `V2V_ENV_FILE` | none | No | Path to the env file that `v2vd` reads again at a reload (`systemctl reload v2vd`, or SIGHUP), for the source settings and logins only: the `GOVC_*`, `VBR_*`, `HYPERV_*`, `OCPV_*` and `V2V_SRC_*` variables and `V2V_SOURCES_FILE`. Every other setting in it still needs a restart, and a reload that finds one changed logs `setting-needs-restart` naming it. The unit file that Terraform and `install.sh` install sets it to `/etc/v2vd.env`; the file must be readable by the `v2vd` group (mode 0640, owner root). Empty means a reload reads only the sources file. |
| `V2V_SRC_<NAME>_USERNAME` | none | No | The login `v2vd` uses on the source of the sources file named `<NAME>`: the source's name in upper case, with hyphens as underscores, so `london-vc` reads `V2V_SRC_LONDON_VC_USERNAME`. For a vCenter, VBR or Hyper-V source. |
| `V2V_SRC_<NAME>_PASSWORD` | none | No | The password of that login. It is read from the environment only and never shown, logged or recorded. Secret. |
| `V2V_SRC_<NAME>_TOKEN` | none | No | The service account token `v2vd` uses on an OpenShift source of the sources file named `<NAME>`, or the IBM Cloud API key it uses on a Classic source. It is read from the environment only and never shown, logged or recorded. Secret. |

*Table 5. The sources file and source login variables of `v2vd`.*

## v2vd settings: access and server

| Variable | Default | Required | Description |
|---|---|---|---|
| `V2V_ACCESS_GROUP_ID` | none | Yes | The id of the IBM Cloud access group whose members may use `v2vd`. Without it `v2vd` would be open to the whole account, so it does not start. |
| `V2V_LISTEN` | `:8443` | No | The address and port `v2vd` listens on, as `host:port`. An empty host means every address. |
| `V2V_DATA_DIR` | `.v2v` in the home directory of the user that runs `v2vd` | No | The folder where `v2vd` keeps the move records and its self-signed certificate. The `v2v` command reads the same variable for its `--data-dir` when the option is not given. sudo drops the environment, so give `--data-dir` explicitly when you run `sudo -u v2vd v2v --local`. |
| `V2V_TLS_CERT` | none | No | Path to the PEM certificate `v2vd` serves. Set it together with `V2V_TLS_KEY`. When neither is set, `v2vd` makes a self-signed certificate once and prints its fingerprint. |
| `V2V_TLS_KEY` | none | No | Path to the PEM private key of `V2V_TLS_CERT`. |
| `V2V_IAM_URL` | `https://iam.cloud.ibm.com`, or `https://private.iam.cloud.ibm.com` when `V2V_PRIVATE_ENDPOINTS` is `true` | No | The IBM Cloud IAM address that `v2vd` uses to check logins. |
| `V2V_PRIVATE_ENDPOINTS` | `false` | No | Set to `true` to send IAM and VPC API calls to their private addresses, for a server in a subnet with no internet. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2vd does not start with any other value. |
| `V2V_DEFAULT_TAGS` | none | No | Tags the web page's plan form fills in when its Tags field is blank, comma separated, for example `project:vsphere-2-vpc`. Each move puts its tags on every resource it makes. Empty means none: a blank field then makes untagged resources. |
| `V2V_MAX_MOVES` | `10` | No | How many moves `v2vd` runs at once. A whole number of 1 or more. A further move is refused with `move-limit-reached`; it is not queued. Veeam moves have a lower limit of their own: `v2vd` runs two at once for one VBR server, and a third is refused. |
| `V2V_WORKER_IMAGE` | none | No | The name of a prebuilt worker image, which holds every package a worker needs and the virtio-win ISO. A plan made without `--worker-image` uses it, and its worker then needs no internet access. Empty means the newest stock Ubuntu 24.04 image, whose worker installs packages at start. |
| `V2V_WORKER_SUBNET` | none | No | The name of a subnet that every worker is placed in, instead of the subnet of the server being moved. It must be in the VPC and zone of the plan. A worker always takes an address that no saved plan, unfinished batch entry or running move names, whichever subnet it is in; a subnet of its own also keeps workers out of the address pool of the subnets the moved servers keep their addresses in. Empty puts the worker in the target subnet. |
| `V2V_BM_PACKAGE_MIRRORS` | none | No | The host names of package mirrors that the bare metal check and the driver fetch may use beside the guest distribution's own (Ubuntu: archive.ubuntu.com, security.ubuntu.com, ports.ubuntu.com and any subdomain of archive.ubuntu.com; Debian: deb.debian.org, security.debian.org), comma separated, for example `mirror.corp.example,*.cache.example`; a name that starts with `*.` matches its subdomains. Before a bare metal move, the worker reads the guest's package sources to learn whether the network card driver can be installed, and the sources are the guest's own, so it contacts only these hosts, over http or https. When the driver is needed, the worker fetches its packages from the same hosts before switchover, with apt checking every signature and following no redirect, and installs them in the guest with no network after the final pass. It never contacts an address that is link-local, loopback, or in IBM Cloud's metadata and service ranges (161.26.0.0/16 and 166.8.0.0/14), nor a name that resolves into one, even when it is listed here. Empty means the distribution's mirrors only. |
| `V2V_REUSE_ALLOW_UNOWNED` | `false` | No | The one setting that lets a plan wipe a bare metal server this tool did not make. A plan that reuses a server (`--bm-reuse-server`) whose name does not start with `v2v-`, or that is not in the plan's resource group, is refused with `bm-reuse-not-ours` unless this is `true` and the plan also has `confirmWipe`. A plan author alone cannot allow it. Any other value is off. |

<a id="v2v"></a>

## v2v

The command line reads these on every run. With `--local` it runs the move itself and needs the IBM Cloud settings and the vCenter or VBR settings. Otherwise it signs in to `v2vd` and holds no vCenter or VBR credentials.

| Variable | Default | Description |
|---|---|---|
| `V2V_URL` | none | The address of `v2vd`, for example `https://10.0.0.5:8443`. Not used with `--local`. |
| `V2V_TOKEN` | none | An IBM Cloud IAM access token. Set this or `IC_API_KEY`. Secret. |
| `IC_API_KEY` | none | Your own IBM Cloud API key. In client mode `v2v` exchanges it for a token when `V2V_TOKEN` is not set. With `--local` it is the key that creates the resources. Secret. |
| `V2V_IAM_URL` | IBM Cloud's public IAM address | The IAM address that `v2v` uses to exchange `IC_API_KEY`. |
| `V2V_CA_FILE` | none | Path to a PEM file with the certificate that `v2vd` serves, or the authority that signed it. Set this or `V2V_TLS_FINGERPRINT`, not both. |
| `V2V_TLS_FINGERPRINT` | none | The SHA-256 fingerprint of the certificate of `v2vd`, 64 hex digits with or without colons. `v2vd` prints it at start. Set this or `V2V_CA_FILE`, not both. |

*Table 7. The client variables of `v2v`.*

## v2v settings with --local

With `--local`, `v2v` runs the move itself and reads these variables.

| Variable | Default | Description |
|---|---|---|
| `V2V_DATA_DIR` | `.v2v` in the home directory of the user that runs `v2v` | With `--local`, the folder where `v2v` keeps the move records, used when `--data-dir` is not given. Set it to the folder `v2vd` uses, `/var/lib/v2vd` on the control VSI, to reach the moves of `v2vd`. |
| `V2V_WORKER_IMAGE` | none | With `--local`, the name of a prebuilt worker image, which holds every package a worker needs and the virtio-win ISO. A plan made without `--worker-image` uses it, and its worker then needs no internet access. Empty means the newest stock Ubuntu 24.04 image, whose worker installs packages at start. |
| `V2V_WORKER_SUBNET` | none | With `--local`, the name of a subnet that every worker is placed in, instead of the subnet of the server being moved. It must be in the VPC and zone of the plan. Empty puts the worker in the target subnet. |
| `V2V_BM_PACKAGE_MIRRORS` | none | With `--local`, the host names of package mirrors that the bare metal check may use beside the guest distribution's own. Same rule as for v2vd. |
| `V2V_REUSE_ALLOW_UNOWNED` | `false` | With `--local`, the same setting as for `v2vd`: `true` lets a plan's `confirmWipe` take effect for a bare metal server this tool did not make. |
| `GOVC_URL` | none | With `--local`, the address of the vCenter. |
| `GOVC_USERNAME` | none | With `--local`, the vCenter login. |
| `GOVC_PASSWORD` | none | With `--local`, the password of the vCenter login. Secret. |
| `GOVC_THUMBPRINT` | none | With `--local`, the SHA-256 fingerprint of the vCenter's certificate. |
| `V2V_SOURCES_FILE` | none | With `--local`, the path of the sources file that `v2v sources list` reads, as `v2vd` does. |

*Table 8. The IBM Cloud, vCenter and v2v variables that `v2v --local` reads.*

## v2v settings with --local: other sources

| Variable | Default | Description |
|---|---|---|
| `VBR_URL` | none | With `--local`, the address of the VBR server. |
| `VBR_USERNAME` | none | With `--local`, the VBR login. |
| `VBR_PASSWORD` | none | With `--local`, the password of the VBR login. Secret. |
| `VBR_CA_FILE` | none | With `--local`, the PEM file with the certificate of the VBR server. Not with `VBR_INSECURE_TLS`. |
| `VBR_INSECURE_TLS` | `false` | With `--local`, `true` accepts any certificate from VBR. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value. |
| `HYPERV_URL` | none | With `--local`, the https address of the Hyper-V host's WinRM service. |
| `HYPERV_USERNAME` | none | With `--local`, the Hyper-V host login. |
| `HYPERV_PASSWORD` | none | With `--local`, the password of the Hyper-V host login. Secret. |
| `HYPERV_SHARE` | none | With `--local`, the SMB path that holds the host's VM folders. |
| `HYPERV_CA_FILE` | none | With `--local`, the PEM file with the certificate of the Hyper-V host's WinRM service. Not with `HYPERV_CERT_SHA256` or `HYPERV_INSECURE_TLS`. |
| `HYPERV_CERT_SHA256` | none | With `--local`, the SHA-256 fingerprint of the Hyper-V host's own WinRM certificate (64 hex digits, colons allowed). Only that certificate is accepted, even without a Subject Alternative Name. Not with `HYPERV_CA_FILE` or `HYPERV_INSECURE_TLS`. The SHA-1 thumbprint that Windows shows is not accepted. |
| `HYPERV_INSECURE_TLS` | `false` | With `--local`, `true` accepts any certificate from the Hyper-V host. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value. |
| `HYPERV_AUTH` | `basic` | With `--local`, `basic` or `kerberos`: how v2v signs in to the Hyper-V host. `kerberos` needs `HYPERV_KRB_REALM` and `HYPERV_KRB_KDC`, host names (not IP addresses) in `HYPERV_URL` and `HYPERV_SHARE`, and a plain account name in `HYPERV_USERNAME`. v2v refuses any other value. |
| `HYPERV_KRB_REALM` | none | With `--local` and `HYPERV_AUTH=kerberos`, the Active Directory domain of the login, for example `corp.example.com`. |
| `HYPERV_HOST_ADDR` | none | With `--local` and `HYPERV_AUTH=kerberos`, the IP address of the share's host. The worker pins the host name to it for the move. Without it the worker must resolve the name itself. |
| `HYPERV_KRB_KDC` | none | With `--local` and `HYPERV_AUTH=kerberos`, the domain controller as a host name or address with an optional port (default 88). Only TCP is used. |
| `HYPERV_SMB_NO_ENCRYPTION` | `false` | With `--local`, `true` lets the worker mount the Hyper-V share without SMB encryption. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value. |
| `OCPV_API_URL` | none | With `--local`, the https address of the OpenShift cluster's API server. |
| `OCPV_TOKEN` | none | With `--local`, the token of the cluster's service account. Secret. |
| `OCPV_CA_FILE` | none | With `--local`, the PEM file with the certificate of the cluster's API server. Not with `OCPV_INSECURE_TLS`. |
| `CLASSIC_API_KEY` | none | With `--local`, the IBM Cloud API key of a Classic user. Secret. |
| `CLASSIC_ALLOW_RESCUE` | `true` | With `--local`, `false` forbids `v2v` from starting a Classic server's rescue system. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. |
| `CLASSIC_COS_INSTANCE` | none | With `--local`, the GUID of the Object Storage instance that a plan with `classic.readWay: image` exports the image to. |
| `CLASSIC_COS_API_KEY` | none | With `--local`, the IBM Cloud API key with the Writer role on that instance. Secret. |
| `OCPV_INSECURE_TLS` | `false` | With `--local`, `true` accepts any certificate from the cluster's API server. It must be `true` or `false`, in any case; `1`, `0`, `t` and `f` also work. v2v refuses any other value. |

*Table 9. The Veeam, Hyper-V, OpenShift Virtualization and Classic variables that `v2v --local` reads.*
