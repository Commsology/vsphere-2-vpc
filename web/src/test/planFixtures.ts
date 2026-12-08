import type { Plan } from '../api';

/** A warm vSphere plan with the network cards the MAC rewrite adds, which the page does not know. */
export const warmPlan: Plan = {
  version: 1,
  vm: {
    vcenter: 'vc.example',
    moref: 'vm-42',
    name: 'app01',
    nics: [
      { key: 4000, label: 'Network adapter 1', mac: '00:50:56:aa:bb:cc', ips: ['10.0.0.10', 'fe80::1'], carried: true },
      { key: 4001, label: 'Network adapter 2', mac: '00:50:56:aa:bb:dd' },
    ],
  },
  guest: { family: 'linux', os: 'ubuntu', firmware: 'bios', toolsRunning: true },
  target: {
    region: 'eu-de',
    zone: 'eu-de-3',
    resourceGroup: 'vsphere-2-vpc-rg',
    vpc: 'v2v-vpc',
    subnet: 'v2v-subnet',
    ip: '10.0.0.10',
    securityGroups: ['v2v-sg'],
    name: 'app01',
    profile: 'bx3d-2x10',
    stockImage: 'ibm-ubuntu-24-04-minimal-amd64-1',
    secureBoot: false,
  },
  worker: { profile: 'bx2-4x16', image: 'v2v-worker-1', bootGB: 50, prebuilt: true, securityGroups: ['v2v-sg'] },
  disks: [
    { key: 2000, name: 'app01.vmdk', sizeBytes: 32212254720, role: 'boot', capacityGB: 30, volumeProfile: 'general-purpose', datastore: 'ds1', datastoreType: 'nfs' },
    { key: 2001, name: 'app01_1.vmdk', sizeBytes: 53687091200, role: 'data', capacityGB: 50, volumeProfile: 'general-purpose', datastore: 'ds1', datastoreType: 'nfs' },
  ],
  mode: 'warm',
  warm: { intervalMinutes: 60, finalPassMinutes: 5, maxCatchUpPasses: 8, stopWaitMinutes: 10 },
};

/** A cold Veeam plan for a Suspicious restore point with a reason. */
export const veeamPlan: Plan = {
  version: 1,
  source: 'veeam',
  vm: { vcenter: '', moref: '', name: 'win01' },
  guest: { family: 'windows', os: 'Windows Server 2022', firmware: 'efi', licence: 'ibm' },
  target: {
    region: 'eu-de',
    zone: 'eu-de-3',
    resourceGroup: 'vsphere-2-vpc-rg',
    vpc: 'v2v-vpc',
    subnet: 'v2v-subnet',
    ip: '10.0.0.50',
    name: 'win01',
    profile: 'bx3d-4x20',
    stockImage: 'ibm-windows-server-2022-full-standard-amd64-42',
    sshKey: 'ops-rsa',
    secureBoot: false,
  },
  worker: { profile: 'bx2-4x16', image: 'v2v-worker-1', bootGB: 50 },
  disks: [{ key: 0, name: 'win01-disk0', sizeBytes: 107374182400, role: 'boot', capacityGB: 100, volumeProfile: 'general-purpose', datastore: '', datastoreType: '' }],
  mode: 'cold',
  backup: {
    machine: 'win01',
    restorePoint: { id: 'rp-new', type: 'Full', malwareStatus: 'Suspicious', scanned: false },
    bootDiskBasis: 'the largest disk',
    ignoredDisks: ['cfg-disk'],
    malware: { reason: 'drill: "known good"' },
  },
};

/** A cold OVA plan as v2vd shows it: the link has lost its query string. */
export const ovaPlan: Plan = {
  version: 1,
  source: 'ova',
  vm: { vcenter: '', moref: '', name: 'web01' },
  guest: { family: 'linux', os: 'ubuntu', firmware: 'bios', licence: 'ibm' },
  target: {
    region: 'eu-de',
    zone: 'eu-de-3',
    resourceGroup: 'vsphere-2-vpc-rg',
    vpc: 'v2v-vpc',
    subnet: 'v2v-subnet',
    ip: '10.0.0.60',
    name: 'web01',
    profile: 'bx2-2x8',
    stockImage: 'ibm-ubuntu-24-04-minimal-amd64-1',
    secureBoot: false,
  },
  worker: { profile: 'bx2-4x16', image: 'v2v-worker-1', bootGB: 50 },
  disks: [{ key: 0, name: 'disk1.vmdk', sizeBytes: 42949672960, role: 'boot', capacityGB: 40, volumeProfile: 'general-purpose', datastore: '', datastoreType: '' }],
  mode: 'cold',
  ova: { url: 'https://s3.eu-de.example/bucket/web01.ova', sha256: 'ab'.repeat(32), totalFileBytes: 3000, largestDiskBytes: 3000 },
};

/** A cold OpenShift Virtualization plan as v2vd shows it. */
export const ocpvPlan: Plan = {
  ...ovaPlan,
  source: 'ocpv',
  vm: { vcenter: '', moref: '', name: 'web01' },
  ova: undefined,
  ocpv: { namespace: 'v2v-b17', vm: 'web01', stopSource: true },
  disks: [{ key: 0, name: 'rootdisk', sizeBytes: 42949672960, role: 'boot', capacityGB: 40, volumeProfile: 'general-purpose', datastore: '', datastoreType: '' }],
};

/** A cold Hyper-V plan as v2vd shows it. */
export const hypervPlan: Plan = {
  ...ovaPlan,
  source: 'hyperv',
  vm: { vcenter: '', moref: '', name: 'web01' },
  ova: undefined,
  hyperv: { vm: 'web01', host: 'hv.example', stopSource: true, allowTurnOff: false },
  disks: [{ key: 0, name: 'web01.vhdx', sizeBytes: 42949672960, role: 'boot', capacityGB: 40, volumeProfile: 'general-purpose', datastore: '', datastoreType: '' }],
};

/** What GET /classic/virtual-servers answers for a Linux server that is read from the rescue system. */
export const classicServer = {
  id: 1001,
  hostname: 'web01.example.test',
  datacenter: 'fra02',
  os: 'Ubuntu 22.04-64 Minimal for VSI',
  cores: 4,
  memoryMB: 8192,
  powerState: 'on',
  disks: 3,
  diskBytes: 127 * 1024 ** 3,
  networkStorage: 0,
  readWay: 'rescue',
  rescueAllowed: true,
  objectStorage: false,
  rootPasswordRecorded: true,
};

/** A cold plan for a Classic virtual server as v2vd shows it. */
export const classicPlan: Plan = {
  ...ovaPlan,
  source: 'classic-vsi',
  vm: { vcenter: '', moref: '', name: 'web01' },
  ova: undefined,
  classic: { id: 1001, hostname: 'web01.example.test', datacenter: 'fra02', powerState: 'on' },
  disks: [{ key: 0, name: 'device-0', sizeBytes: 26843545600, role: 'boot', capacityGB: 26, volumeProfile: 'general-purpose', datastore: '', datastoreType: '' }],
};
