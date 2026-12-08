import { Button, Loading, Table, TableBody, TableCell, TableContainer, TableHead, TableHeader, TableRow, TableToolbar, TableToolbarContent } from '@carbon/react';
import { Add } from '@carbon/icons-react';
import { useEffect, useState } from 'react';
import { api, type BatchView } from '../api';
import LoadError from '../components/LoadError';
import PageHeader from '../components/PageHeader';
import { formatShortTime } from '../format';
import { followLink, Link } from '../router';
import { useDocumentTitle } from '../title';

const pollMs = 3000;

/** What a batch is doing, in one word. */
export function batchState(b: BatchView): string {
  if (b.cancelled) return 'cancelled';
  return b.finished ? 'finished' : 'running';
}

/** The batches v2vd runs, newest first. The list is read again every few seconds while a batch is running. */
export default function Batches() {
  useDocumentTitle('Batches');
  const [batches, setBatches] = useState<BatchView[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const load = async () => {
      try {
        const list = await api.batches();
        if (!live) return;
        setBatches([...list].sort((a, b) => b.created.localeCompare(a.created)));
        setError(null);
        if (list.some((b) => !b.finished && !b.cancelled)) timer = setTimeout(load, pollMs);
      } catch (e) {
        if (live) setError(e);
      }
    };
    void load();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [attempt]);

  if (error !== null || !batches) {
    return (
      <div className="v2v-list">
        <PageHeader title="Batches" />
        {error !== null ? <LoadError error={error} onRetry={() => setAttempt(attempt + 1)} /> : <Loading description="Loading the batches" withOverlay={false} small />}
      </div>
    );
  }
  return (
    <div className="v2v-list">
      <PageHeader title="Batches" />
      {batches.length === 0 ? (
        <p>
          <strong>No batches yet</strong>. <Link href="/batches/new">Start a batch</Link> to move several VMs in waves.
        </p>
      ) : (
        <TableContainer description="Newest first.">
          <TableToolbar aria-label="Batches">
            <TableToolbarContent>
              <Button kind="primary" size="lg" href="/batches/new" renderIcon={Add} onClick={(e: React.MouseEvent<HTMLElement>) => followLink(e, '/batches/new')}>
                Start a batch
              </Button>
            </TableToolbarContent>
          </TableToolbar>
          <div className="v2v-table-scroll">
            <Table aria-label="Batches" size="lg">
              <TableHead>
                <TableRow>
                  {['Batch', 'State', 'Entries', 'Started', 'Started by'].map((h) => (
                    <TableHeader key={h}>{h}</TableHeader>
                  ))}
                </TableRow>
              </TableHead>
              <TableBody>
                {batches.map((b) => (
                  <TableRow key={b.id}>
                    <TableCell>
                      <Link href={`/batches/${encodeURIComponent(b.id)}`}>{b.id}</Link>
                    </TableCell>
                    <TableCell>{batchState(b)}</TableCell>
                    <TableCell>{b.entries.length}</TableCell>
                    <TableCell className="v2v-nowrap">{formatShortTime(b.created)}</TableCell>
                    <TableCell>{b.startedBy}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        </TableContainer>
      )}
    </div>
  );
}
