# Move Classic servers to VPC with v2v: four tutorials

Follow four tutorials that move a Classic server to an IBM Cloud VPC virtual server with v2v: a cold Linux move, a cold Windows move, a warm Linux move and a cold bare metal move.

![Four Classic servers each move to a new VPC server. A stopped Linux server is copied while it is off. A Windows server is exported as an image through Object Storage. A running Linux server is copied while it keeps running. A stopped Linux bare metal server is copied while it is off.](images/tutorials-index.drawio.svg)

[Download the editable diagram](images/tutorials-index.drawio.svg). Bold labels with a number show what each tutorial creates. Each number matches a line of the key.

Key to the diagram:

1. The first tutorial copies the disks of a Linux Classic server that is stopped for the whole copy.
1. The second tutorial exports a Windows Classic server as an image to Object Storage. The worker downloads the image and writes the disks.
1. The third tutorial copies a Linux Classic server while it keeps running, then stops it for a final short copy.
1. The fourth tutorial copies the disk of a Linux Classic bare metal server that is stopped for the whole copy.

## Terms used in this page

- **v2v:** the command that plans and starts a move of a machine to IBM Cloud VPC.
- **v2vd:** the server program that runs moves. It runs on the control server.
- **Control server:** the always-on VPC virtual server that runs `v2vd`.
- **Cold move:** a move that copies the disks of a server that is stopped for the whole copy.
- **Warm move:** a move that copies a server while it runs, then stops it, copies the last changes and starts the new server.

## Before you begin

Each tutorial needs a working `v2vd` with a Classic source. Build it first with [Set up v2vd to move IBM Cloud Classic servers to VPC](setup-v2vd-for-classic-moves.md). To learn what makes a plan fail before you start, read [Check a plan to move a Classic server with v2v on IBM Cloud](classic-moves.md).

## Reading order

1. [Move a Classic virtual server to IBM Cloud VPC with v2v](tutorial-classic-vsi.md). A cold move of a Linux server with three disks that total 52 GiB. The move took 16 minutes 3 seconds.
1. [Move a Windows Classic server to IBM Cloud VPC with v2v](tutorial-classic-windows-vsi.md). A cold move of a Windows Server 2022 server with two disks that total 200 GiB. The move took about 57 minutes.
1. [Move a running Classic Linux server to VPC with v2v](tutorial-classic-linux-warm.md). A warm move of a Linux server with three disks that total 52 GiB. The move took 14 minutes 45 seconds and the Classic server was stopped for 2 minutes 36 seconds.
1. [Move a Classic bare metal server to VPC with v2v](tutorial-classic-bm.md). A cold move of a Linux bare metal server with one 4.0 TB disk that holds 4.3 GB of files. The move took 37 minutes 51 seconds.

## Next steps

To learn which copy method each tutorial uses and why the copy times differ, read [Understand how v2v copies a disk to IBM Cloud VPC](how-a-disk-is-copied.md).

To move other kinds of source, see [v2v: move machines to IBM Cloud VPC](README.md).
