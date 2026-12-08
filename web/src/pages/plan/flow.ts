// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/flow.ts; changed: the steps and fields of the plan wizard (source, machine, network, plan, review, start), two sources, and the checks v2vd makes; the vCenter folder, an address the subnet chooses, the licence and duplicate charges before the plan exists, the worker's own security groups, and the SSH key sent with the request.
import type { ClassicServer, HelpMessage, Plan, Settings } from '../../api';

export type Source = 'vsphere' | 'veeam' | 'ova' | 'hyperv' | 'ocpv' | 'classic-vsi' | 'classic-bm';
export type Firmware = '' | 'bios' | 'efi' | 'unknown';

/** What v2vd said about the plan as it stands: the reasons it would refuse it, and what a person should know. */
export interface Proposal {
  warnings: HelpMessage[];
  refusals: HelpMessage[];
}

/** Everything the five steps share. Nothing here is a secret, and no field of the plan is kept outside `plan`. */
export interface Flow {
  settings: Settings;
  source: Source;
  /** The source of that kind the VM is read from, when the person chose one; empty means the default. */
  sourceName?: string;
  /** A vSphere VM's id in vCenter, or the name of a machine in VBR. */
  vm?: string;
  vmName?: string;
  /** The first IPv4 address VMware Tools reports for the VM, which "keep the VM's address" sends. */
  vmAddress?: string;
  /** Why a disk of the chosen VM stops a move, or empty. */
  vmBlocker?: string;
  restorePointId?: string;
  restorePointTime?: string;
  /** VBR's malware status of the chosen restore point. */
  restorePointStatus?: string;
  /**
   * The OVA link as typed, with its query string, which is a secret. It lives here only until the plan is proposed, is
   * never kept in the tab storage, and is cleared as soon as v2vd has the plan.
   */
  ovaUrl?: string;
  /** The OVA file's SHA-256 as typed; not a secret. */
  ovaSha256?: string;
  /** Hyper-V: lets v2vd stop the VM if it is running, and turn it off if the guest does not shut down. */
  stopSource?: boolean;
  allowTurnOff?: boolean;
  /** Classic: the id or host name as typed, the server found with it (flow.vm is its id), and the acceptance that attached storage stays in Classic. */
  classicRef?: string;
  classicServer?: ClassicServer;
  acceptNetworkStorageLeft?: boolean;
  /** OpenShift Virtualization: the namespace of the VM; the VM is flow.vm. stopSource is the stop choice. */
  namespace?: string;
  region: string;
  subnetId?: string;
  subnetName?: string;
  /** The name of the subnet's VPC, which the security group list needs. */
  vpc?: string;
  securityGroups: string[];
  /** False when the worker gets its own security groups, workerSecurityGroups, instead of the new server's. */
  workerSameGroups: boolean;
  workerSecurityGroups: string[];
  /** keep: the VM's own address; typed: the one typed; subnet: none, so the subnet chooses. */
  ipMode: 'keep' | 'typed' | 'subnet';
  typedIp: string;
  warm: boolean;
  firmware: Firmware;
  bootDisk: string;
  malwareReason: string;
  /** The vCenter inventory folder the VM list is read from; empty for the whole inventory. */
  folder?: string;
  /** The licence and duplicate-charge choices until a plan exists; then they are edited in the plan. */
  licence: 'ibm' | 'keep';
  acceptDoubleCharge: boolean;
  /** The tags as typed, comma separated: sent with the request, then kept in the plan's target.tags. */
  tags: string;
  /** The name of the saved mapping the proposal uses, empty for none. */
  mapping?: string;
  /** vsi (the default) or bare-metal. */
  targetKind?: 'vsi' | 'bare-metal';
  /** The zone of the chosen subnet, which the bare metal profile list asks capacity for. */
  zone?: string;
  /** Bare metal: the profile chosen from the list, the network card driver and the hours to keep a failed server as typed. */
  bmProfile?: string;
  nicDriver?: 'same-kernel' | 'newer-kernel' | 'refuse';
  keepHours?: string;
  /** Bare metal: the existing server to reuse as typed, and the wipe confirmation. */
  reuseServer?: string;
  confirmWipe?: boolean;
  /** The SSH key's name, empty for none: sent with the request, then kept in the plan's target.sshKey. */
  sshKey: string;
  proposal?: Proposal;
  /**
   * The notes v2vd gathered from the Classic server when it proposed the plan. A check of the plan alone cannot work them
   * out again, so they are kept and shown with what the check answers.
   */
  savedNotes?: HelpMessage[];
  /** The plan as edited. This is what Review shows and Start sends; it is the object v2vd returned, changed field by field. */
  plan?: Plan;
  /** The id and text of the plan as v2vd saved it, so Start can send the id while the plan is unchanged. */
  savedId?: string;
  savedJson?: string;
  /** True from an edit v2vd checks until its answer arrives. */
  stale: boolean;
  /** Why the plan was dropped, until a new one is proposed. */
  dropped?: string;
}

export interface StepProps {
  flow: Flow;
  update: (patch: Partial<Flow>) => void;
}

export function newFlow(settings: Settings, source?: Source): Flow {
  return {
    settings,
    source: source ?? (settings.vcenter ? 'vsphere' : settings.vbr ? 'veeam' : settings.hyperv ? 'hyperv' : settings.ocpv ? 'ocpv' : 'ova'),
    region: settings.defaultRegion,
    securityGroups: [],
    workerSameGroups: true,
    workerSecurityGroups: [],
    ipMode: 'keep',
    typedIp: '',
    warm: false,
    firmware: '',
    bootDisk: '',
    malwareReason: '',
    licence: 'ibm',
    acceptDoubleCharge: false,
    // v2vd's default tags, so a move started from the page carries them unless the person changes them
    tags: (settings.defaultTags ?? []).join(', '),
    sshKey: '',
    mapping: '',
    stale: false,
    // every optional field is named, so a flow that replaces another leaves nothing of it behind
    vm: undefined,
    vmName: undefined,
    vmAddress: undefined,
    vmBlocker: undefined,
    restorePointId: undefined,
    restorePointTime: undefined,
    restorePointStatus: undefined,
    ovaUrl: undefined,
    ovaSha256: undefined,
    stopSource: undefined,
    allowTurnOff: undefined,
    namespace: undefined,
    classicRef: undefined,
    classicServer: undefined,
    acceptNetworkStorageLeft: undefined,
    subnetId: undefined,
    subnetName: undefined,
    vpc: undefined,
    zone: undefined,
    folder: undefined,
    ...dropped(),
  };
}

/** The sources v2vd is set up for. */
export function sourcesOf(s: Settings): Source[] {
  const out: Source[] = [];
  if (s.vcenter) out.push('vsphere');
  if (s.vbr) out.push('veeam');
  if (s.hyperv) out.push('hyperv');
  if (s.ocpv) out.push('ocpv');
  if (s.classic) out.push('classic-vsi', 'classic-bm');
  // an OVA file needs nothing set up: the worker fetches it from the link
  out.push('ova');
  return out;
}

/** The source's name as the page says it. */
export const sourceName: Record<Source, string> = { vsphere: 'vSphere', veeam: 'Veeam', ova: 'OVA file', hyperv: 'Hyper-V VM', ocpv: 'OpenShift Virtualization VM', 'classic-vsi': 'Classic virtual server', 'classic-bm': 'Classic bare metal server' };

/** The source of a plan: a plan with no source is a vSphere plan. */
export const sourceOfPlan = (plan: { source?: string }): Source =>
  plan.source === 'veeam' || plan.source === 'ova' || plan.source === 'hyperv' || plan.source === 'ocpv' || plan.source === 'classic-vsi' || plan.source === 'classic-bm' ? plan.source : 'vsphere';

/** The sources whose address is always typed: the page has no address to keep, and the subnet does not choose one. */
export const typedAddressOnly = (s: Source) => s === 'ova' || s === 'hyperv' || s === 'ocpv';

const sha256Pattern = /^[0-9a-fA-F]{64}$/;

/** The first address of a VM that a server can carry: IPv4, and not a link-local one. VMware Tools also reports IPv6 and 169.254 addresses. */
export function firstIPv4(ips: string[]): string | undefined {
  return ips.find((ip) => /^\d{1,3}(\.\d{1,3}){3}$/.test(ip) && !ip.startsWith('169.254.'));
}

/** What the plan no longer matches once a choice before it changes. */
export function dropPlan(flow: Flow, why: string): Partial<Flow> {
  return dropped(flow.plan ? `You changed ${why}, so the plan no longer applies. Propose the plan again to continue.` : undefined);
}

function dropped(why?: string): Partial<Flow> {
  return { plan: undefined, proposal: undefined, savedId: undefined, savedJson: undefined, stale: false, dropped: why };
}

/** The address the plan asks for: the VM's own, or the one typed. Empty when none is set or the subnet chooses. */
export function addressOf(flow: Flow): string {
  if (flow.ipMode === 'subnet') return '';
  if (flow.source === 'vsphere' && flow.vmAddress && flow.ipMode === 'keep') return flow.vmAddress;
  return flow.typedIp.trim();
}

/** The tags in a comma-separated text, without blanks. */
export const tagsOf = (text: string) => text.split(',').map((t) => t.trim()).filter(Boolean);

/** True when the malware status of a restore point needs a reason before v2vd moves it. */
export const needsReason = (status: string | undefined) => status === 'Suspicious' || status === 'Infected';

/** Each reason a plan would be refused, from the 422 answer. */
export function refusalsOfError(err: { refusals?: HelpMessage[]; code?: string; message: string; help?: string }): HelpMessage[] {
  if (err.refusals && err.refusals.length > 0) return err.refusals;
  return [{ code: err.code ?? '', message: err.message, help: err.help ?? '' }];
}

/** Why Next is disabled on a step, in the words shown beside the button; null when it can go on. */
export function whyBlocked(flow: Flow | null, step: number): string | null {
  if (!flow) return "Loading v2vd's settings.";
  if (step >= 4) return null;
  if (step >= 2) {
    if (!flow.plan) return step === 2 ? 'Propose a plan to continue.' : 'Go back and propose a plan.';
    const refusals = flow.proposal?.refusals ?? [];
    if (refusals.length > 0) {
      return `v2vd would refuse this plan, for the ${refusals.length === 1 ? 'reason' : 'reasons'} shown above. Change what ${refusals.length === 1 ? 'it names' : 'they name'} to continue.`;
    }
    if (flow.stale) return 'Checking the plan with v2vd.';
    return null;
  }
  // a plan exists only if the choices of the first two steps were complete, so they are not asked for again
  if (flow.plan) return null;
  if (step === 0) {
    if (flow.source === 'vsphere') {
      if (!flow.vm) return 'Choose a VM to continue.';
      if (flow.vmBlocker) return `${flow.vmName} has a disk the move cannot copy: ${flow.vmBlocker}. Choose another VM.`;
      return null;
    }
    if (flow.source === 'classic-vsi' || flow.source === 'classic-bm') {
      if (!flow.vm || !flow.classicServer) return 'Find a Classic server to continue: type its id or host name and choose Find server.';
      if (flow.classicServer.networkStorage > 0 && !flow.acceptNetworkStorageLeft) return `${flow.vmName} is attached to Classic storage. Accept that the storage stays in Classic to continue.`;
      return null;
    }
    if (flow.source === 'hyperv') return flow.vm ? null : 'Choose a VM to continue.';
    if (flow.source === 'ocpv') return flow.vm ? null : flow.namespace ? 'Choose a VM to continue.' : 'Type a namespace, list its VMs and choose one to continue.';
    if (flow.source === 'ova') {
      const link = (flow.ovaUrl ?? '').trim();
      if (!link) return 'Type the OVA link to continue.';
      if (!/^https:\/\//i.test(link)) return 'The OVA link must start with https://.';
      const sum = (flow.ovaSha256 ?? '').trim();
      if (sum && !sha256Pattern.test(sum)) return 'The SHA-256 is 64 hexadecimal characters. Correct it or leave it empty.';
      return null;
    }
    if (!flow.vm) return 'Choose a machine to continue.';
    if (!flow.restorePointId) return 'Choose a restore point to continue.';
    return null;
  }
  if (!flow.region.trim()) return 'Type a region to continue.';
  if (!flow.subnetId) return 'Choose a subnet to continue.';
  // an OVA has no address of its own and the Hyper-V and OpenShift lists show none, so the address is typed
  if (typedAddressOnly(flow.source) && !addressOf(flow)) return 'Type the address the new server will use to continue.';
  if (!addressOf(flow) && flow.ipMode !== 'subnet') return 'Type the address the new server will use, or let the subnet choose one, to continue.';
  return null;
}
