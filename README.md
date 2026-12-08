# vsphere-2-vpc (v2v)

v2v moves machines to IBM Cloud VPC virtual servers and bare metal servers. A move reads the source machine's disks, writes them to new VPC volumes, converts the guest so it starts on VPC, and creates the new server. The sources are VMware vSphere VMs, IBM Cloud Classic servers, Hyper-V VMs, OVA files, OpenShift Virtualization VMs and backups held by Veeam Backup & Replication.

Two programs make up the tool. `v2vd` is the server. It runs on a small control server in your VPC, plans and runs the moves, and starts a temporary worker server for each move. `v2v` is the command line that talks to `v2vd`. `v2vd` also serves a web interface for planning and watching moves.

v2v is not an IBM product. It is not supported by IBM, VMware, Microsoft, Red Hat or Veeam.

## Status

v2v is working software under active development. It has been run against one IBM Cloud lab account, in one region, with one vCenter, and it has no tagged releases and no published programs or images. Each guide page says what was tested on that move path and what was not. A move creates billable resources and shuts down or copies real machines, so try it on machines you can lose first.

## Requirements

- Git, `make` and Go. The Go version is in `go.mod`.
- Node.js and npm, only to rebuild the web interface. The built interface is in `web/dist`, so a Go-only build needs no Node.
- Terraform 1.7 or later and the IBM Cloud CLI, to install `v2vd` on a control server.
- An IBM Cloud account with a VPC, and an API key that can create the resources a move needs. The guide lists the roles.
- A source to move from, and network access from your VPC to it.

## Build

```
git clone https://github.com/commsology/vsphere-2-vpc.git
cd vsphere-2-vpc
make build
```

`make build` writes `bin/v2vd-linux-amd64` and `bin/v2v-linux-amd64`, the Linux x86-64 programs for the control server, and `bin/v2v` for the machine you build on. To run the tests, run `make test`. The Terraform module has its own checks, which need Terraform and no IBM Cloud account: `make tf-test`.

## Install and use

The control server is a VSI in your VPC. Install it with the Terraform module in `deploy/terraform`, or without internet access with the bundle that `make bundle` builds. Then plan and start a move:

```
v2v plan --vm <name> --subnet <subnet id> -o plan.yaml
v2v move start --cold plan.yaml
```

The guide has a page for each step and each move path: install, sources, settings, the web interface, Classic, Veeam, bare metal, licences and billing, failed moves, exporting records and removing v2vd. It also has tutorials that move a Classic virtual server, a Windows Classic server and a running Linux Classic server. The HTTP API that the web interface and `v2v` use is described in `docs/guide/api-reference.md`. The guide is at <https://www.commsology.com/tools/v2v/> and the tutorials are at <https://www.commsology.com/tutorials/v2v/>. The page source is in `docs/guide`.

## Licence

Apache License 2.0. See `LICENSE`.

## Contributions

This repository is published from a private source repository, and each publish replaces its files. Pull requests and issues are not accepted here. To contact the author, use the contact details on <https://www.commsology.com>.
