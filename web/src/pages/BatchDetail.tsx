import { Button, InlineNotification, Loading, Modal, Table, TableBody, TableCell, TableContainer, TableHead, TableHeader, TableRow } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type BatchView } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import LoadError from '../components/LoadError';
import PageHeader from '../components/PageHeader';
import { Link } from '../router';
import { useSources } from '../sources';
import { useDocumentTitle } from '../title';
import { batchState } from './Batches';

const pollMs = 3000;

type Asking = 'switchover' | 'cancel' | null;

/** One batch: each entry's wave, VM, mode, move, state and the move's status, with Switch over and Cancel. */
export default function BatchDetail({ id }: { id: string }) {
  useDocumentTitle(`Batch ${id}`);
  const { several } = useSources();
  const [batch, setBatch] = useState<BatchView | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [reload, setReload] = useState(0);
  const [asking, setAsking] = useState<Asking>(null);
  const [actionError, setActionError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

  // read again every few seconds until the batch has ended
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const load = async () => {
      try {
        const b = await api.batch(id);
        if (!live) return;
        setBatch(b);
        setError(null);
        if (!b.finished) timer = setTimeout(load, pollMs);
      } catch (e) {
        if (live) setError(e);
      }
    };
    void load();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [id, reload]);

  async function send(what: 'switchover' | 'cancel') {
    setBusy(true);
    setActionError(null);
    try {
      setBatch(await (what === 'switchover' ? api.switchoverBatch(id) : api.cancelBatch(id)));
      setAsking(null);
      setReload((r) => r + 1);
    } catch (e) {
      setAsking(null);
      setActionError(e);
    } finally {
      setBusy(false);
    }
  }

  const crumbs = [{ href: '/batches', label: 'Batches' }];
  if (error !== null && !batch) {
    return (
      <>
        <PageHeader crumbs={crumbs} title={`Batch ${id}`} />
        <LoadError error={error} onRetry={() => setReload((r) => r + 1)} />
      </>
    );
  }
  if (!batch) {
    return (
      <>
        <PageHeader crumbs={crumbs} title={`Batch ${id}`} />
        <Loading description="Loading the batch" withOverlay={false} small />
      </>
    );
  }
  const hasWarm = batch.entries.some((e) => e.mode === 'warm');
  const open = !batch.finished && !batch.cancelled;
  return (
    <>
      <PageHeader crumbs={crumbs} title={`Batch ${batch.id}`} beside={<span>{batchState(batch)}</span>} />
      {error !== null && <ErrorNotice error={error} />}
      {actionError !== null && <ErrorNotice error={actionError} />}
      {batch.cancelled && <InlineNotification kind="info" lowContrast hideCloseButton title="The batch was cancelled." subtitle="Its running moves were cancelled and its waiting entries did not start." />}
      {batch.switchover && !batch.cancelled && (
        <InlineNotification kind="info" lowContrast hideCloseButton title="Switchover was requested." subtitle="v2vd switches the warm moves over wave by wave: the next wave's moves switch over when the earlier wave's have ended." />
      )}
      <div className="v2v-buttons">
        {open && hasWarm && !batch.switchover && (
          <Button kind="primary" size="md" onClick={() => setAsking('switchover')} disabled={busy}>
            Switch over
          </Button>
        )}
        {open && (
          <Button kind="danger--tertiary" size="md" onClick={() => setAsking('cancel')} disabled={busy}>
            Cancel batch
          </Button>
        )}
      </div>
      <TableContainer title="Entries" description="A cold move of a wave starts when the moves of the earlier waves have ended; a warm move starts at once and switches over wave by wave.">
        <div className="v2v-table-scroll">
          <Table aria-label="Entries of the batch" size="lg">
            <TableHead>
              <TableRow>
                {(several ? ['Wave', 'VM', 'Source name', 'Mode', 'Move', 'State', 'Status'] : ['Wave', 'VM', 'Mode', 'Move', 'State', 'Status']).map((h) => (
                  <TableHeader key={h}>{h}</TableHeader>
                ))}
              </TableRow>
            </TableHead>
            <TableBody>
              {batch.entries.map((e) => (
                <TableRow key={e.index}>
                  <TableCell>{e.wave}</TableCell>
                  <TableCell>{e.vm}</TableCell>
                  {several && <TableCell>{e.sourceName || 'before several sources'}</TableCell>}
                  <TableCell>{e.mode}</TableCell>
                  <TableCell>{e.moveID ? <Link href={`/moves/${encodeURIComponent(e.moveID)}`}>{e.moveID}</Link> : ''}</TableCell>
                  <TableCell>
                    {e.state}
                    {e.reason && <span className="v2v-sub">{e.reason}</span>}
                  </TableCell>
                  <TableCell>
                    {e.status}
                    {e.step && e.status === 'running' && <span className="v2v-sub">{e.step}</span>}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      </TableContainer>
      {asking === 'switchover' && (
        <Modal
          open
          modalHeading="Switch over the batch?"
          primaryButtonText="Switch over the batch"
          secondaryButtonText="Not yet"
          onRequestClose={() => setAsking(null)}
          onRequestSubmit={() => void send('switchover')}
        >
          Each warm move stops its VM and finishes, wave by wave. The VMs of the first wave stop now. This cannot be undone.
        </Modal>
      )}
      {asking === 'cancel' && (
        <Modal
          open
          danger
          modalHeading="Cancel the batch?"
          primaryButtonText="Cancel the batch"
          secondaryButtonText="Keep the batch running"
          onRequestClose={() => setAsking(null)}
          onRequestSubmit={() => void send('cancel')}
        >
          Every running move of the batch is cancelled and removes what it made, and the entries still waiting never start.
        </Modal>
      )}
    </>
  );
}
