import { Checkbox, CheckboxGroup, InlineLoading, Select, SelectItem } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type SecurityGroup, type SSHKey } from '../api';
import LoadError from './LoadError';

interface Props {
  /** Prefix of the field ids, so two sets on a page do not clash. */
  id: string;
  region: string;
  /** The VPCs the groups can be of: those of the subnets in play. More than one makes a choice of VPC. */
  vpcs: string[];
  groups: string[];
  sshKey: string;
  onGroups: (groups: string[]) => void;
  onSSHKey: (name: string) => void;
  groupsHelp: string;
  keyHelp: string;
}

/**
 * The security groups and SSH key a move uses: the groups of one VPC as tick boxes, and the keys of the region. A name
 * that is chosen but no longer listed stays shown, ticked, so saving does not drop it.
 */
export default function AccessFields({ id, region, vpcs, groups, sshKey, onGroups, onSSHKey, groupsHelp, keyHelp }: Props) {
  const [vpc, setVpc] = useState('');
  const [listed, setListed] = useState<SecurityGroup[] | null>(null);
  const [keys, setKeys] = useState<SSHKey[]>([]);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const shownVpc = vpcs.includes(vpc) ? vpc : (vpcs[0] ?? '');

  useEffect(() => {
    if (!region || !shownVpc) return;
    let live = true;
    setError(null);
    setListed(null);
    api.securityGroups(region, shownVpc).then((g) => live && setListed(g), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [region, shownVpc, attempt]);

  useEffect(() => {
    if (!region) return;
    let live = true;
    api.keys(region).then((k) => live && setKeys(k), () => undefined);
    return () => {
      live = false;
    };
  }, [region]);

  const names = [...(listed ?? []).map((g) => g.name), ...groups.filter((g) => !(listed ?? []).some((x) => x.name === g))];
  const keyNames = [...keys.map((k) => k.name), ...(sshKey && !keys.some((k) => k.name === sshKey) ? [sshKey] : [])];
  return (
    <>
      {vpcs.length > 1 && (
        <Select id={`${id}-vpc`} labelText="VPC of the security groups" value={shownVpc} onChange={(e) => setVpc(e.target.value)}>
          {vpcs.map((v) => (
            <SelectItem key={v} value={v} text={v} />
          ))}
        </Select>
      )}
      {error !== null && <LoadError error={error} onRetry={() => setAttempt((a) => a + 1)} />}
      {listed === null && error === null && shownVpc !== '' && <InlineLoading description={`Loading the security groups of ${shownVpc}`} />}
      {(listed !== null || groups.length > 0) && (
        <CheckboxGroup legendText="Security groups" helperText={groupsHelp}>
          {names.map((n) => (
            <Checkbox key={n} id={`${id}-sg-${n}`} labelText={n} checked={groups.includes(n)} onChange={(_, { checked }) => onGroups(checked ? [...groups, n] : groups.filter((g) => g !== n))} />
          ))}
        </CheckboxGroup>
      )}
      <Select id={`${id}-ssh-key`} labelText="SSH key" helperText={keyHelp} value={sshKey} onChange={(e) => onSSHKey(e.target.value)}>
        <SelectItem value="" text="No SSH key" />
        {keyNames.map((n) => {
          const k = keys.find((x) => x.name === n);
          return <SelectItem key={n} value={n} text={k ? `${k.name} (${k.type})` : n} />;
        })}
      </Select>
    </>
  );
}
