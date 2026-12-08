# Install v2vd with no internet access on IBM Cloud VPC

Build the worker image and one bundle where the internet is reachable, copy it to a control VSI with no public gateway, install `v2vd` and make a first plan.

![The control server installs from one bundle with no internet access. Build the bundle and the worker image from a subnet that has internet access. Copy the bundle to the control server and install v2vd from it. An endpoint gateway lets the control server reach the tagging service with no public gateway.](images/install-without-internet.drawio.svg)

[Download the editable diagram](images/install-without-internet.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. Build the bundle and the worker image from a subnet that has internet access
2. Copy the bundle to the control server and install v2vd from it
3. An endpoint gateway lets the control server reach the tagging service with no public gateway

A control VSI in a subnet with no public gateway cannot download anything. The bundle holds every file the install needs, and the prebuilt worker image holds every package a worker needs, so a worker needs no internet access either. `v2vd` reaches IBM Cloud only through private addresses.

## Terms used in this page

- **Control VSI:** the virtual server that runs `v2vd`, the server of v2v.
- **Public gateway:** the VPC resource that gives a subnet's servers access to the internet. A subnet with no public gateway has no internet access.
- **Bundle:** one archive, `v2v-bundle-<version>.tar.gz`, that holds `v2vd`, `v2v`, `install.sh`, `check-tagging.sh`, `v2vd.service`, the worker image build script and its build file, and `SHA256SUMS`.
- **Prebuilt worker image:** a VPC image that already holds every package a worker installs when it starts, and the virtio-win ISO. `V2V_WORKER_IMAGE` names it.
- **Worker:** the short-lived server that copies a machine's disks during one move.

## Before you begin

- A laptop with `ibmcloud` installed and logged in, the `vpc-infrastructure` plugin, and a clone of this repository with Go installed.
- A VPC with two subnets in one zone: a control subnet with no public gateway, and a build subnet with a public gateway (or a package mirror that the build subnet reaches).
- A control VSI in the control subnet, running Ubuntu 24.04, with an SSH key you hold.
- A private route from your laptop to the control subnet: Transit Gateway, VPN or Direct Link.
- The settings of `v2vd` from [Settings](settings.md): the IBM Cloud API key, the access group id, and the vCenter or VBR login.

## Step 1: Check that the control subnet has no public gateway

```sh
ibmcloud is subnet <control subnet> --output json | python3 -c 'import json,sys; s=json.load(sys.stdin); print(s["name"], s["zone"]["name"], "public gateway:", s.get("public_gateway"))'
```

The output ends with `public gateway: None`. If it names a gateway, the subnet has internet access, and this page still works but proves nothing about an install with none.

## Step 2: Give the VPC an endpoint gateway for tagging

`v2vd` tags what a move makes through the private Global Tagging name, `tags.private.global-search-tagging.cloud.ibm.com`. That name resolves in a VPC only when the VPC has a virtual private endpoint gateway for Global Tagging. Without one, every move leaves its resources untagged and warns. A VPC holds one gateway for each target: if `ibmcloud is endpoint-gateways` already lists one for this target, skip to Step 3 and make sure its security group admits TCP 443 from the control VSI.

On the laptop, create a security group for the gateway that admits TCP 443 from the control VSI's security group, then the gateway, with an address in the control subnet:

```sh
ibmcloud is security-group-create v2v-vpe-sg <vpc> --resource-group-name <resource group>
ibmcloud is security-group-rule-add v2v-vpe-sg inbound tcp --vpc <vpc> --port-min 443 --port-max 443 --remote <control VSI security group>
ibmcloud is endpoint-gateway-create --vpc <vpc> --name v2v-tagging-vpe \
  --target crn:v1:bluemix:public:ghost-tags:global:::endpoint:tags.private.global-search-tagging.cloud.ibm.com \
  --target-type provider_cloud_service --new-reserved-ip '{"subnet": {"name": "<control subnet>"}, "name": "v2v-tagging-vpe-ip"}' \
  --sg v2v-vpe-sg --resource-group-name <resource group>
ibmcloud resource tag-attach --tag-names <tag> --resource-name v2v-tagging-vpe
ibmcloud resource tag-attach --tag-names <tag> --resource-name v2v-vpe-sg
```

The target is the same in every region: `ibmcloud is endpoint-gateway-targets` lists it in eu-de and in us-south . Check that the name resolves and that the tagging API answers through the gateway: the install log shows the result.

If the VPC uses a custom DNS resolver (DNS Services), that resolver answers the gateway's name only when DNS resolution binding is set up for it; check that first if the name does not resolve.

The reserved address and the security group rule cannot carry a tag: record them in the resource ledger. Step 7 checks that the name resolves and answers.

## Step 3: Build the bundle and the worker image

On the laptop, build the bundle:

```sh
make bundle
```

The archive is `bin/v2v-bundle-<version>.tar.gz`. `tar tzf` on it lists eight files. The build refuses a `v2vd` or `v2v` that is not a Linux x86-64 program.

Unpack it on the laptop, then build the worker image from the build subnet. The script runs on the laptop, needs the IBM Cloud API key in `IBMCLOUD_API_KEY`, and takes several minutes. It logs in and targets the region and resource group in a private, temporary CLI home, so your own `ibmcloud` login and target do not change, and it stops if the target is not the region you gave:

```sh
export IBMCLOUD_API_KEY=<your API key>
mkdir bundle && tar xzf bin/v2v-bundle-*.tar.gz -C bundle
bundle/worker-image/build.sh --region eu-de --resource-group <resource group> --zone eu-de-3 \
  --vpc <vpc> --subnet <build subnet> --ssh-key <ssh key> --name-prefix v2v --tag <tag>
```

The script creates the VSI `v2v-worker-build`, waits for the build file to install every package and power the VSI off, makes the image `v2v-worker-image` from its boot volume, and then deletes the VSI. It prints the line to use in Step 5:

```text
V2V_WORKER_IMAGE=v2v-worker-image
```

If the VSI is not stopped in 40 minutes, the script exits and names the VSI. Delete it, then run the script again. Use `--timeout-minutes` for a slower build, `--virtio-win-url` to download the ISO from a mirror inside your network, and `--cryptsetup-url` to download the cryptsetup release (by default `cryptsetup-2.8.9.tar.xz` from cdn.kernel.org) from one. The build checks both downloads against their checksums, so a mirror is safe. The build makes cryptsetup 2.8.9 because Ubuntu 24.04's own cryptsetup cannot open a BitLocker volume whose protection is suspended; a worker started from the stock image, or from a worker image built before this version, refuses such a guest. To rebuild, delete the old image or give a new `--name-prefix` (the script refuses an image name that exists), then set `V2V_WORKER_IMAGE` to the new image.

## Step 4: Copy the bundle to the control VSI

Copy the archive over the private network, then check it on the control VSI:

```sh
scp bin/v2v-bundle-*.tar.gz ubuntu@<control VSI address>:
ssh ubuntu@<control VSI address>
tar xzf v2v-bundle-*.tar.gz
sha256sum -c SHA256SUMS
```

Every line ends with `OK`. If one does not, copy the archive again.

## Step 5: Write the env file

On the control VSI, write `v2vd.env` with the settings from [Settings](settings.md), and add these two:

```text
V2V_PRIVATE_ENDPOINTS=true
V2V_WORKER_IMAGE=v2v-worker-image
```

`V2V_PRIVATE_ENDPOINTS=true` sends IAM and VPC API calls to their private addresses. `V2V_WORKER_IMAGE` makes a plan use the prebuilt image. The file holds the API key and the vCenter password: keep it out of any archive and out of version control.

### The VBR server's certificate

For a Veeam source, `v2vd` checks the VBR server's certificate. A VBR server usually has a self-signed certificate, which the control VSI does not trust, so give `v2vd` that certificate in a file it can read. Get the certificate from the VBR administrator as a PEM file, or read it from the control VSI and compare its fingerprint with the one the VBR administrator reads in the VBR console:

```sh
openssl s_client -connect <VBR address>:9419 -showcerts </dev/null 2>/dev/null | openssl x509 -outform PEM > vbr-ca.pem
openssl x509 -in vbr-ca.pem -noout -fingerprint -sha256
sudo install -m 0644 -o root -g root vbr-ca.pem /etc/v2vd-vbr-ca.pem
```

Then add this line to `v2vd.env`:

```text
VBR_CA_FILE=/etc/v2vd-vbr-ca.pem
```

`v2vd` also checks that the certificate names the host in `VBR_URL`: if `VBR_URL` uses an IP address, the certificate must list that address, or `v2vd` refuses the connection. The file holds only the public certificate, so it may be readable by everyone; `v2vd` runs as its own user and must be able to read it. Do not set `VBR_INSECURE_TLS` as well: `v2vd` refuses to start with both.

## Step 6: Make the vCenter name resolve

Add the vCenter's address and name to `/etc/hosts` on the control VSI, as [Settings](settings.md) describes:

```sh
echo "<vCenter address> <vCenter name>" | sudo tee -a /etc/hosts
```

## Step 7: Install

```sh
sudo ./install.sh v2vd v2vd.env v2v
```

To give `v2vd` more than one source, add `--sources <sources file>` after `install.sh`; the bundle never holds that file, so copy it to the control VSI first. See [several sources](several-sources.md).

The script creates the service user, installs the files and starts `v2vd`. It prints that `v2vd` is installed and running. Before that, with `V2V_PRIVATE_ENDPOINTS=true`, it checks that the private tagging name resolves and answers on TCP 443, and prints `check-tagging: tags.private.global-search-tagging.cloud.ibm.com resolves to <address> and answers on tcp 443`. A line starting `check-tagging: WARNING` names what is missing: the endpoint gateway of Step 2, or a security group rule that admits the control VSI. While the name does not resolve, the check tries for up to two minutes before it warns, so the install pauses that long. The install goes on either way, and moves then leave their resources untagged.

## Step 8: Check it

Check that `v2vd` answers, and that the VSI has no internet:

```sh
curl -sk https://localhost:8443/api/v1/healthz
curl -m 5 https://cloud.ibm.com
```

The first command answers `{"status":"ok","version":"<version>"}`. Any other path, such as `/healthz`, answers the web page's HTML instead. The second fails after 5 seconds, with a timeout. Then make a first plan with `v2v plan`, as the [README](../../README.md) shows. The plan names `v2v-worker-image` without `--worker-image`.

## Addresses that v2vd and the workers reach

Every address is reached over the private network. The security groups and the network access control lists of the subnets must allow each one.

| Who | What | Address and port |
|---|---|---|
| `v2vd` | Private VPC API | `<region>.private.iaas.cloud.ibm.com`, 443 |
| `v2vd` | Private IAM | `private.iam.cloud.ibm.com`, 443 |
| `v2vd` | Private tagging | `tags.private.global-search-tagging.cloud.ibm.com`, 443 |
| `v2vd` and workers | vCenter | the vCenter name, 443 |
| Workers | Every ESXi host | each host, 902 |
| `v2vd` | VBR | the VBR server, 9419 |
| Workers | VBR iSCSI | the VBR server, 3260 to 3300 |
| Workers | The control VSI | the control VSI, 22 |

The three private service names resolve only from inside IBM Cloud, and the tagging name only through the endpoint gateway of Step 2. If one does not resolve from the control VSI, check the VPC's DNS settings and its endpoint gateways before you check anything else.
