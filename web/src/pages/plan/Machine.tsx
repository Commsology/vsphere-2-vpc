// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/Machine.tsx; changed: a switch between a vSphere VM and a Veeam restore point; the vSphere table; the newest restore point is chosen by default; the VM list can be narrowed to a vCenter folder.
import { Button, Checkbox, InlineLoading, InlineNotification, RadioButton, RadioButtonGroup, Select, SelectItem, Tag, TextInput } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type BackupVM, type ClassicServer, type HyperVVM, type OCPVVM, type RestorePoint, type VSphereVM } from '../../api';
import ErrorNotice from '../../components/ErrorNotice';
import LoadError from '../../components/LoadError';
import { HelpedField } from '../../components/FieldHelp';
import { Link } from '../../router';
import SelectableTable from '../../components/SelectableTable';
import { formatTime, gib } from '../../format';
import { useSources } from '../../sources';
import { dropPlan, firstIPv4, newFlow, needsReason, sourcesOf, type Source, type StepProps } from './flow';

const sourceLabel: Record<Source, string> = { vsphere: 'vSphere VM', veeam: 'Veeam restore point', ova: 'OVA file', hyperv: 'Hyper-V VM', ocpv: 'OpenShift Virtualization VM', 'classic-vsi': 'Classic virtual server', 'classic-bm': 'Classic bare metal server' };

function malwareTag(status: string) {
  const kind = status === 'Clean' ? 'green' : needsReason(status) ? 'red' : 'gray';
  return <Tag type={kind}>{status || 'Unknown'}</Tag>;
}

const newest = (points: RestorePoint[]) => [...points].sort((a, b) => b.creationTime.localeCompare(a.creationTime))[0];

function VSphereTable({ flow, update }: StepProps) {
  const [vms, setVms] = useState<VSphereVM[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [typed, setTyped] = useState(flow.folder ?? '');
  const folder = flow.folder?.trim() || undefined;
  useEffect(() => {
    let live = true;
    setVms(null);
    api.vsphereVMs(folder, flow.sourceName).then((v) => live && setVms(v), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [attempt, folder, flow.sourceName]);
  const retry = () => {
    setError(null);
    setAttempt((a) => a + 1);
  };
  return (
    <>
      <form
        className="v2v-buttons"
        onSubmit={(e) => {
          e.preventDefault();
          setError(null);
          if (typed.trim() === (flow.folder ?? '').trim()) setAttempt((a) => a + 1);
          else update({ folder: typed.trim() });
        }}
      >
        <TextInput
          id="vm-folder"
          labelText="vCenter folder"
          helperText="An inventory folder such as /DC1/vm/apps. v2vd lists the VMs in it and its subfolders. Leave it empty to list every VM."
          value={typed}
          onChange={(e) => setTyped(e.target.value)}
        />
        <Button kind="tertiary" size="md" type="submit">
          List VMs
        </Button>
      </form>
      <p>
        To move several VMs together, in waves, <Link href="/batches/new">Start a batch</Link> instead.
      </p>
      {error !== null && <LoadError error={error} onRetry={retry} />}
      {vms === null && error === null && <InlineLoading description="Loading VMs from vCenter" />}
      {vms && (
        <SelectableTable
          title="VMs"
          description="The virtual machines v2vd reads from vCenter. A disk the move cannot copy is shown in red."
          headers={[
            { key: 'name', header: 'VM' },
            { key: 'power', header: 'Power' },
            { key: 'os', header: 'Guest OS' },
            { key: 'disks', header: 'Disks' },
            { key: 'addresses', header: 'Addresses' },
          ]}
          rows={vms.map((v) => {
            const addresses = v.nics.flatMap((n) => n.ips);
            const blockers = v.disks.filter((d) => d.blocker);
            return {
              id: v.moref,
              searchText: `${v.name} ${v.guestOS} ${addresses.join(' ')}`,
              name: v.name,
              power: v.powerState,
              os: v.guestOS,
              disks: (
                <>
                  {v.disks.length} disk{v.disks.length === 1 ? '' : 's'}, {gib(v.disks.reduce((n, d) => n + d.capacityBytes, 0))}
                  {blockers.map((d) => (
                    <span key={d.key} className="v2v-blocker">
                      {d.blocker}
                    </span>
                  ))}
                </>
              ),
              addresses: addresses.join(', ') || 'none reported',
            };
          })}
          selectedId={flow.vm}
          onSelect={(id) => {
            const v = vms.find((x) => x.moref === id)!;
            if (id === flow.vm) return;
            update({
              vm: id,
              vmName: v.name,
              vmAddress: firstIPv4(v.nics.flatMap((n) => n.ips)),
              vmBlocker: v.disks.find((d) => d.blocker)?.blocker,
              ipMode: 'keep',
              ...dropPlan(flow, 'the VM'),
            });
          }}
          radioLabel={(r) => `Choose VM ${r.name}`}
          searchLabel="Search VMs"
        />
      )}
    </>
  );
}

/** The VMs of the Hyper-V host, and the two choices about stopping the chosen VM. A running VM cannot be copied, so stopping it is an outage the person chooses. */
function HyperVTable({ flow, update }: StepProps) {
  const [vms, setVms] = useState<HyperVVM[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let live = true;
    setVms(null);
    api.hypervVMs(flow.sourceName).then((v) => live && setVms(v), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [attempt, flow.sourceName]);
  const chosen = vms?.find((v) => v.name === flow.vm);
  return (
    <>
      <p>
        v2vd reads the VM&apos;s disks from the Hyper-V host&apos;s SMB share, so the VM must be off. A Hyper-V move is always cold.
      </p>
      {error !== null && (
        <LoadError
          error={error}
          onRetry={() => {
            setError(null);
            setAttempt((a) => a + 1);
          }}
        />
      )}
      {vms === null && error === null && <InlineLoading description="Loading VMs from the Hyper-V host" />}
      {vms && (
        <SelectableTable
          title="VMs"
          description="The virtual machines on the Hyper-V host. A plan checks whether a VM can move."
          headers={[
            { key: 'name', header: 'VM' },
            { key: 'state', header: 'State' },
            { key: 'generation', header: 'Generation' },
          ]}
          rows={vms.map((v) => ({ id: v.name, searchText: `${v.name} ${v.state}`, name: v.name, state: v.state, generation: String(v.generation) }))}
          selectedId={flow.vm}
          onSelect={(id) => id !== flow.vm && update({ vm: id, vmName: id, ipMode: 'typed', ...dropPlan(flow, 'the VM') })}
          radioLabel={(r) => `Choose Hyper-V VM ${r.name}`}
          searchLabel="Search VMs"
        />
      )}
      <HelpedField field="stopSource">
        <Checkbox
          id="hyperv-stop-source"
          labelText="Stop the VM if running"
          checked={!!flow.stopSource}
          onChange={(_, { checked }) => update({ stopSource: checked, allowTurnOff: checked ? flow.allowTurnOff : false, ...dropPlan(flow, 'stopping the VM') })}
        />
      </HelpedField>
      <HelpedField field="allowTurnOff">
        <Checkbox
          id="hyperv-allow-turn-off"
          labelText="Turn off if it does not shut down"
          disabled={!flow.stopSource}
          checked={!!flow.stopSource && !!flow.allowTurnOff}
          onChange={(_, { checked }) => update({ allowTurnOff: checked, ...dropPlan(flow, 'turning the VM off') })}
        />
      </HelpedField>
      {chosen?.state === 'Running' && !flow.stopSource && (
        <InlineNotification
          kind="warning"
          lowContrast
          hideCloseButton
          title={`${chosen.name} is running`}
          subtitle="v2vd refuses a running VM. Tick Stop the VM if running to let v2vd shut it down, or shut it down yourself first."
        />
      )}
    </>
  );
}

// A namespace is a DNS-1123 label, as the cluster checks it.
const namespaceName = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/;

/** A namespace of the cluster, typed, then its VMs, and the choice about stopping the chosen VM. A running VM cannot be copied, so stopping it is an outage the person chooses. */
function OCPVTable({ flow, update }: StepProps) {
  const [typed, setTyped] = useState(flow.namespace ?? '');
  const [listed, setListed] = useState(flow.namespace ?? '');
  const [vms, setVms] = useState<OCPVVM[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [invalid, setInvalid] = useState(false);
  useEffect(() => {
    if (!listed) return;
    let live = true;
    setVms(null);
    setError(null);
    api.ocpvVMs(listed, flow.sourceName).then((v) => live && setVms(v), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [listed, attempt, flow.sourceName]);
  const list = () => {
    const ns = typed.trim();
    if (!namespaceName.test(ns)) {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    if (ns !== flow.namespace) update({ namespace: ns, vm: undefined, vmName: undefined, ipMode: 'typed', ...dropPlan(flow, 'the namespace') });
    setListed(ns);
    setAttempt((a) => a + 1);
  };
  const chosen = vms?.find((v) => v.name === flow.vm);
  return (
    <>
      <p>
        v2vd reads the VM from the cluster&apos;s API and copies its disks from an export of the VM, so the VM must be stopped. An OpenShift Virtualization move is always cold.
      </p>
      <TextInput
        id="ocpv-namespace"
        labelText="Namespace"
        helperText="The namespace that holds the VM."
        invalid={invalid}
        invalidText="A namespace name is 1 to 63 lowercase letters, digits or hyphens that starts and ends with a letter or digit."
        value={typed}
        onChange={(e) => setTyped(e.target.value)}
        onKeyDown={(e) => e.key === 'Enter' && list()}
      />
      <Button kind="tertiary" size="md" onClick={list}>
        List VMs
      </Button>
      {error !== null && <LoadError error={error} onRetry={() => setAttempt((a) => a + 1)} />}
      {listed && vms === null && error === null && <InlineLoading description="Loading VMs from the cluster" />}
      {vms && (
        <SelectableTable
          title="VMs"
          description={`The virtual machines in namespace ${listed}. A plan checks whether a VM can move.`}
          headers={[
            { key: 'name', header: 'VM' },
            { key: 'state', header: 'State' },
            { key: 'firmware', header: 'Firmware' },
          ]}
          rows={vms.map((v) => ({ id: v.name, searchText: `${v.name} ${v.state}`, name: v.name, state: v.state, firmware: v.firmware }))}
          selectedId={flow.vm}
          onSelect={(id) => id !== flow.vm && update({ vm: id, vmName: id, ipMode: 'typed', ...dropPlan(flow, 'the VM') })}
          radioLabel={(r) => `Choose OpenShift Virtualization VM ${r.name}`}
          searchLabel="Search VMs"
        />
      )}
      <HelpedField field="stopSourceOCPV">
        <Checkbox
          id="ocpv-stop-source"
          labelText="Stop the VM if running"
          checked={!!flow.stopSource}
          onChange={(_, { checked }) => update({ stopSource: checked, ...dropPlan(flow, 'stopping the VM') })}
        />
      </HelpedField>
      {chosen && chosen.state !== 'Stopped' && !flow.stopSource && (
        <InlineNotification
          kind="warning"
          lowContrast
          hideCloseButton
          title={`${chosen.name} is ${chosen.state.toLowerCase()}`}
          subtitle="v2vd refuses a VM that is not stopped. Tick Stop the VM if running to let v2vd stop it, or stop it yourself first."
        />
      )}
    </>
  );
}

/** What v2vd will do with the found server, and what it needs for that, from what the Classic API reported. */
function ClassicNotices({ server }: { server: ClassicServer }) {
  return (
    <>
      {server.readWay === 'image' ? (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="v2vd reads this server by image"
          subtitle="Classic cannot start a Windows virtual server in its rescue system, so v2vd captures an image of every disk and exports it to Object Storage. The server is offline while the image is captured, and v2vd deletes the exported files and their bucket when the move ends."
        />
      ) : server.rescueAllowed ? (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="v2vd starts the rescue system"
          subtitle="v2vd starts IBM's rescue system on this server to read its disks, using the root password Classic records for it. The server is off for the whole copy, and it keeps billing in Classic."
        />
      ) : (
        <InlineNotification
          kind="warning"
          lowContrast
          hideCloseButton
          title="v2vd may not start the rescue system"
          subtitle="v2vd's CLASSIC_ALLOW_RESCUE is false, so v2vd reads and plans Classic servers but never starts a rescue system. A move of this server cannot run until the administrator sets it to true."
        />
      )}
      {server.readWay === 'image' && !server.objectStorage && (
        <InlineNotification
          kind="warning"
          lowContrast
          hideCloseButton
          title="No Object Storage is set for this Classic account"
          subtitle="Reading by image needs CLASSIC_COS_INSTANCE and CLASSIC_COS_API_KEY in v2vd's environment. v2vd refuses the plan until the administrator sets them."
        />
      )}
      {server.readWay === 'rescue' && !server.rootPasswordRecorded && (
        <InlineNotification
          kind="warning"
          lowContrast
          hideCloseButton
          title="Classic records no root password for this server"
          subtitle="v2vd logs in to the rescue system with the root password Classic records for the server. With no root password recorded, v2vd refuses the plan."
        />
      )}
    </>
  );
}

/** A Classic server is found by its id or host name, and what the Classic API reports about it is shown before a plan is proposed. */
function ClassicFields({ flow, update }: StepProps) {
  const kind = flow.source === 'classic-bm' ? 'bare-metal-servers' : 'virtual-servers';
  const [typed, setTyped] = useState(flow.classicRef ?? '');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const server = flow.classicServer;
  const find = async () => {
    const ref = typed.trim();
    if (!ref || busy) return;
    setBusy(true);
    setError(null);
    try {
      const found = await api.classicServer(kind, ref, flow.sourceName);
      update({
        classicRef: ref,
        classicServer: found,
        vm: String(found.id),
        vmName: found.hostname,
        // a Classic address cannot move to VPC, so the new server never keeps it
        ipMode: 'subnet',
        acceptNetworkStorageLeft: undefined,
        ...dropPlan(flow, 'the server'),
      });
    } catch (e) {
      setError(e);
      update({ classicServer: undefined, vm: undefined, vmName: undefined, acceptNetworkStorageLeft: undefined, ...dropPlan(flow, 'the server') });
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <p>
        v2vd reads the server from the Classic API of the account it has a key for, and copies its disks. A cold move copies them while the server is off; a warm move installs an agent on the running server and copies them while it runs (choose the mode at the plan step). The new server gets a new address, because a Classic address cannot move to VPC.
      </p>
      <TextInput
        id="classic-ref"
        labelText="Classic id or host name"
        helperText="The number Classic names the server by, or its host name with or without the domain."
        value={typed}
        onChange={(e) => setTyped(e.target.value)}
        onKeyDown={(e) => e.key === 'Enter' && void find()}
      />
      <Button kind="tertiary" size="md" onClick={() => void find()} disabled={busy}>
        Find server
      </Button>
      {busy && <InlineLoading description="Asking the Classic API" />}
      {error !== null && <ErrorNotice error={error} />}
      {server && (
        <>
          <dl className="v2v-summary" data-testid="classic-server">
            {(
              [
                ['Server', server.hostname],
                ['Classic id', String(server.id)],
                ['Data centre', server.datacenter],
                ['Operating system', server.os],
                ['Size', `${server.cores} cores, ${gib(server.memoryMB * 1024 * 1024)} memory`],
                ['Power', server.powerState],
                ['Disks to copy', `${server.disks} disk${server.disks === 1 ? '' : 's'}, ${gib(server.diskBytes)}`],
                ['Attached Classic storage', server.networkStorage === 0 ? 'none' : `${server.networkStorage} volume${server.networkStorage === 1 ? '' : 's'}`],
              ] as [string, string][]
            ).map(([k, v]) => (
              <div key={k}>
                <dt>{k}</dt>
                <dd>{v}</dd>
              </div>
            ))}
          </dl>
          <ClassicNotices server={server} />
          {server.networkStorage > 0 && (
            <Checkbox
              id="classic-accept-storage"
              labelText="The attached Classic Block and File Storage stays in Classic and is not moved"
              checked={!!flow.acceptNetworkStorageLeft}
              onChange={(_, { checked }) => update({ acceptNetworkStorageLeft: checked, ...dropPlan(flow, 'the attached storage') })}
            />
          )}
        </>
      )}
    </>
  );
}

/** An OVA file is named by the https link the worker downloads it from. The link may be a pre-signed object storage address, so it is typed here, sent once and never shown again. */
function OVAFields({ flow, update }: StepProps) {
  return (
    <>
      <p>
        v2vd reads the OVA file&apos;s descriptor from the link when it proposes the plan, and the worker downloads the file when the move runs. An OVA move is always cold.
      </p>
      <HelpedField field="ovaLink">
        <TextInput
          id="ova-link"
          labelText="OVA link (HTTPS)"
          placeholder="https://"
          autoComplete="off"
          spellCheck={false}
          value={flow.ovaUrl ?? ''}
          onChange={(e) => update({ ovaUrl: e.target.value, ...dropPlan(flow, 'the OVA link') })}
        />
      </HelpedField>
      <HelpedField field="ovaChecksum">
        <TextInput
          id="ova-sha256"
          labelText="SHA-256 (optional)"
          autoComplete="off"
          spellCheck={false}
          value={flow.ovaSha256 ?? ''}
          onChange={(e) => update({ ovaSha256: e.target.value, ...dropPlan(flow, 'the checksum') })}
        />
      </HelpedField>
    </>
  );
}

/** Says which point is selected and what the person should know about it. */
function Selected({ point }: { point: RestorePoint }) {
  const clean = point.malwareStatus === 'Clean';
  const text = needsReason(point.malwareStatus)
    ? `VBR marks ${point.id} ${point.malwareStatus}. v2vd moves it only with a reason, which you give when you propose the plan.`
    : point.scanned
      ? `${point.id} is the newest restore point. It was scanned and VBR marks it ${point.malwareStatus || 'with no malware status'}.`
      : `${point.id} is the newest restore point. VBR shows it as ${point.malwareStatus || 'with no malware status'}, but it was not scanned, so that only means nothing was found because nothing was checked.`;
  return <InlineNotification kind={clean && point.scanned ? 'info' : 'warning'} lowContrast hideCloseButton title="Selected restore point" subtitle={text} />;
}

function VeeamTables({ flow, update }: StepProps) {
  const [vms, setVms] = useState<BackupVM[] | null>(null);
  const [points, setPoints] = useState<RestorePoint[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const retry = () => {
    setError(null);
    setAttempt((a) => a + 1);
  };
  useEffect(() => {
    let live = true;
    api.backupVMs(flow.sourceName).then((v) => live && setVms(v), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [attempt]);
  useEffect(() => {
    if (!flow.vm) return;
    let live = true;
    setPoints(null);
    api.restorePoints(flow.vm, flow.sourceName).then(
      (p) => {
        if (!live) return;
        setPoints(p);
        if (!p.some((x) => x.id === flow.restorePointId)) {
          const pick = newest(p);
          update({ restorePointId: pick?.id, restorePointTime: pick?.creationTime, restorePointStatus: pick?.malwareStatus, ...dropPlan(flow, 'the restore point') });
        }
      },
      (e) => live && setError(e),
    );
    return () => {
      live = false;
    };
    // flow.restorePointId is read only to keep a choice made earlier; the list is fetched once per machine
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [flow.vm, attempt]);
  const chosen = points?.find((p) => p.id === flow.restorePointId);
  return (
    <>
      {error !== null && <LoadError error={error} onRetry={retry} />}
      {vms === null && error === null && <InlineLoading description="Loading machines from VBR" />}
      {vms && (
        <SelectableTable
          title="Machines"
          description="Machines that have restore points in VBR."
          headers={[
            { key: 'name', header: 'Machine' },
            { key: 'platform', header: 'Platform' },
            { key: 'os', header: 'Guest OS' },
            { key: 'count', header: 'Restore points' },
            { key: 'latest', header: 'Latest' },
          ]}
          rows={vms.map((v) => ({
            id: v.name,
            searchText: `${v.name} ${v.platform} ${v.guestOsFamily}`,
            name: v.name,
            platform: v.platform,
            os: v.guestOsFamily,
            count: v.restorePoints,
            latest: formatTime(v.latestRestorePoint),
          }))}
          selectedId={flow.vm}
          onSelect={(id) =>
            id !== flow.vm &&
            update({ vm: id, vmName: id, restorePointId: undefined, restorePointTime: undefined, restorePointStatus: undefined, ...dropPlan(flow, 'the machine') })
          }
          radioLabel={(r) => `Choose machine ${r.id}`}
          searchLabel="Search machines"
        />
      )}
      {flow.vm && points === null && error === null && <InlineLoading description={`Loading restore points of ${flow.vm}`} />}
      {points && chosen && <Selected point={chosen} />}
      {points && (
        <SelectableTable
          title={`Restore points of ${flow.vm}`}
          description="The scan column says which points VBR scanned: its malware status is Clean, Infected or Suspicious, or an antivirus scan gave a result."
          headers={[
            { key: 'rpid', header: 'Restore point' },
            { key: 'time', header: 'Taken' },
            { key: 'type', header: 'Type' },
            { key: 'malware', header: 'Malware status' },
            { key: 'scan', header: 'Scan' },
          ]}
          rows={points.map((p) => ({
            id: p.id,
            rpid: p.id,
            time: formatTime(p.creationTime),
            type: p.type,
            malware: malwareTag(p.malwareStatus),
            scan: p.scanned ? <Tag type="green">Scanned</Tag> : <Tag type="magenta">Not scanned</Tag>,
          }))}
          selectedId={flow.restorePointId}
          onSelect={(id) => {
            const p = points.find((x) => x.id === id)!;
            update({ restorePointId: id, restorePointTime: p.creationTime, restorePointStatus: p.malwareStatus, ...dropPlan(flow, 'the restore point') });
          }}
          radioLabel={(r) => `Choose restore point ${r.id}`}
        />
      )}
    </>
  );
}

const sourceKind: Partial<Record<Source, string>> = { vsphere: 'vcenter', veeam: 'vbr', hyperv: 'hyperv', ocpv: 'ocpv', 'classic-vsi': 'classic', 'classic-bm': 'classic' };

/** Which of several sources of the plan's kind the VM is read from; shown only when that kind has more than one. */
function SourceChooser({ flow, update }: StepProps) {
  const { sources } = useSources();
  const ofKind = sources.filter((x) => x.kind === sourceKind[flow.source]);
  if (ofKind.length < 2) return null;
  const chosen = flow.sourceName || ofKind.find((x) => x.default)?.name || ofKind[0].name;
  return (
    <Select
      id="plan-source-name"
      labelText="Source name"
      helperText="The VMs listed below are read from this source, and the plan is made for it."
      value={chosen}
      onChange={(e) => {
        if (e.target.value === chosen) return;
        update({ sourceName: e.target.value, vm: undefined, vmName: undefined, vmAddress: undefined, vmBlocker: undefined, classicServer: undefined, acceptNetworkStorageLeft: undefined, restorePointId: undefined, restorePointTime: undefined, restorePointStatus: undefined, ...dropPlan(flow, 'the source') });
      }}
    >
      {ofKind.map((x) => (
        <SelectItem key={x.name} value={x.name} text={x.name} />
      ))}
    </Select>
  );
}

export default function Machine({ flow, update }: StepProps) {
  const offered = sourcesOf(flow.settings);
  return (
    <>
      <RadioButtonGroup
        legendText="Source"
        name="plan-source"
        valueSelected={flow.source}
        onChange={(value) => {
          if (value !== flow.source) update({ ...newFlow(flow.settings, value as Source) });
        }}
      >
        {offered.map((s) => (
          <RadioButton key={s} id={`source-${s}`} value={s} labelText={sourceLabel[s]} />
        ))}
      </RadioButtonGroup>
      <SourceChooser flow={flow} update={update} />
      {flow.source === 'vsphere' && <VSphereTable flow={flow} update={update} />}
      {flow.source === 'veeam' && <VeeamTables flow={flow} update={update} />}
      {flow.source === 'hyperv' && <HyperVTable flow={flow} update={update} />}
      {flow.source === 'ocpv' && <OCPVTable flow={flow} update={update} />}
      {(flow.source === 'classic-vsi' || flow.source === 'classic-bm') && <ClassicFields key={flow.source} flow={flow} update={update} />}
      {flow.source === 'ova' && <OVAFields flow={flow} update={update} />}
    </>
  );
}
