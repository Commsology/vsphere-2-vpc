// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/Proposal.tsx; changed: the plan is proposed from the choices of the first two steps and the mode (vSphere) or firmware, boot disk and malware reason (Veeam); the plan is edited in place and every edit is checked; the malware reason is in plan.backup; warm settings; the licence, duplicate charges, the SSH key and the worker's own security groups go in the request; no where-fields.
import { Button, Checkbox, InlineLoading, InlineNotification, RadioButton, RadioButtonGroup, Select, SelectItem, Table, TableBody, TableCell, TableHead, TableHeader, TableRow, TextInput } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, ApiError, type Image, type Mapping, type Plan, type PlanDisk, type PlanWarm, type Profile, type ProposeRequest, type SSHKey } from '../../api';
import ErrorNotice from '../../components/ErrorNotice';
import { HelpedField } from '../../components/FieldHelp';
import { bitlockerSuspendWarning } from '../../fieldHelp';
import LoadError from '../../components/LoadError';
import { gib } from '../../format';
import { addressOf, dropPlan, needsReason, refusalsOfError, tagsOf, type Firmware, type StepProps } from './flow';
import { BareMetalChoices, TargetChoice, bareMetalRequest, driveList, isBareMetal, useBareMetalProfiles } from './BareMetal';
import { classicNotes, onceEach } from './checkPlan';
import { Notices, Refusals } from './Notices';

const storageProfiles = ['general-purpose', 'sdp'];

const isWindowsImage = (i: Image) => /windows/i.test(i.os) || /windows/i.test(i.name);
const whole = (v: string) => {
  const n = parseInt(v, 10);
  return Number.isNaN(n) ? 0 : n;
};

/** The request v2vd proposes a plan from. A vSphere request has no firmware, restore point or boot disk, a Veeam request has no warm, and an OVA request has the link and checksum. */
function requestOf(flow: StepProps['flow']): ProposeRequest {
  const req: ProposeRequest = { vm: flow.source === 'ova' ? undefined : flow.vm, source: flow.source, subnet: flow.subnetId, region: flow.region };
  if (flow.sourceName) req.sourceName = flow.sourceName;
  const ip = addressOf(flow);
  // with no address the subnet chooses one
  if (ip) req.ip = ip;
  if (flow.securityGroups.length > 0) req.securityGroups = flow.securityGroups;
  if (flow.licence === 'keep') req.licence = 'keep';
  if (flow.acceptDoubleCharge) req.acceptDoubleCharge = true;
  if (flow.workerSameGroups === false && flow.workerSecurityGroups.length > 0) req.workerSecurityGroups = flow.workerSecurityGroups;
  const tags = tagsOf(flow.tags ?? '');
  if (tags.length > 0) req.tags = tags;
  if (isBareMetal(flow)) Object.assign(req, bareMetalRequest(flow));
  if (flow.sshKey) req.sshKey = flow.sshKey;
  if (flow.mapping) req.mapping = flow.mapping;
  if (flow.source === 'vsphere') {
    req.warm = flow.warm;
    return req;
  }
  if (flow.source === 'hyperv') {
    if (flow.stopSource) {
      req.stopSource = true;
      if (flow.allowTurnOff) req.allowTurnOff = true;
    }
    return req;
  }
  if (flow.source === 'ocpv') {
    req.namespace = flow.namespace;
    if (flow.stopSource) req.stopSource = true;
    return req;
  }
  if (flow.source === 'classic-vsi' || flow.source === 'classic-bm') {
    if (flow.acceptNetworkStorageLeft) req.acceptNetworkStorageLeft = true;
    // a warm Classic plan is an agent plan: an agent on the running server copies its disks
    if (flow.warm) req.warm = true;
    return req;
  }
  if (flow.source === 'ova') {
    req.ova = (flow.ovaUrl ?? '').trim();
    if ((flow.ovaSha256 ?? '').trim()) req.sha256 = flow.ovaSha256!.trim().toLowerCase();
    if (flow.bootDisk.trim()) req.bootDisk = flow.bootDisk.trim();
    return req;
  }
  req.restorePoint = flow.restorePointId;
  if (flow.firmware === 'bios' || flow.firmware === 'efi') req.firmware = flow.firmware;
  if (flow.bootDisk.trim()) req.bootDisk = flow.bootDisk.trim();
  if (flow.malwareReason.trim()) req.malwareReason = flow.malwareReason.trim();
  return req;
}

export default function Proposal({ flow, update }: StepProps) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [profiles, setProfiles] = useState<Profile[]>([]);
  const [images, setImages] = useState<Image[]>([]);
  const [keys, setKeys] = useState<SSHKey[]>([]);
  const [listError, setListError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [chosenImage, setChosenImage] = useState('');
  const [mappings, setMappings] = useState<Mapping[]>([]);
  const [mappingError, setMappingError] = useState<unknown>(null);
  const plan = flow.plan;
  const veeam = flow.source === 'veeam';
  const ova = flow.source === 'ova';
  // a plan is proposed from a chosen VM or machine, or from an OVA link; a saved plan opened from the Plans page has neither
  const canPropose = ova || !!flow.vm;
  const linkMissing = ova && !(flow.ovaUrl ?? '').trim();
  const status = flow.restorePointStatus;
  const reasonMissing = veeam && needsReason(status) && !flow.malwareReason.trim();
  const bareMetal = isBareMetal(flow);
  const bmList = useBareMetalProfiles(flow);
  const profileMissing = bareMetal && !(plan ? plan.target.profile : flow.bmProfile);

  async function propose(stockImage?: string) {
    setBusy(true);
    setError(null);
    try {
      const sp = await api.proposePlan(stockImage ? { ...requestOf(flow), stockImage } : requestOf(flow));
      // v2vd has the link now, with its query; from here the page holds only the plan, which shows the link without it
      update({ plan: sp.plan, proposal: { warnings: onceEach(sp.warnings ?? []), refusals: [] }, savedNotes: classicNotes(sp.warnings), savedId: sp.id, savedJson: JSON.stringify(sp.plan), stale: false, dropped: undefined, ovaUrl: '' });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  // the key list is needed before the plan exists, so the key can go with the request
  const region = plan?.target.region ?? flow.region;
  useEffect(() => {
    if (!region) return;
    let live = true;
    Promise.all([api.profiles(region), api.images(region), api.keys(region)]).then(
      ([p, i, k]) => {
        if (!live) return;
        setProfiles(p);
        setImages(i);
        setKeys(k);
      },
      (e) => live && setListError(e),
    );
    return () => {
      live = false;
    };
  }, [region, attempt]);

  useEffect(() => {
    let live = true;
    api.mappings().then((m) => live && setMappings(m), (e) => live && setMappingError(e));
    return () => {
      live = false;
    };
  }, []);

  // an edit is checked by v2vd a moment later, so refusals and warnings always belong to the plan on the page
  const edit = (next: Plan) => update({ plan: next, stale: true });
  const setTarget = (patch: Partial<Plan['target']>) => edit({ ...plan!, target: { ...plan!.target, ...patch } });
  // a Veeam backup's disks carry no device key, so a disk is found by its name
  const setDisk = (name: string, patch: Partial<PlanDisk>) => edit({ ...plan!, disks: plan!.disks.map((d) => (d.name === name ? { ...d, ...patch } : d)) });
  const setWarm = (patch: Partial<PlanWarm>) => edit({ ...plan!, warm: { ...plan!.warm!, ...patch } });
  // bare metal: the drives of the chosen profile, and the drive the plan puts each disk on
  const drives = driveList(bmList.profiles?.find((p) => p.name === plan?.target.profile));
  // an entry is for a disk by name; a plan saved with a device key only is read by key
  const isDriveOf = (x: { disk?: string; diskKey?: number }, d: PlanDisk) => (x.disk ? x.disk === d.name : x.diskKey === d.key);
  const driveOf = (d: PlanDisk) => plan?.target.bareMetal?.disks?.find((x) => isDriveOf(x, d))?.drive ?? 0;
  const setDrive = (d: PlanDisk, drive: number) => {
    const gb = drives.find((x) => x.drive === drive)?.gb;
    const disks = (plan!.target.bareMetal?.disks ?? []).map((x) => (isDriveOf(x, d) ? { ...x, drive, ...(gb === undefined ? {} : { driveGB: gb }) } : x));
    setTarget({ bareMetal: { ...plan!.target.bareMetal, disks } });
  };
  const windows = (plan?.guest.family ?? '').toLowerCase() === 'windows';
  const names = (current: string, list: { name: string }[]) => [...new Set([current, ...list.map((x) => x.name)])].filter(Boolean);
  const stockImages = names(plan?.target.stockImage ?? '', images.filter((i) => (windows ? isWindowsImage(i) : !isWindowsImage(i)) || i.name === plan?.target.stockImage));
  // a refusal that the version cannot be read is answered by naming the image; the message names the guest's system
  const versionUnknown = error instanceof ApiError && error.status === 422 && refusalsOfError(error).some((x) => x.code === 'guest-os-version-unknown');
  const unknownWindows = versionUnknown && refusalsOfError(error as ApiError).some((x) => /windows/i.test(x.message));
  const unknownImages = names('', images.filter((i) => (unknownWindows ? isWindowsImage(i) : !isWindowsImage(i))));
  const reason = plan?.backup?.malware?.reason ?? '';
  const planNeedsReason = plan && needsReason(plan.backup?.restorePoint.malwareStatus);
  const licence = plan ? (plan.guest.licence === 'keep' ? 'keep' : 'ibm') : (flow.licence ?? 'ibm');
  const doubleCharge = plan ? !!plan.guest.acceptDoubleCharge : !!flow.acceptDoubleCharge;
  const setGuest = (patch: Partial<Plan['guest']>) => edit({ ...plan!, guest: { ...plan!.guest, ...patch } });
  // BitLocker (issue 314): the recovery key file is a name in v2vd's key folder, never the key, and sits in the plan's disk keys
  const bitlockerKey = plan?.guest.diskKeys?.find((k) => k.kind === 'bitlocker');
  const bitlockerFile = (bitlockerKey?.from ?? '').replace(/^file:/, '');
  const afterMove = plan?.guest.bitlockerAfterMove === 'suspend' ? 'suspend' : 'keep';
  const setBitlockerFile = (name: string) => {
    const others = (plan!.guest.diskKeys ?? []).filter((k) => k.kind !== 'bitlocker');
    const trimmed = name.trim();
    const keys = trimmed ? [...others, { device: 'all', from: `file:${trimmed}`, kind: 'bitlocker' }] : others;
    // with no key file there is nothing to type, so the choice goes too
    setGuest({ diskKeys: keys.length > 0 ? keys : undefined, ...(trimmed ? {} : { bitlockerAfterMove: undefined }) });
  };
  const sshKey = plan ? (plan.target.sshKey ?? '') : flow.sshKey;
  // the request field follows the plan, so Propose again sends the key the plan holds
  const setSSHKey = (name: string) =>
    plan ? update({ sshKey: name, plan: { ...plan, target: { ...plan.target, sshKey: name || undefined } }, stale: true }) : update({ sshKey: name });

  return (
    <>
      {mappingError !== null && <ErrorNotice error={mappingError} />}
      <Select
        id="mapping"
        labelText="Mapping"
        helperText="A saved mapping fills the subnet, volume profiles, resource group and tags you leave out. What you choose on this page wins over it."
        value={flow.mapping ?? ''}
        onChange={(e) => update({ mapping: e.target.value, ...dropPlan(flow, 'the mapping') })}
      >
        <SelectItem value="" text="No mapping" />
        {mappings.map((m) => (
          <SelectItem key={m.name} value={m.name} text={m.name} />
        ))}
      </Select>
      <TargetChoice flow={flow} update={update} />
      {bareMetal && <BareMetalChoices flow={flow} update={update} list={bmList} />}
      {flow.source === 'vsphere' || flow.source === 'classic-vsi' || flow.source === 'classic-bm' ? (
        <RadioButtonGroup
          legendText="Mode"
          name="plan-mode"
          valueSelected={flow.warm ? 'warm' : 'cold'}
          onChange={(value) => update({ warm: value === 'warm', ...dropPlan(flow, 'the mode') })}
        >
          <RadioButton id="mode-cold" value="cold" labelText="Cold" />
          <RadioButton id="mode-warm" value="warm" labelText="Warm" />
        </RadioButtonGroup>
      ) : flow.source === 'hyperv' || flow.source === 'ocpv' ? null : ova ? (
        <TextInput
          id="boot-disk"
          labelText="Boot disk"
          helperText="Optional: a disk name or largest. Leave it empty to let v2vd choose the first disk."
          value={flow.bootDisk}
          onChange={(e) => update({ bootDisk: e.target.value, ...dropPlan(flow, 'the boot disk') })}
        />
      ) : (
        <>
          <Select
            id="firmware"
            labelText="Firmware"
            helperText="What the backed-up machine boots with. VBR does not report it. If you do not know, v2vd chooses a profile that boots either and warns."
            value={flow.firmware || 'unknown'}
            onChange={(e) => update({ firmware: e.target.value as Firmware, ...dropPlan(flow, 'the firmware') })}
          >
            <SelectItem value="unknown" text="Not known" />
            <SelectItem value="bios" text="bios" />
            <SelectItem value="efi" text="efi" />
          </Select>
          <TextInput
            id="boot-disk"
            labelText="Boot disk"
            helperText="Optional: a disk name, largest, or the disk's position in the list of a refusal. Leave it empty to let v2vd choose."
            value={flow.bootDisk}
            onChange={(e) => update({ bootDisk: e.target.value, ...dropPlan(flow, 'the boot disk') })}
          />
          {!plan && needsReason(status) && (
            <TextInput
              id="malware-reason-request"
              labelText="Reason for moving this restore point"
              helperText={`VBR marks this restore point ${status}. v2vd moves it only with a reason, which is recorded.`}
              value={flow.malwareReason}
              onChange={(e) => update({ malwareReason: e.target.value })}
            />
          )}
        </>
      )}
      <div className="v2v-grid">
        <HelpedField field="licence">
          <Select
            id="guest-licence"
            labelText="Licence"
            helperText="ibm: IBM licenses the server and charges for it. keep: the guest keeps its own licence, on a BYOL image."
            value={licence}
            onChange={(e) => (plan ? setGuest({ licence: e.target.value }) : update({ licence: e.target.value as 'ibm' | 'keep' }))}
          >
            <SelectItem value="ibm" text="ibm: IBM's licence" />
            <SelectItem value="keep" text="keep: the guest's own licence" />
          </Select>
        </HelpedField>
        <TextInput
          id="target-tags"
          labelText="Tags"
          helperText="Put on every resource the move makes, comma separated: key:value or a plain label, for example project:vsphere-2-vpc. It starts with v2vd's default tags (V2V_DEFAULT_TAGS)."
          value={flow.tags ?? ''}
          onChange={(e) => {
            const text = e.target.value;
            if (!plan) return update({ tags: text });
            const tags = tagsOf(text);
            // v2vd checks the edited plan, so the tags it holds change with the text
            update({ tags: text, plan: { ...plan, target: { ...plan.target, tags: tags.length > 0 ? tags : undefined } }, stale: true });
          }}
        />
        <Select
          id="ssh-key"
          labelText="SSH key"
          helperText={
            windows
              ? 'VPC needs an rsa key to create a Windows server.'
              : 'Put on the new server, from the keys in the region. Optional for Linux: without a key, the server can be reached only with the accounts the guest already has. A Windows server needs an rsa key.'
          }
          value={sshKey}
          onChange={(e) => setSSHKey(e.target.value)}
        >
          <SelectItem value="" text={windows ? 'Choose an SSH key' : 'No SSH key'} />
          {names(sshKey, keys).map((n) => {
            const k = keys.find((x) => x.name === n);
            return <SelectItem key={n} value={n} text={k ? `${k.name} (${k.type})` : n} />;
          })}
        </Select>
        <HelpedField field="acceptDoubleCharge">
          <Checkbox
            id="guest-double-charge"
            labelText="Allow duplicate licence charges"
            checked={doubleCharge}
            onChange={(_, { checked }) => (plan ? setGuest({ acceptDoubleCharge: checked }) : update({ acceptDoubleCharge: checked }))}
          />
        </HelpedField>
      </div>
      {plan && windows && (
        <>
          <div className="v2v-grid">
            <TextInput
              id="guest-bitlocker-key"
              labelText="BitLocker recovery key file"
              helperText="Only for a guest with BitLocker: the name of a file in v2vd's key folder that holds the 48-digit recovery key, never the key itself. The move types it at the VNC console for the first start."
              value={bitlockerFile}
              onChange={(e) => setBitlockerFile(e.target.value)}
            />
            <HelpedField field="bitlockerAfterMove">
              <Select
                id="guest-bitlocker-after-move"
                labelText="BitLocker after the move"
                helperText="keep: the key is typed at every start after the first. suspend: Windows suspends protection, so later starts need nobody."
                value={afterMove}
                onChange={(e) => setGuest({ bitlockerAfterMove: e.target.value === 'suspend' ? 'suspend' : undefined })}
              >
                <SelectItem value="keep" text="keep: protection stays on" />
                <SelectItem value="suspend" text="suspend: protection suspended after the first start" />
              </Select>
            </HelpedField>
          </div>
          {afterMove === 'suspend' && <InlineNotification kind="warning" lowContrast hideCloseButton title="BitLocker will be suspended on the new server" subtitle={bitlockerSuspendWarning} />}
        </>
      )}
      {/* a saved plan opened from the Plans page has no machine or subnet chosen here, so it cannot be proposed again */}
      {canPropose && (
        <p className="v2v-buttons">
          <Button kind="tertiary" size="md" disabled={busy || reasonMissing || linkMissing || profileMissing} onClick={() => void propose()}>
            {plan ? 'Propose again' : 'Propose plan'}
          </Button>
        </p>
      )}
      {linkMissing && (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="Type the OVA link again"
          subtitle="The page does not keep the link once v2vd has the plan, because its query string can be a signature. Go back to the first step and type it again to propose a new plan."
        />
      )}
      {busy && <InlineLoading description="Asking v2vd for a plan" />}
      {error !== null &&
        (error instanceof ApiError && error.status === 422 ? <Refusals refusals={refusalsOfError(error)} title="v2vd refused this plan" /> : <ErrorNotice error={error} />)}
      {versionUnknown && canPropose && (
        <>
          <HelpedField field="stockImage">
            <Select
              id="proposal-stock-image"
              labelText="Stock image for the proposal"
              helperText="v2vd cannot read the guest's version, so name the IBM stock image of the guest's own operating system and version."
              value={chosenImage}
              onChange={(e) => setChosenImage(e.target.value)}
            >
              <SelectItem value="" text="Choose a stock image" />
              {unknownImages.map((n) => (
                <SelectItem key={n} value={n} text={n} />
              ))}
            </Select>
          </HelpedField>
          <p className="v2v-buttons">
            <Button kind="tertiary" size="md" disabled={busy || !chosenImage} onClick={() => void propose(chosenImage)}>
              Propose with this image
            </Button>
          </p>
        </>
      )}
      {flow.dropped && !plan && <InlineNotification kind="info" lowContrast hideCloseButton title="Plan dropped" subtitle={flow.dropped} />}
      {listError !== null && (
        <LoadError
          error={listError}
          onRetry={() => {
            setListError(null);
            setAttempt((a) => a + 1);
          }}
        />
      )}

      {plan && (
        <>
          <Notices flow={flow} />
          {planNeedsReason && (
            <TextInput
              id="malware-reason"
              labelText="Malware reason"
              helperText={`VBR marks this restore point ${plan.backup?.restorePoint.malwareStatus}. v2vd moves it only with a reason, which is recorded.`}
              value={reason}
              onChange={(e) => {
                const b = plan.backup!;
                update({ malwareReason: e.target.value, plan: { ...plan, backup: { ...b, malware: { ...b.malware, reason: e.target.value } } }, stale: true });
              }}
            />
          )}
          <TextInput id="server-name" labelText="Server name" value={plan.target.name} onChange={(e) => setTarget({ name: e.target.value })} />
          {bareMetal ? (
            <dl className="v2v-summary">
              <div>
                <dt>Profile</dt>
                <dd>{plan.target.profile}</dd>
              </div>
              <div>
                <dt>Image</dt>
                <dd>{plan.target.stockImage}</dd>
              </div>
              {plan.target.bareMetal?.reuseServer && (
                <div>
                  <dt>Reused server</dt>
                  <dd>{plan.target.bareMetal.reuseServer}: the server already exists, billed whether or not this move runs; v2vd never deletes it.</dd>
                </div>
              )}
            </dl>
          ) : (
            <>
              <HelpedField field="profile">
                <Select id="profile" labelText="Server profile" value={plan.target.profile} onChange={(e) => setTarget({ profile: e.target.value })}>
                  {names(plan.target.profile, profiles).map((n) => (
                    <SelectItem key={n} value={n} text={n} />
                  ))}
                </Select>
              </HelpedField>
              <HelpedField field="stockImage">
                <Select id="stock-image" labelText="Stock image" value={plan.target.stockImage} onChange={(e) => setTarget({ stockImage: e.target.value })}>
                  {stockImages.map((n) => (
                    <SelectItem key={n} value={n} text={n} />
                  ))}
                </Select>
              </HelpedField>
            </>
          )}
          <dl className="v2v-summary">
            <div>
              <dt>Worker</dt>
              <dd>
                {plan.worker.profile}, image {plan.worker.image}, {plan.worker.bootGB} GB boot volume
                {plan.worker.securityGroups?.length ? `, security groups ${plan.worker.securityGroups.join(', ')}` : ''}
              </dd>
            </div>
          </dl>
          <Table aria-label="Disks to copy">
            <TableHead>
              <TableRow>
                <TableHeader>Disk</TableHeader>
                <TableHeader>Source size</TableHeader>
                {bareMetal ? (
                  <TableHeader>Drive</TableHeader>
                ) : (
                  <>
                    <TableHeader>Volume size (GB)</TableHeader>
                    <TableHeader>Storage profile</TableHeader>
                  </>
                )}
                {(veeam || ova) && <TableHeader>Boot disk</TableHeader>}
              </TableRow>
            </TableHead>
            <TableBody>
              {plan.disks.map((d) => (
                <TableRow key={d.name}>
                  <TableCell>
                    {d.name}
                    {d.role === 'boot' ? ' (boot)' : ''}
                  </TableCell>
                  <TableCell>{gib(d.sizeBytes)}</TableCell>
                  {bareMetal ? (
                    <TableCell>
                      <Select id={`drive-${d.name}`} hideLabel labelText={`Drive of ${d.name}`} value={String(driveOf(d))} onChange={(e) => setDrive(d, parseInt(e.target.value, 10))}>
                        {drives.map((x) => (
                          <SelectItem key={x.drive} value={String(x.drive)} text={x.label} />
                        ))}
                      </Select>
                    </TableCell>
                  ) : (
                    <>
                    <TableCell>
                      <TextInput
                        id={`size-${d.name}`}
                        type="number"
                        hideLabel
                        labelText={`Volume size of ${d.name}`}
                        value={String(d.capacityGB)}
                        onChange={(e) => setDisk(d.name, { capacityGB: whole(e.target.value) })}
                      />
                    </TableCell>
                    <TableCell>
                      <Select
                        id={`vp-${d.name}`}
                        hideLabel
                        labelText={`Storage profile of ${d.name}`}
                        value={d.volumeProfile}
                        onChange={(e) => setDisk(d.name, { volumeProfile: e.target.value })}
                      >
                        {names(d.volumeProfile, storageProfiles.map((name) => ({ name }))).map((n) => (
                          <SelectItem key={n} value={n} text={n} />
                        ))}
                      </Select>
                    </TableCell>
                    </>
                  )}
                  {(veeam || ova) && (
                    <TableCell>
                      <RadioButton
                        id={`boot-${d.name}`}
                        name="boot-disk"
                        value={d.name}
                        hideLabel
                        labelText={`Boot disk ${d.name}`}
                        checked={d.role === 'boot'}
                        onChange={() => edit({ ...plan, disks: plan.disks.map((x) => ({ ...x, role: x.name === d.name ? 'boot' : 'data' })) })}
                      />
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
          {plan.backup?.ignoredDisks && plan.backup.ignoredDisks.length > 0 && (
            <p>Not copied, because they are under 1 GiB and are helper disks: {plan.backup.ignoredDisks.join(', ')}.</p>
          )}
          {plan.mode === 'warm' && plan.warm && (
            <div className="v2v-grid">
              <TextInput id="warm-interval" type="number" labelText="Copy interval (minutes)" value={String(plan.warm.intervalMinutes)} onChange={(e) => setWarm({ intervalMinutes: whole(e.target.value) })} />
              <TextInput id="warm-final" type="number" labelText="Final pass limit (minutes)" value={String(plan.warm.finalPassMinutes)} onChange={(e) => setWarm({ finalPassMinutes: whole(e.target.value) })} />
              <TextInput id="warm-catchup" type="number" labelText="Catch-up passes" value={String(plan.warm.maxCatchUpPasses)} onChange={(e) => setWarm({ maxCatchUpPasses: whole(e.target.value) })} />
              <TextInput id="warm-stop" type="number" labelText="Stop wait (minutes)" value={String(plan.warm.stopWaitMinutes)} onChange={(e) => setWarm({ stopWaitMinutes: whole(e.target.value) })} />
            </div>
          )}
        </>
      )}
    </>
  );
}
