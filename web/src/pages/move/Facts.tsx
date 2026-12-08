import type { MoveRecord } from '../../api';
import { formatTime, isSet, moveSourceLabel } from '../../format';
import { isBareMetalMove } from './rules';

/** The new server's details, each only when known. */
export function facts(rec: MoveRecord): [string, string][] {
  const t = rec.plan.target;
  const bm = isBareMetalMove(rec) ? (rec.bareMetal ?? {}) : null;
  const rows: [string, string | undefined][] = [
    ...(bm ? ([['Target', 'Bare metal server']] as [string, string][]) : []),
    ['Server name', t.name],
    ['Zone', t.zone],
    ['Subnet', t.subnet],
    ['Profile', t.profile],
    ['Address', rec.outcome.targetIp || t.ip],
    ['Instance id', rec.outcome.targetInstanceId],
    ...(bm
      ? ([
          ['Server id', bm.serverId],
          ['Ordered', isSet(bm.ordered) ? formatTime(bm.ordered) : undefined],
          ['Deleted', isSet(bm.deleted) ? formatTime(bm.deleted) : undefined],
        ] as [string, string | undefined][])
      : []),
  ];
  return rows.filter((r): r is [string, string] => !!r[1]);
}

/** Where the move comes from and who started it, each only when known. */
export function sourceFacts(rec: MoveRecord): [string, string][] {
  const rows: [string, string | undefined][] = [
    ['Source', moveSourceLabel(rec.plan.source)],
    ['vCenter', rec.plan.vm.vcenter],
    ['Restore point', rec.plan.backup?.restorePoint.id],
    ['Mode', rec.plan.mode === 'warm' ? 'Warm' : 'Cold'],
    ['Move id', rec.id],
    ['Started', isSet(rec.started) ? formatTime(rec.started) : undefined],
    ['Ended', isSet(rec.ended) ? formatTime(rec.ended) : undefined],
  ];
  return rows.filter((r): r is [string, string] => !!r[1]);
}

/** A tile of labels over values, as the console's details tiles show them. */
export function FactsTile({ title, rows }: { title: string; rows: [string, string][] }) {
  return (
    <section aria-label={title} className="cds--tile v2v-tile">
      <h2>{title}</h2>
      <dl className="v2v-label-value">
        {rows.map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
    </section>
  );
}

export default function Facts({ rec }: { rec: MoveRecord }) {
  return <FactsTile title="The new server" rows={facts(rec)} />;
}
