// Copied from veeam-vpc-restore@14e0e58 web/src/api.ts; changed: v2vd's calls and JSON for moves, plans, the two sources, the VPC lists and the help table; the plan keeps fields the page does not know; ApiError carries the refusals and the code; the serial console read, its wake and the export of records; no restore or ledger calls.
// Every call the pages make. The pages hold no logic of their own: they show what these return.

/** A refusal, warning or note with its code and the path of its entry in the errors reference. */
export interface HelpMessage {
  code: string;
  message: string;
  help: string;
}

export class ApiError extends Error {
  readonly status: number;
  readonly next: string;
  /** The path of this error's entry in the errors reference; absent when it has no code. */
  readonly help?: string;
  /** The code of the error, which names its help entry. */
  readonly code?: string;
  /** Every reason a plan was refused, when the error is a refused plan (422). */
  readonly refusals?: HelpMessage[];
  constructor(status: number, error: string, next: string, help?: string, code?: string, refusals?: HelpMessage[]) {
    super(error);
    this.status = status;
    this.next = next;
    this.help = help;
    this.code = code;
    this.refusals = refusals;
  }
}

export interface Session {
  user: string;
  email?: string;
  csrf?: string;
  expires?: string;
}

/** One source as `GET /sources` shows it: where a move reads from. It holds no login. */
export interface SourceInfo {
  name: string;
  /** vcenter, vbr, hyperv or ocpv. */
  kind: string;
  address: string;
  /** The certificate rule: how v2vd checks the server's certificate. */
  certificate: string;
  default: boolean;
  /** active, or removing while it finishes its moves. */
  state: string;
  /** The last reachability check; absent when v2vd has none to show. */
  reachable?: boolean;
  checkedAt?: string;
  problem?: string;
}

export interface Settings {
  defaultRegion: string;
  defaultWorkerProfile: string;
  defaultWorkerBootGB: number;
  maxMoves: number;
  maxVeeamMoves: number;
  accessGroup: string;
  /** The host of the vCenter v2vd reads, or empty when none is set. */
  vcenter: string;
  /** The VBR server v2vd reads, or empty when none is set. */
  vbr: string;
  /** The Hyper-V host v2vd reads, or empty when none is set. */
  hyperv: string;
  /** The OpenShift cluster API host v2vd reads, or empty when none is set. */
  ocpv: string;
  /** The host of the Classic API v2vd reads, or empty or missing when no Classic account is set. */
  classic?: string;
  privateEndpoints: boolean;
  /** V2V_DEFAULT_TAGS: what the plan form's Tags field starts with; empty or missing means none. */
  defaultTags?: string[];
  version: string;
}

/** One Classic server as the Classic API describes it, and the way a plan would read its disks. It holds no key and no password. */
export interface ClassicServer {
  id: number;
  /** The full name, with the domain. */
  hostname: string;
  datacenter: string;
  os: string;
  cores: number;
  memoryMB: number;
  /** on, off or other. */
  powerState: string;
  /** The disks a plan would copy, and their total size. */
  disks: number;
  diskBytes: number;
  /** The Classic Block and File Storage volumes the server may reach; they are not moved. */
  networkStorage: number;
  /** image for a Windows virtual server, rescue for any other server. */
  readWay: 'rescue' | 'image';
  /** v2vd's CLASSIC_ALLOW_RESCUE. */
  rescueAllowed: boolean;
  /** The Classic account names an Object Storage instance and a key for it, which the image way needs. */
  objectStorage: boolean;
  rootPasswordRecorded: boolean;
}

/** One VM of the Hyper-V host: what the host reports, not whether it can move. */
export interface HyperVVM {
  name: string;
  /** Hyper-V's state: Running, Off, Saved, Paused and others. */
  state: string;
  generation: number;
}

/** One VM of an OpenShift Virtualization namespace: what the cluster reports, not whether it can move. */
export interface OCPVVM {
  name: string;
  /** KubeVirt's printable status: Running, Stopped, Starting and others. */
  state: string;
  /** "bios" or "efi". */
  firmware: string;
}

export interface VSphereDisk {
  key: number;
  label: string;
  capacityBytes: number;
  datastore: string;
  datastoreType: string;
  /** Why this disk stops a move, or empty. */
  blocker?: string;
}

export interface VSphereNIC {
  label: string;
  network: string;
  mac: string;
  ips: string[];
}

export interface VSphereVM {
  moref: string;
  name: string;
  powerState: string;
  guestOS: string;
  firmware: string;
  numCPU: number;
  memoryMB: number;
  hostName: string;
  toolsRunning: boolean;
  changeTracking: boolean;
  /** How many snapshots the VM has. */
  snapshots: number;
  disks: VSphereDisk[];
  nics: VSphereNIC[];
}

/** A machine VBR holds restore points of. */
export interface BackupVM {
  name: string;
  backupId: string;
  platform: string;
  guestOsFamily: string;
  restorePoints: number;
  latestRestorePointId: string;
  latestRestorePoint: string;
}

export interface RestorePoint {
  id: string;
  name: string;
  type: string;
  platformName: string;
  guestOsFamily: string;
  malwareStatus: string;
  creationTime: string;
  backupId: string;
  allowedOperations: string[];
  originalSize: number;
  scanned: boolean;
}

export interface Zone {
  name: string;
}
export interface Subnet {
  id: string;
  name: string;
  zone: string;
  cidr: string;
  availableIps: number;
  vpc?: string;
  resourceGroup?: string;
}
export interface Profile {
  name: string;
  family: string;
}
/** A group of drives of one size on a bare metal profile. */
export interface DriveGroup {
  count: number;
  sizeGB: number;
  interface?: string;
}
/** A bare metal profile as GET /vpc/bare-metal-profiles lists it: what it has, where it has capacity now, and its price. */
export interface BareMetalProfile {
  name: string;
  family?: string;
  cores: number;
  memoryGB: number;
  boot: DriveGroup;
  secondary: DriveGroup[];
  /** The zones of the region that have capacity for the profile now. */
  capacityZones: string[];
  /** Present when the call named a zone. */
  capacityInZone?: boolean;
  priceKnown: boolean;
  priceWhy?: string;
  usdPerHour?: number;
  usdPerDay?: number;
}
export interface SecurityGroup {
  id: string;
  name: string;
}
export interface SSHKey {
  id: string;
  name: string;
  type: string;
}
export interface Image {
  id: string;
  name: string;
  os: string;
}

/** The fields of moves.ProposeRequest that exist today; every one but `vm` is optional. */
export interface ProposeRequest {
  /** A vSphere VM's id or VBR's machine name; an OVA plan has none. */
  vm?: string;
  /** The source of its kind the VM is read from; left out for the default one. */
  sourceName?: string;
  /** "vsphere" (also when empty), "veeam", "ova", "hyperv", "ocpv", "classic-vsi" or "classic-bm". */
  source?: string;
  /** In a Classic plan, accepts that the Classic Block and File Storage the server is attached to stays in Classic. */
  acceptNetworkStorageLeft?: boolean;
  /** In an OpenShift Virtualization plan, the namespace of the VM. */
  namespace?: string;
  /** In a Hyper-V or OpenShift Virtualization plan, lets v2vd stop the VM if it is running. */
  stopSource?: boolean;
  /** In a Hyper-V plan, lets v2vd turn the VM off when the guest does not shut down; needs stopSource. */
  allowTurnOff?: boolean;
  /** The https link of the OVA file, with its query string; sent once, when the plan is proposed. */
  ova?: string;
  /** The SHA-256 of the OVA file; the worker checks the download against it. */
  sha256?: string;
  subnet?: string;
  ip?: string;
  region?: string;
  name?: string;
  profile?: string;
  stockImage?: string;
  workerImage?: string;
  workerProfile?: string;
  sshKey?: string;
  workerBootGB?: number;
  warm?: boolean;
  tags?: string[];
  restorePoint?: string;
  bootDisk?: string;
  malwareReason?: string;
  licence?: string;
  /** keep (the default) or suspend: what happens to BitLocker on the new server after its first start. Needs a BitLocker key in diskKeys. */
  bitlockerAfterMove?: string;
  /** Where the move reads each encrypted disk's key: a reference such as file:NAME, never a key. */
  diskKeys?: PlanDiskKey[];
  /** Security groups of the subnet's VPC, by name or id; the new server gets them, and the worker unless workerSecurityGroups is set. */
  securityGroups?: string[];
  /** The worker's own security groups, instead of securityGroups. */
  workerSecurityGroups?: string[];
  /** The name of a saved mapping that fills the subnet, volume profiles, resource group and tags the request leaves out. */
  mapping?: string;
  /** Allows licence keep on IBM's stock image of the guest's operating system. */
  acceptDoubleCharge?: boolean;
  /** "bios" or "efi", Veeam only; left out when the firmware is not known. */
  firmware?: string;
  /** "bare-metal" for a bare metal server; left out for a virtual server. */
  targetKind?: string;
  /** Bare metal only: same-kernel (the default), newer-kernel or refuse. */
  nicDriver?: string;
  /** Bare metal only: hours a failed server is kept before v2vd deletes it; left out for the default. */
  keepFailedHours?: number;
  /** Bare metal only: the server drive each disk goes to. */
  bareMetalDrives?: { disk?: string; diskKey?: number; drive: number }[];
  /** Bare metal only: the name or id of an existing server the move reinitializes instead of ordering one. */
  reuseServer?: string;
  /** Bare metal only, with reuseServer: accepts that the move wipes a server this tool did not make. */
  confirmWipe?: boolean;
}

// A plan is shown and edited by the page, but it belongs to v2vd. Every object has an index signature, so a field
// the page does not know type-checks and, because the page sends back the object it was given, survives.
export interface PlanSource {
  vcenter: string;
  moref: string;
  name: string;
  folder?: string;
  [key: string]: unknown;
}

export interface PlanDiskKey {
  device: string;
  from: string;
  kind?: string;
}

export interface PlanGuest {
  family: string;
  os?: string;
  firmware: string;
  licence?: string;
  bitlockerAfterMove?: string;
  diskKeys?: PlanDiskKey[];
  toolsRunning?: boolean;
  acceptDoubleCharge?: boolean;
  bootLayout?: string;
  [key: string]: unknown;
}

export interface PlanTarget {
  region: string;
  zone: string;
  resourceGroup: string;
  vpc: string;
  subnet: string;
  ip?: string;
  securityGroups?: string[];
  name: string;
  profile: string;
  stockImage: string;
  sshKey?: string;
  secureBoot: boolean;
  secureBootConfirmed?: boolean;
  tags?: string[];
  /** "vsi" or "bare-metal"; absent in a virtual server plan. */
  kind?: string;
  bareMetal?: PlanBareMetal;
  [key: string]: unknown;
}

/** The part of a plan that only a bare metal server has. */
export interface PlanBareMetal {
  /** Each source disk and the drive it goes to: 0 is the boot drive, 1 or more the secondary drives in the profile's order. */
  disks?: { /** the source disk's name, which the mapping goes by */ disk?: string; /** the device key a vSphere plan also carries; the only identifier in a plan saved before disk existed */ diskKey?: number; drive: number; driveGB?: number }[];
  nicDriver?: string;
  keepFailedHours?: number;
  /** The name or id of an existing server the move reinitializes instead of ordering one; the tool never deletes it. */
  reuseServer?: string;
  confirmWipe?: boolean;
  [key: string]: unknown;
}

export interface PlanWorker {
  profile: string;
  image: string;
  bootGB: number;
  prebuilt?: boolean;
  securityGroups?: string[];
  volumeBandwidthMbps?: number;
  [key: string]: unknown;
}

export interface PlanDisk {
  key: number;
  name: string;
  sizeBytes: number;
  role: string;
  capacityGB: number;
  volumeProfile: string;
  datastore: string;
  datastoreType: string;
  [key: string]: unknown;
}

export interface PlanWarm {
  intervalMinutes: number;
  finalPassMinutes: number;
  maxCatchUpPasses: number;
  stopWaitMinutes: number;
  [key: string]: unknown;
}

export interface PlanBackup {
  machine: string;
  restorePoint: { id: string; type?: string; malwareStatus?: string; scanned: boolean; [key: string]: unknown };
  bootDiskBasis?: string;
  ignoredDisks?: string[];
  malware?: { reason?: string; [key: string]: unknown };
  [key: string]: unknown;
}

export interface PlanOVA {
  url: string;
  sha256?: string;
  totalFileBytes?: number;
  largestDiskBytes?: number;
  [key: string]: unknown;
}

export interface PlanHyperV {
  vm: string;
  host?: string;
  stopSource?: boolean;
  allowTurnOff?: boolean;
}

export interface PlanOCPV {
  namespace: string;
  vm: string;
  stopSource?: boolean;
}

export interface Plan {
  version: number;
  /** "vsphere", "veeam", "ova", "hyperv" or "ocpv"; absent in a vSphere plan. */
  source?: string;
  /** "agent" in a warm plan of a Classic server, which an agent inside the guest reads; absent otherwise. */
  sourceMode?: string;
  vm: PlanSource;
  guest: PlanGuest;
  target: PlanTarget;
  worker: PlanWorker;
  disks: PlanDisk[];
  mode: string;
  warm?: PlanWarm;
  backup?: PlanBackup;
  /** The OVA file of an OVA plan. v2vd shows its link without the query string. */
  ova?: PlanOVA;
  /** The Hyper-V VM of a Hyper-V plan, and what v2vd may do to stop it. */
  hyperv?: PlanHyperV;
  /** The OpenShift Virtualization VM of an OCPV plan, and whether v2vd may stop it. */
  ocpv?: PlanOCPV;
  /** The Classic server of a Classic plan, as the Classic API described it when the plan was written. */
  classic?: PlanClassic;
  [key: string]: unknown;
}

/** The Classic server a Classic plan moves. */
export interface PlanClassic {
  id: number;
  hostname?: string;
  datacenter?: string;
  powerState?: string;
  acceptNetworkStorageLeft?: boolean;
  /** rescue (or empty) or image. */
  readWay?: string;
  networkStorage?: { kind: string; id: number; name?: string; capacityGB?: number }[];
}

/** A plan v2vd saved when it proposed it. */
export interface SavedPlan {
  id: string;
  created: string;
  createdBy?: string;
  plan: Plan;
  warnings?: HelpMessage[];
}

export interface Step {
  name: string;
  start: string;
  end?: string;
  error?: string;
}

/** One copy pass over one disk. */
export interface Pass {
  /** The number of the warm pass; 0 or absent in a cold move. */
  pass?: number;
  disk: string;
  bytes: number;
  start: string;
  end?: string;
  /** Bytes per second. */
  rate?: number;
}

export interface LedgerEntry {
  type: string;
  name: string;
  id?: string;
  state: string;
  time: string;
  note?: string;
}

export interface WarmState {
  passes: number;
  nextPassAt?: string;
  lastRate?: number;
  stop?: { method: string; started: string; answered?: string };
  /** "", "requested", "catching-up", "abandoned" or "completed". */
  switchover?: string;
  checked?: boolean;
  activity?: string;
  catchUpPasses: number;
  [key: string]: unknown;
}

export interface MoveOutcome {
  status: string;
  failedStep?: string;
  error?: string;
  /** The code of `error`; names its entry in the help table. */
  errorCode?: string;
  targetInstanceId?: string;
  targetIp?: string;
}

/** What a move onto a bare metal server keeps beyond its plan; times are ISO strings, and a zero time means not set. */
export interface BareMetalRecord {
  serverId?: string;
  /** True when the move reinitialized a server that already existed; it ordered none and the tool never deletes it. */
  reused?: boolean;
  profile?: string;
  imageName?: string;
  /** The hourly price (profile and licence line) read when the move started; hourlyKnown is false when the catalog gave none. */
  hourlyUsd?: number;
  hourlyKnown?: boolean;
  ordered?: string;
  promptSeen?: boolean;
  driverLoadSeen?: boolean;
  /** When a server that failed after the source stopped was stopped and kept, and when v2vd deletes it. */
  failedAt?: string;
  deleteAt?: string;
  deleted?: string;
  [key: string]: unknown;
}

/** What a bare metal server has billed as of the answer, and an estimate of its cost; the bill is IBM's. hourlyKnown is false when the catalog gave no price. */
export interface BareMetalBill {
  serverHours: number;
  estimatedUsd: number;
  hourlyUsd: number;
  hourlyKnown: boolean;
}

/** A move's record, as v2vd keeps it. */
export interface MoveRecord {
  id: string;
  startedBy?: string;
  started?: string;
  ended?: string;
  plan: Plan;
  steps: Step[] | null;
  passes?: Pass[];
  ledger: { entries: LedgerEntry[] | null };
  outcome: MoveOutcome;
  warnings?: string[];
  notes?: string[];
  step?: string;
  warm?: WarmState;
  /** The source the move started on; empty for a record made before sources were named. */
  sourceName?: string;
  /** Present for a move onto a bare metal server. */
  bareMetal?: BareMetalRecord;
  [key: string]: unknown;
}

/** How long a switchover would stop the VM, in nanoseconds; `known` is false until a repeat pass has finished. */
export interface Prediction {
  total: number;
  shutdown: number;
  finalPass: number;
  convert: number;
  create: number;
  known: boolean;
}

/** A move as `GET /moves/{id}` shows it. */
export interface MoveView {
  record: MoveRecord;
  /** True when v2vd runs the move now. */
  runHere: boolean;
  /** Why v2vd did not continue a running move it could not resume. */
  attention?: HelpMessage;
  predicted: Prediction;
  /** How long the VM was stopped, in nanoseconds, once the new server has answered. */
  measured?: number;
  /** Present for a bare metal move. */
  bareMetalBill?: BareMetalBill;
}

/** One row of the help table. */
export interface HelpEntry {
  code: string;
  kind: string;
  template: string;
  link: string;
}

export interface StartRequest {
  mode: 'cold' | 'warm';
  /** Exactly one of plan and planId. */
  plan?: Plan;
  planId?: string;
}

/** One entry of a batch as the page sends it: a VM by its id in vCenter, with its wave and mode. */
export interface BatchEntryRequest {
  vm: string;
  wave?: number;
  mode?: 'cold' | 'warm';
  /** The source the VM is read from; sent only when some kind has more than one source. */
  sourceName?: string;
  /** The address of the new server in the target subnet; left out for one the subnet chooses. */
  ip?: string;
  /** Windows with BitLocker: keep (the default, left out) or suspend; sent only with a BitLocker key reference in diskKeys. */
  bitlockerAfterMove?: 'suspend';
  diskKeys?: PlanDiskKey[];
  /** Security groups for the new server and its worker; left out, the mapping's apply. */
  securityGroups?: string[];
  /** The SSH key of the new server; left out, the mapping's applies. */
  sshKey?: string;
}

export interface BatchRequest {
  /** The name of a saved mapping for every entry; left out for none. */
  mapping?: string;
  vms: BatchEntryRequest[];
}

/** An entry that passed the check, with the plan it would run. */
export interface BatchCheckEntry {
  index: number;
  vm: string;
  wave: number;
  mode: string;
  plan: Plan;
  warnings: HelpMessage[];
}

export interface BatchCheck {
  entries: BatchCheckEntry[];
}

export interface BatchEntryView {
  index: number;
  wave: number;
  mode: string;
  vm: string;
  /** The source the entry reads from; empty for a batch made before sources were named. */
  sourceName?: string;
  moveID?: string;
  /** waiting, started, failed or cancelled. */
  state: string;
  reason?: string;
  /** The move's status once it has started. */
  status?: string;
  step?: string;
}

/** A batch as v2vd shows it now. */
export interface BatchView {
  id: string;
  created: string;
  startedBy?: string;
  switchover?: boolean;
  cancelled?: boolean;
  finished: boolean;
  entries: BatchEntryView[];
}

/** A saved mapping of vCenter networks and datastores to VPC subnets and volume profiles. */
export interface Mapping {
  name: string;
  networks?: Record<string, string>;
  datastores?: Record<string, string>;
  resourceGroup?: string;
  tags?: string[];
  /** Security groups of the new server and its worker, for a plan that names none. */
  securityGroups?: string[];
  /** The SSH key of the new server, for a plan that names none. */
  sshKey?: string;
  /** Networks and datastores of one source, by source name. The page does not edit it; it keeps what it loaded. */
  sources?: Record<string, { networks?: Record<string, string>; datastores?: Record<string, string> }>;
}

const base = '/api/v1';
let csrf = '';
const signedOutListeners = new Set<() => void>();

/** Calls fn when v2vd says the session is gone, so the app can show the sign-in page. */
export function onSignedOut(fn: () => void): () => void {
  signedOutListeners.add(fn);
  return () => signedOutListeners.delete(fn);
}

/** Tells every listener that the session is gone, for a page that finds out some way other than a 401 on its own call, such as a stream that closed. */
export function reportSignedOut() {
  signedOutListeners.forEach((f) => f());
}

export function setCsrf(token: string | undefined) {
  csrf = token ?? '';
}

async function failure(res: Response): Promise<ApiError> {
  try {
    const b = (await res.json()) as { error?: string; next?: string; help?: string; code?: string; refusals?: HelpMessage[] };
    if (b.error) return new ApiError(res.status, b.error, b.next ?? 'try again', b.help, b.code, b.refusals);
  } catch {
    // not the API's error shape; fall through
  }
  return new ApiError(res.status, `v2vd answered HTTP ${res.status}.`, "try again; if it persists, tell v2vd's administrator");
}

async function send(method: string, path: string, body?: unknown, isSession = false): Promise<Response> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (method !== 'GET' && csrf) headers['X-CSRF-Token'] = csrf;
  let res: Response;
  try {
    res = await fetch(base + path, {
      method,
      headers,
      credentials: 'same-origin',
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ApiError(0, 'The page could not reach v2vd.', 'check your network connection and that v2vd is running, then try again');
  }
  if (!res.ok) {
    const err = await failure(res);
    if (res.status === 401 && !isSession) signedOutListeners.forEach((f) => f());
    throw err;
  }
  return res;
}

async function json<T>(method: string, path: string, body?: unknown, isSession = false): Promise<T> {
  return (await send(method, path, body, isSession)).json() as Promise<T>;
}

const qs = (o: Record<string, string | undefined>) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== '') p.set(k, v);
  const s = p.toString();
  return s ? '?' + s : '';
};

const id = encodeURIComponent;

export const api = {
  // sign-in. The key is passed straight to the call and kept nowhere.
  signIn: async (apiKey: string) => {
    const s = await json<Session>('POST', '/session', { apiKey }, true);
    setCsrf(s.csrf);
    return s;
  },
  whoAmI: async () => {
    const s = await json<Session>('GET', '/session', undefined, true);
    setCsrf(s.csrf);
    return s;
  },
  signOut: async () => {
    await send('DELETE', '/session', undefined, true);
    setCsrf(undefined);
  },
  health: () => json<{ status: string; version: string }>('GET', '/healthz'),
  settings: () => json<Settings>('GET', '/settings'),
  sources: () => json<SourceInfo[]>('GET', '/sources'),
  hypervVMs: (source?: string) => json<HyperVVM[]>('GET', '/hyperv/vms' + qs({ source })),
  /** Finds one Classic server by its id or host name; `kind` is virtual-servers or bare-metal-servers. */
  classicServer: (kind: 'virtual-servers' | 'bare-metal-servers', ref: string, source?: string) => json<ClassicServer>('GET', `/classic/${kind}` + qs({ ref, source })),
  ocpvVMs: (namespace: string, source?: string) => json<OCPVVM[]>('GET', '/ocpv/vms' + qs({ namespace, source })),
  /** `source` names the vCenter; left out, v2vd reads the default one. */
  vsphereVMs: (folder?: string, source?: string) => json<VSphereVM[]>('GET', '/vsphere/vms' + qs({ folder, source })),
  backupVMs: (source?: string) => json<BackupVM[]>('GET', '/vbr/vms' + qs({ source })),
  restorePoints: (machine: string, source?: string) => json<RestorePoint[]>('GET', `/vbr/vms/${id(machine)}/restore-points` + qs({ source })),
  zones: (region: string) => json<Zone[]>('GET', '/vpc/zones' + qs({ region })),
  subnets: (region: string, vpc?: string) => json<Subnet[]>('GET', '/vpc/subnets' + qs({ region, vpc })),
  profiles: (region: string) => json<Profile[]>('GET', '/vpc/profiles' + qs({ region })),
  /** The region's bare metal profiles with drives, capacity and price; with a zone, each says whether that zone has capacity. */
  bareMetalProfiles: (region: string, zone?: string) => json<BareMetalProfile[]>('GET', '/vpc/bare-metal-profiles' + qs({ region, zone })),
  /** Needs the VPC's name as well as the region. */
  securityGroups: (region: string, vpc: string) => json<SecurityGroup[]>('GET', '/vpc/security-groups' + qs({ region, vpc })),
  keys: (region: string) => json<SSHKey[]>('GET', '/vpc/keys' + qs({ region })),
  images: (region: string) => json<Image[]>('GET', '/vpc/images' + qs({ region })),
  /** Answers 201 with the saved plan. A plan that would be refused is a 422 `ApiError` whose `refusals` lists every reason. */
  proposePlan: (req: ProposeRequest) => json<SavedPlan>('POST', '/plans', req),
  /** The plan goes to v2vd as it is: the page never rebuilds one from its own types. */
  checkPlan: (plan: Plan) => json<{ warnings: HelpMessage[] }>('POST', '/plans/check', plan),
  plans: () => json<SavedPlan[]>('GET', '/plans'),
  plan: (planId: string) => json<SavedPlan>('GET', `/plans/${id(planId)}`),
  startMove: (req: StartRequest) => json<MoveRecord>('POST', '/moves', req),
  moves: () => json<MoveRecord[]>('GET', '/moves'),
  move: (moveId: string) => json<MoveView>('GET', `/moves/${id(moveId)}`),
  switchover: (moveId: string) => json<MoveRecord>('POST', `/moves/${id(moveId)}/switchover`),
  cancel: (moveId: string) => json<MoveRecord>('POST', `/moves/${id(moveId)}/cancel`),
  resume: (moveId: string) => json<MoveRecord>('POST', `/moves/${id(moveId)}/resume`),
  release: (moveId: string) => json<MoveRecord>('POST', `/moves/${id(moveId)}/release`),
  /** Keeps a failed bare metal server for this many more hours from now; v2vd refuses more than 24 hours from its failure. */
  keep: (moveId: string, hours: number) => json<MoveRecord>('POST', `/moves/${id(moveId)}/keep`, { hours }),
  publishWithdrawn: (moveId: string) => json<MoveRecord>('POST', `/moves/${id(moveId)}/publish-withdrawn`),
  log: async (moveId: string) => (await send('GET', `/moves/${id(moveId)}/log`)).text(),
  /**
   * The serial console output of the move's new server, or of its worker, listened to from IBM Cloud on each call; it
   * types nothing into the server. copy asks for the copy v2vd saved when the new server failed its confirm step, or a
   * live read; `saved` is true when v2vd answered the saved copy.
   */
  console: async (moveId: string, server: 'target' | 'worker' = 'target', copy?: 'saved' | 'live') => {
    const res = await send('GET', `/moves/${id(moveId)}/console` + qs({ server, copy }));
    return { text: await res.text(), saved: res.headers.get('X-Console-Saved') === 'true' };
  },
  /** Sends a return to the console, so a login prompt prints, then reads it. This types into the server. */
  wakeConsole: async (moveId: string, server: 'target' | 'worker' = 'target') => ({
    text: await (await send('POST', `/moves/${id(moveId)}/console/wake` + qs({ server }))).text(),
    saved: false,
  }),
  /** The records of the named moves as one .tar.gz, named as v2vd names it. */
  exportMoves: async (ids: string[]) => {
    const p = new URLSearchParams();
    ids.forEach((i) => p.append('id', i));
    const res = await send('GET', '/moves/export?' + p.toString());
    const name = /filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') ?? '')?.[1] ?? 'v2v-moves.tar.gz';
    return { filename: name, blob: await res.blob() };
  },
  /** Checks a batch as a whole; nothing starts. A refused batch is a 422 `ApiError` whose `refusals` lists every reason, each naming its entry. */
  checkBatch: (req: BatchRequest) => json<BatchCheck>('POST', '/batches/check', req),
  /** Checks the batch again and starts it; answers 202 with the batch's id. A refused batch starts nothing. */
  startBatch: (req: BatchRequest) => json<{ id: string }>('POST', '/batches', req),
  batches: () => json<BatchView[]>('GET', '/batches'),
  batch: (batchId: string) => json<BatchView>('GET', `/batches/${id(batchId)}`),
  switchoverBatch: (batchId: string) => json<BatchView>('POST', `/batches/${id(batchId)}/switchover`),
  cancelBatch: (batchId: string) => json<BatchView>('POST', `/batches/${id(batchId)}/cancel`),
  /** The saved mappings, sorted by name. */
  mappings: () => json<Mapping[]>('GET', '/mappings'),
  mapping: (name: string) => json<Mapping>('GET', `/mappings/${id(name)}`),
  /** Saves the mapping under its own name, replacing any mapping of that name. An invalid mapping is a 422 `ApiError`. */
  saveMapping: (m: Mapping) => json<Mapping>('PUT', `/mappings/${id(m.name)}`, m),
  deleteMapping: (name: string) => json<{ deleted: string }>('DELETE', `/mappings/${id(name)}`),
  /** One entry of the help table. The call needs no sign-in. */
  help: (code: string) => json<HelpEntry>('GET', `/help/${id(code)}`),
  eventsUrl: (moveId: string) => `${base}/moves/${id(moveId)}/events`,
};
