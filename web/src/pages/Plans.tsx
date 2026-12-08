import {
  Button,
  Loading,
  TableToolbar,
  TableToolbarContent,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableHeader,
  TableRow,
} from '@carbon/react';
import { Add } from '@carbon/icons-react';
import { Fragment, useEffect, useState } from 'react';
import { api, ApiError, type HelpMessage, type SavedPlan } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import HelpNotice from '../components/HelpNotice';
import LoadError from '../components/LoadError';
import { formatShortTime, moveSourceLabel } from '../format';
import PageHeader from '../components/PageHeader';
import { followLink, Link } from '../router';
import { useDocumentTitle } from '../title';

type Checked = { kind: 'busy' } | { kind: 'ok'; warnings: HelpMessage[] } | { kind: 'refused'; error: unknown };

const newestFirst = (a: SavedPlan, b: SavedPlan) => new Date(b.created).getTime() - new Date(a.created).getTime();

/** The plans v2vd saved when it proposed them. A plan can be checked again against what the account holds now, or opened at the review step. */
export default function Plans() {
  const [plans, setPlans] = useState<SavedPlan[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [checked, setChecked] = useState<Record<string, Checked>>({});
  useDocumentTitle('Saved plans');

  useEffect(() => {
    let live = true;
    setPlans(null);
    setError(null);
    api.plans().then(
      (p) => live && setPlans([...p].sort(newestFirst)),
      (e) => live && setError(e),
    );
    return () => {
      live = false;
    };
  }, [attempt]);

  async function check(p: SavedPlan) {
    if (checked[p.id]?.kind === 'busy') return;
    setChecked((c) => ({ ...c, [p.id]: { kind: 'busy' } }));
    try {
      const r = await api.checkPlan(p.plan);
      setChecked((c) => ({ ...c, [p.id]: { kind: 'ok', warnings: r.warnings ?? [] } }));
    } catch (e) {
      setChecked((c) => ({ ...c, [p.id]: { kind: 'refused', error: e } }));
    }
  }

  if (error !== null || !plans) {
    return (
      <div className="v2v-list">
        <PageHeader title="Saved plans" />
        {error !== null ? <LoadError error={error} onRetry={() => setAttempt(attempt + 1)} /> : <Loading description="Loading the saved plans" withOverlay={false} small />}
      </div>
    );
  }
  return (
    <div className="v2v-list">
      <PageHeader title="Saved plans" />
      {plans.length === 0 ? (
        <p>
          <strong>No saved plans yet</strong>. <Link href="/plan">Plan a move</Link> to make one.
        </p>
      ) : (
        <TableContainer description="Newest first. Check again asks v2vd whether the plan would still be accepted now.">
          <TableToolbar aria-label="Saved plans">
            <TableToolbarContent>
              <Button kind="primary" size="lg" href="/plan" renderIcon={Add} onClick={(e: React.MouseEvent<HTMLElement>) => followLink(e, '/plan')}>
                Plan a move
              </Button>
            </TableToolbarContent>
          </TableToolbar>
          <div className="v2v-table-scroll">
            <Table aria-label="Saved plans" size="lg">
              <TableHead>
                <TableRow>
                  {['Machine', 'Source', 'New server', 'Subnet', 'Created', 'Created by', 'Actions'].map((h) => (
                    <TableHeader key={h}>{h === 'Actions' ? <span className="cds--visually-hidden">Actions</span> : h}</TableHeader>
                  ))}
                </TableRow>
              </TableHead>
              <TableBody>
                {plans.map((p) => (
                  <Fragment key={p.id}>
                    <TableRow>
                      <TableCell>{p.plan.vm.name}</TableCell>
                      <TableCell>{moveSourceLabel(p.plan.source)}</TableCell>
                      <TableCell>{p.plan.target.name}</TableCell>
                      <TableCell>{p.plan.target.subnet}</TableCell>
                      <TableCell className="v2v-nowrap">{formatShortTime(p.created)}</TableCell>
                      <TableCell>{p.createdBy}</TableCell>
                      <TableCell className="v2v-nowrap">
                        <Button kind="tertiary" size="sm" disabled={checked[p.id]?.kind === 'busy'} onClick={() => check(p)}>
                          Check again <span className="cds--visually-hidden">the plan for {p.plan.vm.name}</span>
                        </Button>{' '}
                        <Link href={`/plan?saved=${encodeURIComponent(p.id)}`}>
                          Open <span className="cds--visually-hidden">the plan for {p.plan.vm.name}</span>
                        </Link>
                      </TableCell>
                    </TableRow>
                    <Result c={checked[p.id]} />
                  </Fragment>
                ))}
              </TableBody>
            </Table>
          </div>
        </TableContainer>
      )}
    </div>
  );
}

function Result({ c }: { c: Checked | undefined }) {
  if (!c || c.kind === 'busy') return null;
  let body;
  if (c.kind === 'ok') {
    body = (
      <>
        <HelpNotice kind="info" title="No reason to refuse" subtitle="v2vd would accept this plan now." />
        {c.warnings.map((w, i) => (
          <HelpNotice key={`${w.code}-${i}`} kind="warning" title={w.message} subtitle={w.code} help={w.help} />
        ))}
      </>
    );
  } else if (c.error instanceof ApiError && c.error.refusals && c.error.refusals.length > 0) {
    body = c.error.refusals.map((r, i) => <HelpNotice key={`${r.code}-${i}`} kind="error" title={r.message} subtitle={r.code} help={r.help} />);
  } else {
    body = <ErrorNotice error={c.error} />;
  }
  return (
    <TableRow>
      <TableCell colSpan={7}>{body}</TableCell>
    </TableRow>
  );
}
