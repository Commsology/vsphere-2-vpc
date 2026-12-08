// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/Summary.tsx; changed: the fields of a move's plan, for both sources; a worker with no groups of its own gets the new server's.
import { gib } from '../../format';
import { Notices } from './Notices';
import { sourceName, sourceOfPlan, type Flow } from './flow';

/** The choices that set what the move creates and what it costs, in plain words, then every warning. */
export default function Summary({ flow }: { flow: Flow }) {
  const plan = flow.plan!;
  const t = plan.target;
  const rows: [string, string][] = [
    ['Source', sourceName[sourceOfPlan(plan)]],
    ['Machine', plan.vm.name],
  ];
  if (plan.ova) {
    // v2vd sends the link without its query string, which is a secret
    rows.push(['OVA link', plan.ova.url]);
    if (plan.ova.sha256) rows.push(['OVA SHA-256', plan.ova.sha256]);
  }
  if (plan.hyperv) {
    rows.push(['Hyper-V host', plan.hyperv.host ?? '']);
    rows.push(['If the VM is running', plan.hyperv.stopSource ? (plan.hyperv.allowTurnOff ? 'v2vd shuts it down, and turns it off if it does not shut down' : 'v2vd shuts it down') : 'v2vd refuses it']);
  }
  if (plan.ocpv) {
    rows.push(['Namespace', plan.ocpv.namespace]);
    rows.push(['If the VM is running', plan.ocpv.stopSource ? 'v2vd stops it' : 'v2vd refuses it']);
  }
  if (plan.classic) {
    const c = plan.classic;
    rows.push(['Classic server', `${c.hostname ?? ''} (id ${c.id}${c.datacenter ? `, ${c.datacenter}` : ''})`.trim()]);
    rows.push(['Disks are read', plan.sourceMode === 'agent' ? 'by an agent on the running server' : c.readWay === 'image' ? 'by capturing an image and exporting it to Object Storage' : "from IBM's rescue system"]);
    if (c.networkStorage?.length) rows.push(['Attached Classic storage', `${c.networkStorage.length} volume${c.networkStorage.length === 1 ? '' : 's'} stay${c.networkStorage.length === 1 ? 's' : ''} in Classic${c.acceptNetworkStorageLeft ? '' : ' (not yet accepted)'}`]);
  }
  if (plan.backup) {
    const rp = plan.backup.restorePoint;
    rows.push(['Restore point', [rp.id, rp.type ?? '', `malware status ${rp.malwareStatus || 'unknown'}`, rp.scanned ? 'scanned' : 'not scanned'].filter(Boolean).join(', ')]);
    if (plan.backup.malware?.reason) rows.push(['Malware reason', plan.backup.malware.reason]);
  }
  rows.push(
    ['Mode', plan.mode],
    ['Region', t.region],
    ['Zone', t.zone],
    ['VPC', t.vpc],
    ['Subnet', t.subnet],
    ['IP address', t.ip || 'chosen by the subnet'],
    ['Server name', t.name],
    ['Server profile', t.profile],
    ['Stock image', t.stockImage],
    ['Licence', `${plan.guest.licence === 'keep' ? "the guest's own licence" : "IBM's licence"}; duplicate licence charges ${plan.guest.acceptDoubleCharge ? 'allowed' : 'not allowed'}`],
    ['SSH key', t.sshKey || 'none'],
    ['Security groups', t.securityGroups?.length ? t.securityGroups.join(', ') : "none chosen, so the VPC's default group"],
    ['Worker', `${plan.worker.profile}, image ${plan.worker.image}, ${plan.worker.bootGB} GB boot volume`],
    ['Worker security groups', plan.worker.securityGroups?.length ? plan.worker.securityGroups.join(', ') : t.securityGroups?.length ? "the new server's groups" : "none chosen, so the VPC's default group"],
    ['Disks', plan.disks.map((d) => `${d.name}: ${gib(d.sizeBytes)} to a ${d.capacityGB} GB ${d.volumeProfile} volume${d.role === 'boot' ? ' (boot)' : ''}`).join('; ')],
  );
  if (plan.warm) {
    const w = plan.warm;
    rows.push(['Warm settings', `copy every ${w.intervalMinutes} min, final pass up to ${w.finalPassMinutes} min, ${w.maxCatchUpPasses} catch-up passes, stop wait ${w.stopWaitMinutes} min`]);
  }
  return (
    <div data-testid="plan-summary">
      <dl className="v2v-summary">
        {rows.map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
      <Notices flow={flow} />
    </div>
  );
}
