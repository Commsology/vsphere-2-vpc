import { Button, InlineLoading, Select, SelectItem, TextInput } from '@carbon/react';
import { Add, TrashCan } from '@carbon/icons-react';
import { useEffect, useRef, useState } from 'react';
import { api, type Mapping, type Subnet } from '../api';
import AccessFields from '../components/AccessFields';
import ErrorNotice from '../components/ErrorNotice';
import LoadError from '../components/LoadError';
import PageHeader from '../components/PageHeader';
import { navigate } from '../router';
import { useDocumentTitle } from '../title';
import { tagsOf } from './plan/flow';

/** The volume profiles v2vd knows, which a datastore can be mapped to. */
const volumeProfiles = ['general-purpose', '5iops-tier', '10iops-tier', 'custom', 'sdp'];
const nameRule = /^[a-z0-9][a-z0-9-]{0,62}$/;
const regionName = /^[a-z]{2,}-[a-z0-9]+$/;

interface Row {
  key: number;
  from: string;
  to: string;
}

const rowsOf = (m: Record<string, string> | undefined, next: () => number): Row[] =>
  Object.entries(m ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([from, to]) => ({ key: next(), from, to }));

/** Rows to a map; a row with neither side set is left out. */
const mapOf = (rows: Row[]) => Object.fromEntries(rows.filter((r) => r.from.trim() || r.to).map((r) => [r.from.trim(), r.to]));

/** Create a mapping, or with a name edit one: networks to the region's subnets, datastores to volume profiles, resource group and tags. */
export default function MappingForm({ name }: { name?: string }) {
  const editing = name !== undefined;
  useDocumentTitle(editing ? `Mapping ${name}` : 'Create a mapping');
  const keys = useRef(0);
  const nextKey = () => ++keys.current;
  const [loaded, setLoaded] = useState(!editing);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [mappingName, setMappingName] = useState(name ?? '');
  const [networks, setNetworks] = useState<Row[]>([]);
  const [datastores, setDatastores] = useState<Row[]>([]);
  const [resourceGroup, setResourceGroup] = useState('');
  const [tags, setTags] = useState('');
  const [securityGroups, setSecurityGroups] = useState<string[]>([]);
  const [sshKey, setSSHKey] = useState('');
  // the per-source block of the mapping being edited: not shown, sent back as it was loaded
  const [sources, setSources] = useState<Mapping['sources']>(undefined);
  const [region, setRegion] = useState('');
  const [subnets, setSubnets] = useState<Subnet[] | null>(null);
  const [subnetError, setSubnetError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<unknown>(null);

  // the mapping being edited
  useEffect(() => {
    if (!editing) return;
    let live = true;
    api.mapping(name).then(
      (m) => {
        if (!live) return;
        setNetworks(rowsOf(m.networks, nextKey));
        setDatastores(rowsOf(m.datastores, nextKey));
        setResourceGroup(m.resourceGroup ?? '');
        setTags((m.tags ?? []).join(', '));
        setSecurityGroups(m.securityGroups ?? []);
        setSSHKey(m.sshKey ?? '');
        setSources(m.sources);
        setLoaded(true);
      },
      (e) => live && setLoadError(e),
    );
    return () => {
      live = false;
    };
  }, [editing, name]);

  // the region starts as v2vd's default
  useEffect(() => {
    let live = true;
    api.settings().then((s) => live && setRegion((r) => r || s.defaultRegion), () => undefined);
    return () => {
      live = false;
    };
  }, []);

  // the subnets of the region, listed once it looks like a region name; typing in the field waits a moment
  useEffect(() => {
    if (!regionName.test(region)) return;
    let live = true;
    setSubnetError(null);
    const timer = setTimeout(
      () => {
        setSubnets(null);
        api.subnets(region).then((s) => live && setSubnets(s), (e) => live && setSubnetError(e));
      },
      subnets === null ? 0 : 500,
    );
    return () => {
      live = false;
      clearTimeout(timer);
    };
    // the list is read again for a new region or a retry only
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [region, attempt]);

  // the groups are of the VPC of the subnets the mapping uses; with none chosen yet, of any VPC of the region
  const chosenSubnets = networks.map((r) => r.to).filter(Boolean);
  const vpcsOf = (list: Subnet[]) => [...new Set(list.map((s) => s.vpc).filter((v): v is string => !!v))];
  const mappedVpcs = vpcsOf((subnets ?? []).filter((s) => chosenSubnets.includes(s.name)));
  const regionVpcs = vpcsOf(subnets ?? []);
  const nameOk = nameRule.test(mappingName);
  const incomplete = (rows: Row[], what: string, missing: string) => {
    for (let i = 0; i < rows.length; i++) {
      const r = rows[i];
      if (!r.from.trim() && !r.to) continue;
      if (!r.from.trim()) return `Name the ${what} of row ${i + 1}, or remove the row.`;
      if (!r.to) return `Choose the ${missing} of ${what} ${i + 1}, or remove the row.`;
    }
    return null;
  };
  const rowProblem = incomplete(networks, 'network', 'subnet') ?? incomplete(datastores, 'datastore', 'volume profile');
  const canSave = nameOk && rowProblem === null && !saving;

  async function save() {
    setSaving(true);
    setSaveError(null);
    const m: Mapping = { name: mappingName };
    const n = mapOf(networks);
    const d = mapOf(datastores);
    if (Object.keys(n).length > 0) m.networks = n;
    if (Object.keys(d).length > 0) m.datastores = d;
    if (resourceGroup.trim()) m.resourceGroup = resourceGroup.trim();
    if (tagsOf(tags).length > 0) m.tags = tagsOf(tags);
    if (securityGroups.length > 0) m.securityGroups = securityGroups;
    if (sshKey) m.sshKey = sshKey;
    if (sources && Object.keys(sources).length > 0) m.sources = sources;
    try {
      await api.saveMapping(m);
      navigate('/mappings');
    } catch (e) {
      setSaveError(e);
    } finally {
      setSaving(false);
    }
  }

  const crumbs = [{ href: '/mappings', label: 'Mappings' }];
  const title = editing ? `Mapping ${name}` : 'Create a mapping';
  if (loadError !== null) {
    return (
      <>
        <PageHeader crumbs={crumbs} title={title} />
        <LoadError error={loadError} onRetry={() => window.location.reload()} />
      </>
    );
  }
  if (!loaded) {
    return (
      <>
        <PageHeader crumbs={crumbs} title={title} />
        <InlineLoading description="Loading the mapping" />
      </>
    );
  }
  const update = (rows: Row[], set: (r: Row[]) => void, key: number, patch: Partial<Row>) => set(rows.map((r) => (r.key === key ? { ...r, ...patch } : r)));
  return (
    <>
      <PageHeader crumbs={crumbs} title={title} />
      <form
        className="v2v-mapping-form v2v-form-stack"
        onSubmit={(e) => {
          e.preventDefault();
          if (canSave) void save();
        }}
      >
        <TextInput
          id="mapping-name"
          labelText="Name"
          helperText="Lower-case letters, digits and hyphens, starting with a letter or digit. A plan or batch names the mapping by this."
          value={mappingName}
          disabled={editing}
          invalid={mappingName !== '' && !nameOk}
          invalidText="Use 1 to 63 characters: lower-case letters, digits and hyphens, starting with a letter or digit."
          onChange={(e) => setMappingName(e.target.value)}
        />
        <h2>Networks</h2>
        <p>The VPC subnet each vCenter network lands in.</p>
        <TextInput
          id="mapping-region"
          labelText="Region of the subnets"
          helperText="The subnets you can choose are those of this region."
          value={region}
          invalid={region.trim() !== '' && !regionName.test(region)}
          invalidText={`"${region}" is not a region name; write one such as eu-de.`}
          onChange={(e) => setRegion(e.target.value)}
        />
        {subnetError !== null && (
          <LoadError
            error={subnetError}
            onRetry={() => {
              setSubnetError(null);
              setAttempt((a) => a + 1);
            }}
          />
        )}
        {subnets === null && subnetError === null && regionName.test(region) && <InlineLoading description={`Loading the subnets of ${region}`} />}
        {networks.map((r, i) => (
          <div key={r.key} className="v2v-buttons v2v-mapping-row">
            <TextInput id={`net-${r.key}`} labelText={`vCenter network ${i + 1}`} value={r.from} onChange={(e) => update(networks, setNetworks, r.key, { from: e.target.value })} />
            <Select id={`subnet-${r.key}`} labelText={`Subnet for network ${i + 1}`} value={r.to} onChange={(e) => update(networks, setNetworks, r.key, { to: e.target.value })}>
              <SelectItem value="" text="Choose a subnet" />
              {(subnets ?? []).map((s) => (
                <SelectItem key={s.id} value={s.name} text={`${s.name} (${s.cidr}, ${s.zone})`} />
              ))}
              {r.to && !(subnets ?? []).some((s) => s.name === r.to) && <SelectItem value={r.to} text={r.to} />}
            </Select>
            <Button kind="ghost" size="md" renderIcon={TrashCan} onClick={() => setNetworks(networks.filter((x) => x.key !== r.key))}>
              Remove network {i + 1}
            </Button>
          </div>
        ))}
        <Button kind="tertiary" size="md" renderIcon={Add} onClick={() => setNetworks([...networks, { key: nextKey(), from: '', to: '' }])}>
          Add network
        </Button>
        <h2>Datastores</h2>
        <p>The volume profile each vCenter datastore gets. A datastore not listed keeps the default profile, and the plan warns.</p>
        {datastores.map((r, i) => (
          <div key={r.key} className="v2v-buttons v2v-mapping-row">
            <TextInput id={`ds-${r.key}`} labelText={`Datastore ${i + 1}`} value={r.from} onChange={(e) => update(datastores, setDatastores, r.key, { from: e.target.value })} />
            <Select id={`profile-${r.key}`} labelText={`Volume profile for datastore ${i + 1}`} value={r.to} onChange={(e) => update(datastores, setDatastores, r.key, { to: e.target.value })}>
              {r.to === '' && <SelectItem value="" text="Choose a profile" disabled hidden />}
              {volumeProfiles.map((p) => (
                <SelectItem key={p} value={p} text={p} />
              ))}
            </Select>
            <Button kind="ghost" size="md" renderIcon={TrashCan} onClick={() => setDatastores(datastores.filter((x) => x.key !== r.key))}>
              Remove datastore {i + 1}
            </Button>
          </div>
        ))}
        <Button kind="tertiary" size="md" renderIcon={Add} onClick={() => setDatastores([...datastores, { key: nextKey(), from: '', to: '' }])}>
          Add datastore
        </Button>
        <h2>Resources</h2>
        <TextInput id="mapping-rg" labelText="Resource group" helperText="The resource group of the new resources. Leave it empty for the default." value={resourceGroup} onChange={(e) => setResourceGroup(e.target.value)} />
        <TextInput id="mapping-tags" labelText="Tags" helperText="Comma separated, for example project:vsphere-2-vpc, team:a." value={tags} onChange={(e) => setTags(e.target.value)} />
        <h2>Access</h2>
        <p>The security groups and SSH key a move gets when its plan names none. The worker needs a group that lets v2vd reach it on tcp port 22.</p>
        <AccessFields
          id="mapping"
          region={region}
          vpcs={mappedVpcs.length > 0 ? mappedVpcs : regionVpcs}
          groups={securityGroups}
          sshKey={sshKey}
          onGroups={setSecurityGroups}
          onSSHKey={setSSHKey}
          groupsHelp="Groups of the VPC of the mapped subnets, for the new server and its worker. If you choose none, the VPC's default security group applies."
          keyHelp="Put on the new server, from the keys in the region. A Windows server needs an rsa key."
        />
        {rowProblem && <p className="v2v-why">{rowProblem}</p>}
        {saveError !== null && <ErrorNotice error={saveError} />}
        <div className="v2v-buttons">
          <Button type="submit" size="md" disabled={!canSave}>
            Save mapping
          </Button>
          <Button kind="secondary" size="md" onClick={() => navigate('/mappings')}>
            Cancel
          </Button>
          {saving && <InlineLoading description="Saving the mapping" />}
        </div>
      </form>
    </>
  );
}
