// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/Network.tsx; changed: the region and a subnet table come first, because v2vd proposes the plan from the subnet; the security groups are the request's, and the worker can have its own; the address is the VM's own, typed, or chosen by the subnet; no zone, SSH key or VPC choice.
import { Checkbox, CheckboxGroup, InlineLoading, InlineNotification, RadioButton, RadioButtonGroup, TextInput } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type SecurityGroup, type Subnet } from '../../api';
import { HelpedField } from '../../components/FieldHelp';
import LoadError from '../../components/LoadError';
import SelectableTable from '../../components/SelectableTable';
import { dropPlan, typedAddressOnly, type Flow, type StepProps } from './flow';

const regionName = /^[a-z]{2,}-[a-z0-9]+$/;

function SecurityGroups({ flow, update }: StepProps) {
  const [groups, setGroups] = useState<SecurityGroup[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!flow.vpc) return;
    let live = true;
    setGroups(null);
    api.securityGroups(flow.region, flow.vpc).then((g) => live && setGroups(g), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [flow.region, flow.vpc, attempt]);
  if (!flow.vpc) return null;
  const toggle = (name: string, on: boolean) =>
    update({ securityGroups: on ? [...flow.securityGroups, name] : flow.securityGroups.filter((g) => g !== name), ...dropPlan(flow, 'the security groups') });
  const workerGroups = flow.workerSecurityGroups ?? [];
  const toggleWorker = (name: string, on: boolean) =>
    update({ workerSecurityGroups: on ? [...workerGroups, name] : workerGroups.filter((g) => g !== name), ...dropPlan(flow, "the worker's security groups") });
  const same = flow.workerSameGroups !== false;
  return (
    <>
      {error !== null && (
        <LoadError
          error={error}
          onRetry={() => {
            setError(null);
            setAttempt((a) => a + 1);
          }}
        />
      )}
      {groups === null && error === null && <InlineLoading description={`Loading the security groups of ${flow.vpc}`} />}
      {groups !== null && (
        <>
          <HelpedField field="securityGroup">
            <CheckboxGroup legendText="Security groups" helperText={`Groups of ${flow.vpc} for the new server. If you choose none, the VPC's default security group applies.`}>
              {groups.map((g) => (
                <Checkbox key={g.id} id={`sg-${g.id}`} labelText={g.name} checked={flow.securityGroups.includes(g.name)} onChange={(_, { checked }) => toggle(g.name, checked)} />
              ))}
            </CheckboxGroup>
          </HelpedField>
          <Checkbox
            id="sg-worker-same"
            labelText="The worker uses the same security groups"
            helperText="The worker is the temporary server that copies the disks."
            checked={same}
            onChange={(_, { checked }) => update({ workerSameGroups: checked, ...dropPlan(flow, "the worker's security groups") })}
          />
          {!same && (
            <HelpedField field="workerSecurityGroup">
              <CheckboxGroup
                legendText="Security groups of the worker"
                helperText="They must let v2vd reach the worker on SSH. If you choose none, the worker gets the new server's groups."
              >
                {groups.map((g) => (
                  <Checkbox key={g.id} id={`wsg-${g.id}`} labelText={g.name} checked={workerGroups.includes(g.name)} onChange={(_, { checked }) => toggleWorker(g.name, checked)} />
                ))}
              </CheckboxGroup>
            </HelpedField>
          )}
        </>
      )}
    </>
  );
}

export default function Network({ flow, update }: StepProps) {
  const [subnets, setSubnets] = useState<Subnet[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const regionOk = regionName.test(flow.region);

  // the subnets of the region, listed once the region looks like a region name; typing in the field waits a moment
  useEffect(() => {
    if (!regionOk) return;
    let live = true;
    const timer = setTimeout(
      () => {
        setSubnets(null);
        api.subnets(flow.region).then((s) => live && setSubnets(s), (e) => live && setError(e));
      },
      subnets === null ? 0 : 500,
    );
    return () => {
      live = false;
      clearTimeout(timer);
    };
    // the list is read again for a new region only
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [flow.region, attempt]);

  const vsphere = flow.source === 'vsphere';
  const ovaSource = flow.source === 'ova';
  const hypervSource = flow.source === 'hyperv';
  const ocpvSource = flow.source === 'ocpv';
  const classicSource = flow.source === 'classic-vsi' || flow.source === 'classic-bm';
  const typedOnly = typedAddressOnly(flow.source);
  const canKeep = vsphere && !!flow.vmAddress;
  const mode = flow.ipMode === 'subnet' && !typedOnly ? 'subnet' : canKeep ? flow.ipMode : 'typed';

  return (
    <>
      <TextInput
        id="region"
        labelText="Region"
        value={flow.region}
        invalid={flow.region.trim() !== '' && !regionOk}
        invalidText={`"${flow.region}" is not a region name; write one such as eu-de.`}
        onChange={(e) => update({ region: e.target.value, subnetId: undefined, subnetName: undefined, vpc: undefined, securityGroups: [], workerSecurityGroups: [], ...dropPlan(flow, 'the region') })}
      />
      {error !== null && (
        <LoadError
          error={error}
          onRetry={() => {
            setError(null);
            setAttempt((a) => a + 1);
          }}
        />
      )}
      {regionOk && subnets === null && error === null && <InlineLoading description={`Loading the subnets of ${flow.region}`} />}
      {subnets && (
        <SelectableTable
          title="Subnets"
          description="The new server goes in the subnet you choose, in its VPC and zone."
          headers={[
            { key: 'name', header: 'Subnet' },
            { key: 'vpc', header: 'VPC' },
            { key: 'zone', header: 'Zone' },
            { key: 'cidr', header: 'Range' },
            { key: 'free', header: 'Free addresses' },
          ]}
          rows={subnets.map((s) => ({
            id: s.id,
            searchText: `${s.name} ${s.vpc ?? ''} ${s.zone} ${s.cidr}`,
            name: s.name,
            vpc: s.vpc ?? '',
            zone: s.zone,
            cidr: s.cidr,
            free: s.availableIps,
          }))}
          selectedId={flow.subnetId}
          onSelect={(id) => {
            if (id === flow.subnetId) return;
            const s = subnets.find((x) => x.id === id)!;
            const sameVpc = s.vpc === flow.vpc;
            update({
              subnetId: id,
              subnetName: s.name,
              vpc: s.vpc,
              zone: s.zone,
              securityGroups: sameVpc ? flow.securityGroups : [],
              workerSecurityGroups: sameVpc ? flow.workerSecurityGroups : [],
              ...dropPlan(flow, 'the subnet'),
            });
          }}
          radioLabel={(r) => `Choose subnet ${r.name}`}
          searchLabel="Search subnets"
        />
      )}
      <SecurityGroups flow={flow} update={update} />
      {vsphere && !canKeep && (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="No address to keep"
          subtitle={`VMware Tools reports no IPv4 address for ${flow.vmName ?? 'this VM'}, so type the address the new server will use, or let the subnet choose one.`}
        />
      )}
      {ovaSource && (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="Type the address"
          subtitle="An OVA file has no address of its own, so type the one the new server will use. v2vd checks it against the subnet only."
        />
      )}
      {hypervSource && (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="Type the address"
          subtitle="The list of Hyper-V VMs shows no addresses, so type the one the new server will use. v2vd checks it against the subnet only."
        />
      )}
      {ocpvSource && (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="Type the address"
          subtitle="The list of OpenShift Virtualization VMs shows no addresses, so type the one the new server will use. v2vd checks it against the subnet only."
        />
      )}
      {classicSource && (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="The new server gets a new address"
          subtitle="A Classic address cannot move to VPC, so the new server cannot keep the Classic server's address. Let the subnet choose one, or type an address inside the subnet. Anything that reaches the server by its Classic address must be pointed at the new one."
        />
      )}
      {!vsphere && !typedOnly && !classicSource && (
        <InlineNotification
          kind="warning"
          lowContrast
          hideCloseButton
          title="Type the address or let the subnet choose"
          subtitle="VBR does not report the address of the backed-up machine, so you type the one the new server will use, or let the subnet choose one. v2vd checks a typed address against the subnet only. It cannot tell whether the backed-up machine still answers on that address elsewhere."
        />
      )}
      <RadioButtonGroup
        legendText="Address of the new server"
        name="ip-mode"
        valueSelected={mode}
        onChange={(value) => update({ ipMode: value as Flow['ipMode'], ...dropPlan(flow, 'the address') })}
      >
        {[
          ...(canKeep ? [<RadioButton key="keep" id="ip-keep" value="keep" labelText={`Keep the VM's address (${flow.vmAddress})`} />] : []),
          <RadioButton key="typed" id="ip-typed" value="typed" labelText="Type an address" />,
          ...(typedOnly ? [] : [<RadioButton key="subnet" id="ip-subnet" value="subnet" labelText="Let the subnet choose an address" />]),
        ]}
      </RadioButtonGroup>
      {vsphere && mode === 'subnet' && (
        <InlineNotification
          kind="warning"
          lowContrast
          hideCloseButton
          title="The new server gets a new address"
          subtitle="The subnet gives the new server an address of its own. A guest set up with a static address keeps that address, so it will probably not answer on the new one, and the move then fails its confirm step. Choose this only for a guest that gets its address by DHCP."
        />
      )}
      {mode === 'typed' && (
        <HelpedField field="fixedIP">
          <TextInput
            id="ip"
            labelText="IP address"
            helperText={flow.subnetId ? 'An address inside the subnet. v2vd checks it, and that no reserved IP holds it, when it proposes the plan.' : 'Choose a subnet first.'}
            value={flow.typedIp}
            onChange={(e) => update({ typedIp: e.target.value, ...dropPlan(flow, 'the address') })}
          />
        </HelpedField>
      )}
    </>
  );
}
