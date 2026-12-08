// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/Notices.tsx; changed: v2vd's refusals and warnings are coded messages with a help path, and there are no notes.
import type { HelpMessage } from '../../api';
import HelpNotice from '../../components/HelpNotice';
import type { Flow } from './flow';

/** Each reason a plan would be refused, with its help link. */
export function Refusals({ refusals, title = 'v2vd would refuse this plan' }: { refusals: HelpMessage[]; title?: string }) {
  return (
    <>
      {refusals.map((r, i) => (
        <HelpNotice key={`${r.code}-${i}`} kind="error" title={title} subtitle={r.message} help={r.help} />
      ))}
    </>
  );
}

/** What v2vd said about the plan as it stands: the reasons it would refuse it, then each warning with its help link. */
export function Notices({ flow }: { flow: Flow }) {
  const p = flow.proposal;
  return (
    <>
      <Refusals refusals={p?.refusals ?? []} />
      {p?.warnings.map((w, i) => (
        <HelpNotice key={`${w.code}-${i}`} kind="warning" title="Warning" subtitle={w.message} help={w.help} />
      ))}
    </>
  );
}
