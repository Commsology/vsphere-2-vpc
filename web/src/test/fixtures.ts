// Copied from veeam-vpc-restore@14e0e58 web/src/test/fixtures.ts; changed: the data of v2vd's moves, plans and settings.
import type { MoveRecord, Plan, SavedPlan, Settings, SourceInfo } from '../api';

export const session = { user: 'IBMid-1', email: 'neil@example.com', csrf: 'c1' };

export const settings: Settings = {
  defaultRegion: 'eu-de',
  defaultWorkerProfile: 'bx2-4x16',
  defaultWorkerBootGB: 50,
  maxMoves: 1,
  maxVeeamMoves: 2,
  accessGroup: 'AccessGroupId-1',
  vcenter: 'vc.example',
  vbr: 'vbr.example',
  hyperv: '',
  ocpv: '',
  privateEndpoints: false,
  version: 'v1.2.3',
};

export const plan: Plan = {
  version: 1,
  vm: { vcenter: 'vc.example', moref: 'vm-42', name: 'app01' },
  guest: { family: 'linux', firmware: 'bios', toolsRunning: true },
  target: {
    region: 'eu-de',
    zone: 'eu-de-3',
    resourceGroup: 'vsphere-2-vpc-rg',
    vpc: 'v2v-vpc',
    subnet: 'v2v-subnet',
    name: 'app01',
    profile: 'bx2-2x8',
    stockImage: 'ibm-ubuntu-24-04-minimal-amd64-1',
    secureBoot: false,
  },
  worker: { profile: 'bx2-4x16', image: 'ibm-ubuntu-24-04-minimal-amd64-2', bootGB: 50 },
  disks: [
    {
      key: 2000,
      name: 'app01.vmdk',
      sizeBytes: 32212254720,
      role: 'boot',
      capacityGB: 30,
      volumeProfile: 'general-purpose',
      datastore: 'ds1',
      datastoreType: 'NFS',
    },
  ],
  mode: 'cold',
};

export const savedPlan: SavedPlan = { id: 'p1a2b3c4', created: '2026-11-26T10:00:00Z', createdBy: 'neil@example.com (IBMid-1)', plan };

export const record: MoveRecord = {
  id: 'm1a2b3c4',
  startedBy: 'neil@example.com (IBMid-1)',
  started: '2026-11-26T10:00:00Z',
  plan,
  steps: [{ name: 'snapshot', start: '2026-11-26T10:00:01Z', end: '2026-11-26T10:00:20Z' }],
  ledger: { entries: [] },
  outcome: { status: 'running' },
};

const src = (name: string, kind: string, address: string, extra: Partial<SourceInfo> = {}): SourceInfo => ({
  name,
  kind,
  address,
  certificate: 'pinned thumbprint',
  default: true,
  state: 'active',
  reachable: true,
  checkedAt: '2026-11-29T10:00:00Z',
  ...extra,
});

/** An install with one source of each kind: the pages look as they did before several sources. */
export const oneOfEach: SourceInfo[] = [
  src('vcenter', 'vcenter', 'vc.example'),
  src('vbr', 'vbr', 'vbr.example'),
  src('hyperv', 'hyperv', 'hv.example'),
  src('ocpv', 'ocpv', 'api.ocp.example'),
];

/** Two vCenters and one VBR server: the pages name the source. */
export const twoVCenters: SourceInfo[] = [
  src('vcenter', 'vcenter', 'vc.example'),
  src('paris-vc', 'vcenter', 'paris.example', { default: false }),
  src('vbr', 'vbr', 'vbr.example'),
];

/** A rendered page as text, with the ids React makes for each render (`_r_1_`, `data-table-1`) taken out, so two renders compare. */
export const markup = (c: HTMLElement): string => c.innerHTML.replace(/_r_[0-9a-z]+_/g, '_r_').replace(/(data-table|select-all|select-row)-\d+/g, '$1-N');
