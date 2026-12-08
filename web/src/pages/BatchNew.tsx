import {
  Button,
  Checkbox,
  InlineLoading,
  InlineNotification,
  Select,
  SelectItem,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableHeader,
  TableRow,
  TextInput,
} from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, ApiError, type BatchCheck, type BatchEntryRequest, type BatchRequest, type HelpMessage, type Mapping, type Subnet, type VSphereVM } from '../api';
import AccessFields from '../components/AccessFields';
import ErrorNotice from '../components/ErrorNotice';
import HelpNotice from '../components/HelpNotice';
import LoadError from '../components/LoadError';
import PageHeader from '../components/PageHeader';
import { bitlockerSuspendWarning } from '../fieldHelp';
import { gib } from '../format';
import { firstIPv4 } from './plan/flow';
import { navigate } from '../router';
import { hasSeveral } from '../sources';
import { useDocumentTitle } from '../title';

interface Choice {
  /** The wave as typed: a whole number from 1. */
  wave: string;
  mode: 'cold' | 'warm';
  /** The address as typed; undefined until it is edited, so the address vCenter reports shows until then. */
  ip?: string;
  /** Windows with BitLocker: the name of the recovery key file in v2vd's key folder, as typed, and the choice after the move. */
  blKey?: string;
  bl?: 'keep' | 'suspend';
}

const isWindows = (v: VSphereVM) => /windows/i.test(v.guestOS);

/** The entry for a ticked VM. A BitLocker choice goes only with a key file, and keep is the default so it is left out. */
function entryOf(v: VSphereVM, c: Choice, ip: string, sourceName = ''): BatchEntryRequest {
  const entry: BatchEntryRequest = { vm: v.moref, ...(sourceName ? { sourceName } : {}), wave: Number(c.wave), mode: c.mode, ...(ip ? { ip } : {}) };
  const key = (c.blKey ?? '').trim();
  if (isWindows(v) && key) {
    entry.diskKeys = [{ device: 'all', from: `file:${key}`, kind: 'bitlocker' }];
    if (c.bl === 'suspend') entry.bitlockerAfterMove = 'suspend';
  }
  return entry;
}

/** One source's list of VMs: what it holds, or why it could not be read. An empty `name` is the default vCenter, asked for without a name. */
interface Section {
  vms: VSphereVM[] | null;
  error: unknown;
}

/** A VM with the source it came from; a moref is unique only inside one vCenter, so the pair is its key. */
interface Pick {
  v: VSphereVM;
  src: string;
  k: string;
}

type Outcome = { key: string; kind: 'ok'; result: BatchCheck } | { key: string; kind: 'refused'; error: unknown };

function inCidr(ip: string, cidr: string): boolean {
  const [net, bits] = cidr.split('/');
  const n = Number(bits);
  const num = (a: string) => a.split('.').reduce((acc, o) => acc * 256 + Number(o), 0);
  if (!/^\d{1,3}(\.\d{1,3}){3}$/.test(net) || !Number.isInteger(n) || n < 0 || n > 32) return false;
  const size = 2 ** (32 - n);
  return Math.floor(num(ip) / size) === Math.floor(num(net) / size);
}

/**
 * The address vCenter reports for the VM, when the subnet its network maps to holds it; empty otherwise. This is the
 * address a guest with a static address answers on, so the move keeps it when it can.
 */
function reportedAddress(v: VSphereVM, mapping: Mapping | undefined, subnets: Subnet[]): string {
  const ip = firstIPv4(v.nics.flatMap((n) => n.ips));
  const nic = v.nics.find((n) => ip !== undefined && n.ips.includes(ip));
  const subnet = nic && mapping?.networks?.[nic.network];
  const cidr = subnets.find((s) => s.name === subnet)?.cidr;
  return ip && cidr && inCidr(ip, cidr) ? ip : '';
}

const validWave = (w: string) => /^[1-9]\d*$/.test(w.trim());

/** Each reason a batch was refused, from the 422 answer; an error with no list is one reason. */
function reasonsOf(error: unknown): HelpMessage[] | null {
  if (!(error instanceof ApiError)) return null;
  if (error.refusals && error.refusals.length > 0) return error.refusals;
  return error.status === 422 ? [{ code: error.code ?? '', message: error.message, help: error.help ?? '' }] : null;
}

/** Every reason, under the VM it names, and the reasons about the batch as a whole under their own heading. */
function Reasons({ reasons, names }: { reasons: HelpMessage[]; names: string[] }) {
  const groups = new Map<string, HelpMessage[]>();
  for (const r of reasons) {
    const n = /^entry (\d+)\b/.exec(r.message);
    const who = n && names[Number(n[1]) - 1] ? names[Number(n[1]) - 1] : 'The batch as a whole';
    groups.set(who, [...(groups.get(who) ?? []), r]);
  }
  return (
    <>
      {[...groups].map(([who, list]) => (
        <div key={who} role="group" aria-label={who}>
          <h4>{who}</h4>
          {list.map((r, i) => (
            <HelpNotice key={`${r.code}-${i}`} kind="error" title={r.message} subtitle={r.code} help={r.help} />
          ))}
        </div>
      ))}
    </>
  );
}

/** Tick the VMs to move together, give each a wave and a mode, check the batch, then start it. */
export default function BatchNew() {
  useDocumentTitle('Start a batch');
  // the vCenters to list; null until the sources are known. One name, empty, when no kind has several sources.
  const [sourceNames, setNames] = useState<string[] | null>(null);
  const [several, setSeveral] = useState(false);
  const [sections, setSections] = useState<Record<string, Section>>({});
  const [mappings, setMappings] = useState<Mapping[]>([]);
  const [mapping, setMapping] = useState('');
  const [subnets, setSubnets] = useState<Subnet[]>([]);
  const [region, setRegion] = useState('');
  // what was changed for this batch; undefined follows the mapping
  const [groupsChoice, setGroupsChoice] = useState<string[] | undefined>(undefined);
  const [keyChoice, setKeyChoice] = useState<string | undefined>(undefined);
  const [chosen, setChosen] = useState<Record<string, Choice>>({});
  const [query, setQuery] = useState('');
  const [busy, setBusy] = useState<'check' | 'start' | null>(null);
  const [outcome, setOutcome] = useState<Outcome | null>(null);
  const [startError, setStartError] = useState<unknown>(null);

  // each source is read by its own request, so one that fails or is slow stops no other
  const loadSource = (name: string) => {
    setSections((s) => ({ ...s, [name]: { vms: null, error: null } }));
    api.vsphereVMs(undefined, name || undefined).then(
      (v) => setSections((s) => ({ ...s, [name]: { vms: v, error: null } })),
      (e) => setSections((s) => ({ ...s, [name]: { vms: null, error: e } })),
    );
  };

  useEffect(() => {
    let live = true;
    api
      .sources()
      .catch(() => [])
      .then((list) => {
        if (!live) return;
        const multi = hasSeveral(list);
        const found = multi ? list.filter((x) => x.kind === 'vcenter').map((x) => x.name) : [''];
        setSeveral(multi);
        setNames(found);
        found.forEach((n) => loadSource(n));
      });
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    let live = true;
    api.mappings().then((m) => live && setMappings(m), () => undefined);
    api
      .settings()
      .then((s) => {
        if (live) setRegion(s.defaultRegion);
        return api.subnets(s.defaultRegion);
      })
      .then((s) => live && setSubnets(s), () => undefined);
    return () => {
      live = false;
    };
  }, []);

  const picks: Pick[] = (sourceNames ?? []).flatMap((src) => (sections[src]?.vms ?? []).map((v) => ({ v, src, k: `${src}|${v.moref}` })));
  // the ticked VMs in the order of the lists, so entry numbers in v2vd's reasons match the tables
  const ticked = picks.filter((p) => chosen[p.k]);
  const saved = mappings.find((m) => m.name === mapping);
  const addressOf = (p: Pick) => (chosen[p.k].ip ?? reportedAddress(p.v, saved, subnets)).trim();
  // the groups and key the batch uses: what was changed on this page, else the mapping's. A group list changed to none
  // follows the mapping, because a request with no groups lets the mapping's apply.
  const groups = groupsChoice && groupsChoice.length > 0 ? groupsChoice : (saved?.securityGroups ?? []);
  const sshKey = keyChoice ?? saved?.sshKey ?? '';
  const mappedVpcs = [...new Set(subnets.filter((s) => Object.values(saved?.networks ?? {}).includes(s.name)).map((s) => s.vpc).filter((v): v is string => !!v))];
  const vpcs = mappedVpcs.length > 0 ? mappedVpcs : [...new Set(subnets.map((s) => s.vpc).filter((v): v is string => !!v))];
  const request: BatchRequest = {
    ...(mapping ? { mapping } : {}),
    vms: ticked.map((p) => ({
      ...entryOf(p.v, chosen[p.k], addressOf(p), several ? p.src : ''),
      ...(groupsChoice && groupsChoice.length > 0 ? { securityGroups: groupsChoice } : {}),
      ...(keyChoice ? { sshKey: keyChoice } : {}),
    })),
  };
  const key = JSON.stringify(request);
  const waveOk = ticked.every((p) => validWave(chosen[p.k].wave));
  const vmNames = ticked.map((p) => p.v.name);
  // a result belongs to the choices it was made for; any change makes it out of date
  const shown = outcome && outcome.key === key ? outcome : null;
  const q = query.trim().toLowerCase();
  const listed = (src: string) => (sections[src]?.vms ?? []).filter((v) => !q || `${v.name} ${v.guestOS}`.toLowerCase().includes(q));
  // one list shows its page's controls once it is read; with several sources the others stay usable, so they show at once
  const anyLoaded = sourceNames !== null && sourceNames.some((n) => sections[n]?.vms);
  const ready = sourceNames !== null && (several || anyLoaded);
  const single = !several && sourceNames !== null ? sections[sourceNames[0]] : undefined;

  function change(k: string, patch: Partial<Choice> | null) {
    setStartError(null);
    setChosen((c) => {
      const next = { ...c };
      if (patch === null) delete next[k];
      else next[k] = { ...(c[k] ?? { wave: '1', mode: 'cold' }), ...patch };
      return next;
    });
  }

  async function check() {
    setBusy('check');
    setStartError(null);
    try {
      setOutcome({ key, kind: 'ok', result: await api.checkBatch(request) });
    } catch (e) {
      setOutcome({ key, kind: 'refused', error: e });
    } finally {
      setBusy(null);
    }
  }

  async function start() {
    setBusy('start');
    setStartError(null);
    try {
      const { id } = await api.startBatch(request);
      navigate(`/batches/${encodeURIComponent(id)}`);
    } catch (e) {
      setStartError(e);
    } finally {
      setBusy(null);
    }
  }

  const vmTable = (src: string) => (
    <TableContainer title={several ? src : 'VMs'} description={several ? `The virtual machines v2vd reads from ${src}.` : 'The virtual machines v2vd reads from vCenter.'}>
            <div className="v2v-table-scroll">
              <Table aria-label={several ? `VMs of ${src} to move` : 'VMs to move'} size="lg">
                <TableHead>
                  <TableRow>
                    {['Move', 'VM', 'Power', 'Guest OS', 'Disks', 'Wave', 'Mode', 'Address', 'BitLocker'].map((h) => (
                      <TableHeader key={h}>{h}</TableHeader>
                    ))}
                  </TableRow>
                </TableHead>
                <TableBody>
                  {listed(src).map((v) => {
                    const k = `${src}|${v.moref}`;
                    const c = chosen[k];
                    return (
                      <TableRow key={k}>
                        <TableCell>
                          <Checkbox id={`pick-${k}`} labelText={`Include ${v.name}`} hideLabel checked={!!c} onChange={(_, { checked }) => change(k, checked ? {} : null)} />
                        </TableCell>
                        <TableCell>{v.name}</TableCell>
                        <TableCell>{v.powerState}</TableCell>
                        <TableCell>{v.guestOS}</TableCell>
                        <TableCell>
                          {v.disks.length} disk{v.disks.length === 1 ? '' : 's'}, {gib(v.disks.reduce((n, d) => n + d.capacityBytes, 0))}
                          {v.disks.filter((d) => d.blocker).map((d) => (
                            <span key={d.key} className="v2v-blocker">
                              {d.blocker}
                            </span>
                          ))}
                        </TableCell>
                        <TableCell>
                          {c && (
                            <TextInput
                              id={`wave-${k}`}
                              type="number"
                              min={1}
                              size="sm"
                              labelText={`Wave of ${v.name}`}
                              hideLabel
                              value={c.wave}
                              invalid={!validWave(c.wave)}
                              invalidText="A whole number from 1"
                              onChange={(e) => change(k, { wave: e.target.value })}
                            />
                          )}
                        </TableCell>
                        <TableCell>
                          {c && (
                            <Select id={`mode-${k}`} size="sm" labelText={`Mode of ${v.name}`} hideLabel value={c.mode} onChange={(e) => change(k, { mode: e.target.value as Choice['mode'] })}>
                              <SelectItem value="cold" text="cold" />
                              <SelectItem value="warm" text="warm" />
                            </Select>
                          )}
                        </TableCell>
                        <TableCell>
                          {c && (
                            <TextInput
                              id={`ip-${k}`}
                              size="sm"
                              labelText={`Address of ${v.name}`}
                              hideLabel
                              placeholder="chosen by the subnet"
                              value={c.ip ?? reportedAddress(v, saved, subnets)}
                              onChange={(e) => change(k, { ip: e.target.value })}
                            />
                          )}
                        </TableCell>
                        <TableCell>
                          {c && isWindows(v) && (
                            <>
                              <TextInput
                                id={`blkey-${k}`}
                                size="sm"
                                labelText={`BitLocker key file of ${v.name}`}
                                hideLabel
                                placeholder="key file, if BitLocker"
                                value={c.blKey ?? ''}
                                onChange={(e) => change(k, { blKey: e.target.value })}
                              />
                              <Select id={`bl-${k}`} size="sm" labelText={`BitLocker after the move of ${v.name}`} hideLabel value={c.bl ?? 'keep'} onChange={(e) => change(k, { bl: e.target.value as 'keep' | 'suspend' })}>
                                <SelectItem value="keep" text="keep" />
                                <SelectItem value="suspend" text="suspend" />
                              </Select>
                            </>
                          )}
                        </TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </div>
          </TableContainer>
  );

  return (
    <>
      <PageHeader crumbs={[{ href: '/batches', label: 'Batches' }]} title="Start a batch" />
      <div className="v2v-form-stack">
      <p>
        Tick the VMs to move together. Wave 1 starts first; a cold move of a later wave starts when the moves of the earlier waves have ended, and warm moves
        copy at once and switch over wave by wave.
      </p>
      {single?.error != null && <LoadError error={single.error} onRetry={() => loadSource('')} />}
      {!ready && single?.error == null && <InlineLoading description="Loading VMs from vCenter" />}
      {ready && (
        <>
          <div className="v2v-buttons">
            <Select id="batch-mapping" labelText="Mapping" helperText="A saved mapping gives every VM its subnet, volume profiles, resource group and tags." value={mapping} onChange={(e) => {
                setMapping(e.target.value);
                setGroupsChoice(undefined);
                setKeyChoice(undefined);
              }}
            >
              <SelectItem value="" text="No mapping" />
              {mappings.map((m) => (
                <SelectItem key={m.name} value={m.name} text={m.name} />
              ))}
            </Select>
            <TextInput id="batch-search" labelText="Search VMs" value={query} onChange={(e) => setQuery(e.target.value)} />
          </div>
          <AccessFields
            id="batch"
            region={region}
            vpcs={vpcs}
            groups={groups}
            sshKey={sshKey}
            onGroups={setGroupsChoice}
            onSSHKey={(k) => setKeyChoice(k)}
            groupsHelp="The groups of the new servers and their workers, filled from the mapping; change them for this batch here. A worker needs a group with an inbound rule for tcp port 22 from v2vd."
            keyHelp="Put on each new server, filled from the mapping. A Windows server needs an rsa key."
          />
          {groups.length === 0 && (
            <InlineNotification
              kind="warning"
              lowContrast
              hideCloseButton
              title="No security group is named."
              subtitle="The workers join the VPC's default security group, which usually does not let v2vd in. Choose a group that has an inbound rule for tcp port 22 from the control VSI, or the batch stalls at the worker step."
            />
          )}
          {(sourceNames ?? []).map((src) =>
            several ? (
              <section key={src} aria-label={`VMs of ${src}`}>
                {sections[src]?.error != null ? (
                  <>
                    <h4>{src}</h4>
                    <LoadError error={sections[src].error} onRetry={() => loadSource(src)} />
                  </>
                ) : sections[src]?.vms ? (
                  vmTable(src)
                ) : (
                  <>
                    <h4>{src}</h4>
                    <InlineLoading description={`Loading VMs from ${src}`} />
                  </>
                )}
              </section>
            ) : (
              <div key={src}>{vmTable(src)}</div>
            ),
          )}
          {ticked.filter((p) => entryOf(p.v, chosen[p.k], '').bitlockerAfterMove).map((p) => (
            <InlineNotification key={p.k} kind="warning" lowContrast hideCloseButton title={`BitLocker will be suspended on ${p.v.name}'s new server`} subtitle={bitlockerSuspendWarning} />
          ))}
          <p>
            {ticked.length} VM{ticked.length === 1 ? '' : 's'} ticked.
          </p>
          <div className="v2v-buttons">
            <Button kind="secondary" size="md" disabled={ticked.length === 0 || !waveOk || busy !== null} onClick={() => void check()}>
              Check batch
            </Button>
            <Button size="md" disabled={shown?.kind !== 'ok' || busy !== null} onClick={() => void start()}>
              Start batch
            </Button>
            {busy && <InlineLoading description={busy === 'check' ? 'Checking the batch' : 'Starting the batch'} />}
          </div>
          {startError !== null && (reasonsOf(startError) ? <Reasons reasons={reasonsOf(startError)!} names={vmNames} /> : <ErrorNotice error={startError} />)}
          {shown && (
            <section aria-label="Result of the check" className="v2v-batch-result">
              {shown.kind === 'refused' ? (
                reasonsOf(shown.error) ? (
                  <>
                    <h3>The batch would be refused, so nothing starts</h3>
                    <Reasons reasons={reasonsOf(shown.error)!} names={vmNames} />
                  </>
                ) : (
                  <ErrorNotice error={shown.error} />
                )
              ) : (
                <CheckedBatch result={shown.result} names={vmNames} />
              )}
            </section>
          )}
        </>
      )}
      </div>
    </>
  );
}

function CheckedBatch({ result, names }: { result: BatchCheck; names: string[] }) {
  return (
    <>
      <h3>The batch passes. Starting it makes these moves.</h3>
      <Table aria-label="Plans of the batch" size="md">
        <TableHead>
          <TableRow>
            {['Wave', 'VM', 'Mode', 'New server', 'Subnet', 'Address'].map((h) => (
              <TableHeader key={h}>{h}</TableHeader>
            ))}
          </TableRow>
        </TableHead>
        <TableBody>
          {result.entries.map((e) => (
            <TableRow key={e.index}>
              <TableCell>{e.wave}</TableCell>
              <TableCell>{names[e.index - 1] ?? e.vm}</TableCell>
              <TableCell>{e.mode}</TableCell>
              <TableCell>{e.plan.target.name}</TableCell>
              <TableCell>{e.plan.target.subnet}</TableCell>
              <TableCell>{e.plan.target.ip || 'chosen by the subnet'}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {result.entries.flatMap((e) => e.warnings.map((w, i) => <HelpNotice key={`${e.index}-${w.code}-${i}`} kind="warning" title={w.message} subtitle={`${names[e.index - 1] ?? e.vm}: ${w.code}`} help={w.help} />))}
    </>
  );
}
