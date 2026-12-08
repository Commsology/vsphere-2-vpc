# Understand licences and billing for moved VPC servers

IBM licenses servers made from its stock Windows, RHEL and SLES images. A BYOL image adds no licence charge. The plan's `guest.licence` setting picks one.

![The image a server is ordered with decides the licence charge. ibm: the new server boots from an IBM stock image, and IBM charges the licence. keep: the guest keeps its own licence and the server boots from a custom BYOL image.](images/licences-and-billing.drawio.svg)

[Download the editable diagram](images/licences-and-billing.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

- ibm: the new server boots from an IBM stock image, and IBM charges the licence
- keep: the guest keeps its own licence and the server boots from a custom BYOL image

A moved server is billed by the image its boot volume was made from, not by what the move wrote onto the volume. The rule is the same for a vSphere move and a Veeam move. This page says what each choice does to the bill and to the guest.

## Terms used in this page

- **Stock image:** an operating system image that IBM provides and licenses. A server made from a stock Windows, RHEL or SLES image carries IBM's licence.
- **Custom image:** an image you import into VPC. It can carry a BYOL operating system value.
- **BYOL:** bring your own licence. You import a custom image with a BYOL operating system value for Windows, RHEL or SLES, and you hold the licence with the operating system vendor.
- **KMS:** Key Management Service, the Microsoft activation server that a volume-licensed Windows guest activates against. IBM runs `kms.adn.networklayer.com` for its stock images.
- **MAK:** Multiple Activation Key, a Windows key that activates directly with Microsoft.
- **Paying twice:** paying IBM's licence fee for a guest whose licence you also hold yourself. The plan setting `guest.acceptDoubleCharge` allows it.

## What IBM charges, by choice of image

IBM's page on bringing your own licence says that Red Hat Enterprise Linux, SUSE Linux Enterprise Server and Windows images can be imported as BYOL custom images, that you incur no extra licensing charges for servers made from them, and that acquisition and activation of the licence is between you and the operating system vendor ([Bring your own license](https://cloud.ibm.com/docs/vpc?topic=vpc-byol-vpc-about)).

[Table 1](#licence-fee) shows what each combination of operating system and image costs in licence fees. It gives no prices.

<a id="licence-fee"></a>

| Guest | Stock image | BYOL custom image | Free distribution image |
|---|---|---|---|
| Windows Server | IBM licence fee | No IBM licence fee | Not offered |
| RHEL | IBM licence fee | No IBM licence fee | Allowed with `keep` |
| SLES | IBM licence fee | No IBM licence fee | Allowed with `keep` |

*Table 1. Licence fee by image. Ubuntu, Debian, Rocky and CentOS Stream guests carry no licence and have no choice to make.*

The short-lived server that makes the volumes (step `4-volumes` in [Move a Veeam backup to IBM Cloud VPC with v2v](veeam-moves.md)) is made from the stock image of the guest's family. For Windows it carries a Windows charge for its few minutes.

## What `ibm` does

`ibm` is the default. IBM licenses the moved server and charges for it. The move must use IBM's stock image of the guest's operating system.

- **Windows:** the worker installs a service in the guest that points it at IBM's KMS server, `kms.adn.networklayer.com:1688`, and activates it.
- **RHEL:** VPC registers a RHEL server made from its stock image with IBM's Red Hat capsule server through a first-boot script ([How do I reregister an RHEL virtual server instance?](https://cloud.ibm.com/docs/vpc?topic=vpc-troubleshooting-reregister-RHEL-VSI)). The script removes the old registration and registers the server anew.
- **SLES:** IBM's first-boot step registers the server with IBM's SUSE server.

## What `keep` does

`keep` leaves the guest with its own licence and registration. You are responsible for the licence. The move must use a custom image with the matching BYOL operating system, or, for RHEL and SLES, a free-distribution stock image of the same family.

- **Windows:** the worker removes the licensing component from the guest's Cloudbase-Init plugin list, so IBM's stock image does not overwrite the guest's own KMS server on first boot. That KMS server must be reachable from the target subnet on TCP port 1688. A guest with a MAK needs outbound internet access to Microsoft.
- **RHEL and SLES:** VPC sends no IBM registration script for a BYOL image, and the guest keeps its registration. For Red Hat the subscription must allow cloud use. Red Hat's route for this is its Cloud Access programme, which IBM names on its [RHEL stock images FAQ](https://cloud.ibm.com/docs/vpc?topic=vpc-rhel-stock-images-faq).

## How duplicate licence charges are prevented

The licence is charged twice when `keep` is used with IBM's stock image. The tool refuses this by default. For Windows it refuses at plan time with `licence-keep-double-charge-refused`. For RHEL and SLES the plan states the rule. A vSphere move checks it in step `1-plan-check`, from the guest operating system in the plan, before anything is created. A Veeam move checks it in step `6-copy-convert`: the worker reads the guest's distribution from the presented backup disks, and the move stops before anything is written to the new volumes.

To allow duplicate charges, set `guest.acceptDoubleCharge: true` in the plan file.

The opposite mismatch is also refused. For Windows, `ibm` on a BYOL image is refused at plan time with `licence-ibm-needs-stock-image-not-byol`, because IBM does not license a BYOL image. For RHEL and SLES, `ibm` on an image of another distribution, for example Rocky for a RHEL guest, stops a vSphere move at step `1-plan-check` and a Veeam move at step `6-copy-convert`.

A Veeam plan does not set the licence from the backup. VBR does not say which Linux distribution a backup holds, so a Linux plan takes the newest Ubuntu stock image unless `--stock-image` names another, and the licence rule is checked against the guest once the worker reads it.

## Bare metal servers

A vSphere move to a bare metal server (see [Move a vSphere VM, an OVA file, a Hyper-V VM or an OpenShift Virtualization VM to an IBM Cloud VPC bare metal server](bare-metal.md)) orders the server with an image and writes the guest over it. IBM bills the licence of the image the server was ordered with, not of the guest written onto it.

| Guest | Licence `ibm` | Licence `keep` |
|---|---|---|
| RHEL 8, 9, 10 | Order with IBM's RHEL image of the same major version | Order with the Ubuntu 24.04 image |
| SLES 15, 16 | Order with IBM's SLES image of the same major version | Order with the Ubuntu 24.04 image |
| Ubuntu, Debian, Rocky, CentOS Stream | Ubuntu 24.04 image | Ubuntu 24.04 image |

*Table 2. Image that a bare metal server is ordered with, by guest and licence.*

A `keep` plan for a RHEL or SLES guest is never ordered with that guest's IBM image unless `guest.acceptDoubleCharge` is `true`. Windows Server is not moved to bare metal. A licence `ibm` RHEL move carries a warning that the guest's registration must be checked after the move, because IBM's first-boot registration step is not known to run on bare metal.

## Bringing a Windows Server licence onto shared hosts

Microsoft's licence terms limit where a Windows Server licence you own can run. Whether yours may run on IBM Cloud's shared hosts is a licensing question for you and Microsoft, not one this tool or IBM's page decides. IBM's BYOL page links Microsoft's licensing material for this.

Microsoft's [announcement of its outsourcing licensing changes](https://www.microsoft.com/en-us/licensing/news/new-software-assurance-benefit-to-support-hosting-from-third-party-providers) says licences covered by Software Assurance, or subscriptions, can move to providers other than Microsoft's listed providers, on shared or dedicated tenancy. The page does not say whether IBM is a listed provider. Check your agreement and the page before you choose `keep` for a Windows guest.

## MAC address

A server in a VPC cannot keep the source's MAC address. VPC chooses the MAC address of the new server's network card. Setting the old address inside the guest does not help, because VPC delivers frames only to the card's own address.

Every plan therefore warns with `plan-mac-changes`: "the new server's card gets a MAC address VPC chooses (the source's: `<addresses>`); Linux network settings that name the old address are rewritten, but software licensed to a MAC address must be licensed again". The plan lists the source's addresses in its `vm.nics` list. For a Veeam plan the warning says "not reported by VBR", because VBR does not report the addresses of a backed-up machine.

If the source has more than one network card, the new server gets one. The warning `plan-nics-not-carried` names the card the new server's card replaces and the cards whose settings stay in the guest with no card. You can change which card is replaced by moving `carried: true` to another card in `vm.nics`. The plan check refuses a plan with `plan-nics-carried-not-one` unless exactly one card is marked.

Windows needs no change in the guest. Windows ties its network settings to the adapter, not to the MAC address, and the moved guest's new VirtIO adapter takes the planned address by DHCP. A software licence tied to the old MAC address still needs a new licence from its vendor.

## Next steps

- [Move a Veeam backup to IBM Cloud VPC with v2v](veeam-moves.md) shows where in the eleven steps the licence is set.
