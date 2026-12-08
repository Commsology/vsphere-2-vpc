import { Checkbox, InlineLoading, RadioButton, RadioButtonGroup, Select, SelectItem, TextInput } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type BareMetalProfile, type DriveGroup, type ProposeRequest } from '../../api';
import LoadError from '../../components/LoadError';
import SelectableTable from '../../components/SelectableTable';
import { dropPlan, type StepProps } from './flow';

/** True when the plan on the page, or the choice before there is a plan, is a bare metal server. */
export const isBareMetal = (flow: StepProps['flow']) => (flow.plan ? flow.plan.target.kind === 'bare-metal' : flow.targetKind === 'bare-metal');

const money = (n: number) => n.toFixed(2);
const drives = (g: DriveGroup) => `${g.count} x ${g.sizeGB} GB`;

/** The fields of the propose request that only a bare metal server has. */
export function bareMetalRequest(flow: StepProps['flow']): Partial<ProposeRequest> {
  const c = choicesOf(flow);
  const req: Partial<ProposeRequest> = { targetKind: 'bare-metal', profile: c.profile, nicDriver: c.driver };
  const hours = parseInt(c.hours.trim(), 10);
  if (!Number.isNaN(hours)) req.keepFailedHours = hours;
  const reuse = c.reuse.trim();
  if (reuse) {
    req.reuseServer = reuse;
    if (c.wipe) req.confirmWipe = true;
  }
  return req;
}

/** The profile, driver, keep hours and server to reuse as the plan holds them, or as chosen before there is a plan. */
function choicesOf(flow: StepProps['flow']) {
  const bm = flow.plan?.target.bareMetal;
  return flow.plan
    ? {
        profile: flow.plan.target.profile,
        driver: bm?.nicDriver ?? 'same-kernel',
        hours: bm?.keepFailedHours === undefined ? '' : String(bm.keepFailedHours),
        reuse: bm?.reuseServer ?? '',
        wipe: bm?.confirmWipe ?? false,
      }
    : { profile: flow.bmProfile, driver: flow.nicDriver ?? 'same-kernel', hours: flow.keepHours ?? '', reuse: flow.reuseServer ?? '', wipe: flow.confirmWipe ?? false };
}

/** Every drive of a profile in the order a plan numbers them: 0 is the boot drive, then the secondary drives. */
export function driveList(p: BareMetalProfile | undefined): { drive: number; gb: number; label: string }[] {
  if (!p) return [];
  const out = [{ drive: 0, gb: p.boot.sizeGB, label: `Boot drive (${p.boot.sizeGB} GB)` }];
  for (const g of p.secondary) {
    for (let i = 0; i < g.count; i++) out.push({ drive: out.length, gb: g.sizeGB, label: `Drive ${out.length} (${g.sizeGB} GB)` });
  }
  return out;
}

/** The choice between a virtual server and a bare metal server. v2vd refuses a bare metal plan the source cannot have; the page holds no rule of its own. */
export function TargetChoice({ flow, update }: StepProps) {
  return (
    <RadioButtonGroup
      legendText="Target"
      name="plan-target"
      valueSelected={isBareMetal(flow) ? 'bare-metal' : 'vsi'}
      onChange={(value) => update({ targetKind: value === 'bare-metal' ? 'bare-metal' : 'vsi', ...dropPlan(flow, 'the target') })}
    >
      <RadioButton id="target-vsi" value="vsi" labelText="Virtual server" />
      <RadioButton id="target-bare-metal" value="bare-metal" labelText="Bare metal server" />
    </RadioButtonGroup>
  );
}

/** The region's bare metal profiles with capacity for the subnet's zone, read when the target is bare metal. */
export function useBareMetalProfiles(flow: StepProps['flow']) {
  const [profiles, setProfiles] = useState<BareMetalProfile[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const region = flow.plan?.target.region ?? flow.region;
  const zone = flow.plan?.target.zone ?? flow.zone;
  const on = isBareMetal(flow);
  useEffect(() => {
    if (!on) return;
    let live = true;
    setProfiles(null);
    api.bareMetalProfiles(region, zone).then((p) => live && setProfiles(p), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [on, region, zone, attempt]);
  const retry = () => {
    setError(null);
    setAttempt((a) => a + 1);
  };
  return { profiles, error, retry, region, zone };
}

export type BareMetalProfiles = ReturnType<typeof useBareMetalProfiles>;

/** The profile list of the subnet's zone, the network card driver and the hours to keep a failed server. */
export function BareMetalChoices({ flow, update, list }: StepProps & { list: BareMetalProfiles }) {
  const { profiles, error, retry, region, zone } = list;
  const { profile: chosen, driver, hours, reuse, wipe } = choicesOf(flow);
  // a change made after the plan exists drops it, because the drives of each disk depend on all three; the other two
  // choices are kept from the plan that is dropped
  const change = (patch: Partial<StepProps['flow']>) =>
    update({ bmProfile: chosen, nicDriver: driver as StepProps['flow']['nicDriver'], keepHours: hours, reuseServer: reuse, confirmWipe: wipe, ...patch, ...dropPlan(flow, 'the bare metal settings') });
  return (
    <>
      <p>
        A bare metal server bills by the hour from the order until it is deleted, stopped or not. A warm move bills it for the whole copy period, so its price per day is shown.
      </p>
      {error !== null && <LoadError error={error} onRetry={retry} />}
      {profiles === null && error === null && <InlineLoading description={`Loading the bare metal profiles of ${region}`} />}
      {profiles && (
        <SelectableTable
          title="Bare metal profiles"
          description={zone ? `Profiles of ${region}, with capacity as VPC reports it now for the subnet's zone ${zone}.` : `Profiles of ${region}.`}
          headers={[
            { key: 'name', header: 'Profile' },
            { key: 'cores', header: 'Cores' },
            { key: 'memory', header: 'Memory' },
            { key: 'drives', header: 'Drives' },
            { key: 'capacity', header: `Capacity${zone ? ` in ${zone}` : ''}` },
            { key: 'hour', header: 'USD per hour' },
            { key: 'day', header: 'USD per day' },
          ]}
          rows={profiles.map((p) => ({
            id: p.name,
            searchText: `${p.name} ${p.family ?? ''}`,
            name: p.name,
            cores: p.cores,
            memory: `${p.memoryGB} GB`,
            drives: [drives(p.boot) + ' boot', ...p.secondary.map(drives)].join(', '),
            capacity: (
              <>
                {p.capacityInZone === undefined ? (p.capacityZones.length > 0 ? 'Yes' : 'No') : p.capacityInZone ? 'Yes' : 'No'}
                {p.capacityZones.length > 0 && <span className="v2v-sub">{p.capacityZones.join(', ')}</span>}
              </>
            ),
            hour: p.priceKnown && p.usdPerHour !== undefined ? money(p.usdPerHour) : <span className="v2v-sub">{p.priceWhy ? `price unknown: ${p.priceWhy}` : 'price unknown'}</span>,
            day: p.priceKnown && p.usdPerDay !== undefined ? money(p.usdPerDay) : '',
          }))}
          selectedId={chosen || undefined}
          onSelect={(id) => change({ bmProfile: id })}
          radioLabel={(r) => `Choose profile ${r.name}`}
          searchLabel="Search profiles"
        />
      )}
      <div className="v2v-grid">
        <Select id="nic-driver" labelText="Network card driver" helperText="What v2vd may do when the guest's kernel lacks the driver of the server's network card." value={driver} onChange={(e) => change({ nicDriver: e.target.value as StepProps['flow']['nicDriver'] })}>
          <SelectItem value="same-kernel" text="same-kernel: add the driver for the guest's kernel" />
          <SelectItem value="newer-kernel" text="newer-kernel: install a newer kernel that has it" />
          <SelectItem value="refuse" text="refuse: do not move a guest that lacks the driver" />
        </Select>
        <TextInput
          id="keep-failed-hours"
          type="number"
          labelText="Hours to keep a failed server"
          helperText="A server that fails its restart or confirm step is stopped and kept this many hours for diagnosis, then deleted. 0 deletes it at once; the most is 24. Empty uses 2. It bills until it is deleted."
          value={hours}
          onChange={(e) => change({ keepHours: e.target.value })}
        />
        <TextInput
          id="reuse-server"
          labelText="Existing server to reuse"
          helperText="The name or id of a bare metal server that already exists. The move stops it, reinitializes it with its image and key and writes the guest onto it, instead of ordering one. It must be on the chosen profile, stopped or running, and at the plan's address. v2vd never deletes it. Empty orders a new server."
          value={reuse}
          onChange={(e) => change({ reuseServer: e.target.value })}
        />
        <Checkbox
          id="confirm-wipe"
          labelText="I accept that the move wipes this server"
          helperText="Needed only for a server v2vd did not make: its name does not start with v2v-, or it is in another resource group."
          checked={wipe}
          onChange={(_, { checked }) => change({ confirmWipe: checked })}
        />
      </div>
    </>
  );
}
