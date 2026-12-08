# v2v: move machines to IBM Cloud VPC

v2v plans and runs moves of vSphere VMs, Classic servers, Hyper-V VMs, OVA files, OpenShift Virtualization VMs and Veeam backups to IBM Cloud VPC servers.

The source, the Terraform module and these pages are at <https://github.com/commsology/vsphere-2-vpc>.

![v2v moves running vSphere VMs and other machines to IBM Cloud VPC servers. Sources are vSphere, Classic, Hyper-V, OVA, OpenShift Virtualization and Veeam. The control server runs v2vd and plans the move. A worker in your VPC copies and converts the disks. The new VPC server or bare metal server starts from them.](images/README.drawio.svg)

[Download the editable diagram](images/README.drawio.svg). Bold labels show what v2v creates and grey labels show your sources.

Key to the diagram:

1. `v2v` plans a move from a source.
2. `v2vd`, the server program on the control server, starts a worker in your VPC.
3. The worker writes the disks and the new server starts from them.

## Terms used in this section

- **v2vd:** the server program that plans and runs moves. It runs on the control server, a virtual server in your VPC.
- **v2v:** the command that talks to `v2vd`.
- **Worker:** the temporary VPC server that reads the disks, writes them to the new volumes and converts the guest.
- **Source:** the place a machine moves from: a vCenter, a Classic account, a Hyper-V host, an OVA file, an OpenShift Virtualization cluster or a Veeam server.

## Reading order

Install and set up:

1. [Install v2vd on a control VSI in VPC with Terraform](install-with-terraform.md)
2. [Install v2vd with no internet access on IBM Cloud VPC](install-without-internet.md)
3. [Set up v2vd to move IBM Cloud Classic servers to VPC](setup-v2vd-for-classic-moves.md)
4. [Add a second vCenter, or another source, to v2vd](several-sources.md)
5. [Look up the environment settings of v2vd and the v2v command](settings.md)
6. [Look up the v2vd HTTP API for moves to IBM Cloud VPC](api-reference.md)

Plan and run moves:

7. [Plan and watch a VM move in the v2vd web interface](web-interface.md)
8. [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md)
9. [Move a machine with several disks using v2v on IBM Cloud](several-disks.md)
10. [Move a Veeam backup to IBM Cloud VPC with v2v](veeam-moves.md)
11. [Move a VM to an IBM Cloud VPC bare metal server with v2v](bare-metal.md)
12. [Understand licences and billing for moved VPC servers](licences-and-billing.md)
13. [Understand how v2v copies a disk to IBM Cloud VPC](how-a-disk-is-copied.md)

Tutorials:

14. [Move a Classic virtual server to IBM Cloud VPC with v2v](tutorial-classic-vsi.md)
15. [Move a Windows Classic server to IBM Cloud VPC with v2v](tutorial-classic-windows-vsi.md)
16. [Move a running Classic Linux server to VPC with v2v](tutorial-classic-linux-warm.md)
17. [Move a Classic bare metal server to VPC with v2v](tutorial-classic-bm.md)

When a move fails, and when you finish:

18. [Find out why a move failed in v2v and what to do next](failed-move.md)
19. [Export move records from v2v for an audit or a removal](export-records.md)
20. [Remove v2vd and its control VSI with Terraform](remove-with-terraform.md)
