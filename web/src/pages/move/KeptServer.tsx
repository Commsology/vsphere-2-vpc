import { Button, InlineNotification, Modal, TextInput } from '@carbon/react';
import { useState } from 'react';
import { api, type BareMetalBill, type MoveRecord } from '../../api';
import ErrorNotice from '../../components/ErrorNotice';
import { formatTime, isSet } from '../../format';
import { isBareMetalMove, maxKeepHours } from './rules';

/** What the bill of a bare metal server is: the rule, and the server-hours and estimated cost v2vd worked out. The bill is IBM's. */
export function BillNote({ rec, bill }: { rec: MoveRecord; bill?: BareMetalBill }) {
  const b = rec.bareMetal ?? {};
  const ended = isSet(b.deleted);
  const price = bill?.hourlyKnown ? bill.hourlyUsd : null;
  if (b.reused) {
    return (
      <section aria-label="Billing" className="cds--tile v2v-tile">
        <h2>Billing</h2>
        <p>
          This move reused a server that already exists. It already exists and bills whether or not this move runs, so this move adds no server-hours of its own, and v2vd never deletes it.
        </p>
      </section>
    );
  }
  return (
    <section aria-label="Billing" className="cds--tile v2v-tile">
      <h2>Billing</h2>
      <p>
        A bare metal server bills by the hour from the order until it is deleted, stopped or not.
        {ended && ` It was deleted at ${formatTime(b.deleted)}, so the bill ended then.`}
      </p>
      {!isSet(b.ordered) ? (
        <p>The server has not been ordered yet.</p>
      ) : bill ? (
        <p>
          {bill.serverHours.toFixed(1)} server-hours{ended ? '' : ' so far'}. {ended ? 'Estimated cost' : 'Estimated cost so far'}: {price === null ? 'unknown' : `USD ${bill.estimatedUsd.toFixed(2)}`}. Hourly price:{' '}
          {price === null ? 'unknown' : `USD ${price.toFixed(2)} an hour`}, as the catalog gave it when the move started. This is an estimate; the bill is IBM's.
        </p>
      ) : null}
    </section>
  );
}

/** The most hours from now a kept server may still be kept: 24 hours from its failure. */
function mostHours(b: NonNullable<MoveRecord['bareMetal']>, now: Date): number {
  if (!isSet(b.failedAt)) return maxKeepHours;
  return Math.max(0, Math.floor((new Date(b.failedAt).getTime() + maxKeepHours * 3600_000 - now.getTime()) / 3600_000));
}

/**
 * A failed bare metal server that v2vd stopped and keeps for diagnosis: when v2vd deletes it, and the two things a person
 * may do before then. Both ask first.
 */
export default function KeptServer({ rec, refresh }: { rec: MoveRecord; refresh: () => Promise<void> }) {
  const [asking, setAsking] = useState<'release' | 'keep' | null>(null);
  const [hours, setHours] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const b = rec.bareMetal;
  if (!isBareMetalMove(rec) || !b || !isSet(b.deleteAt)) return null;
  const most = mostHours(b, new Date());

  async function run(call: () => Promise<unknown>) {
    setAsking(null);
    setBusy(true);
    setError(null);
    try {
      await call();
    } catch (e) {
      setError(e);
    } finally {
      await refresh();
      setBusy(false);
    }
  }

  return (
    <section aria-label="Kept server" className="cds--tile v2v-tile">
      <h2>Kept server</h2>
      <p>
        The new server failed, so v2vd stopped it{isSet(b.failedAt) ? ` at ${formatTime(b.failedAt)}` : ''} and kept it for diagnosis. Deleted by v2vd at <strong>{formatTime(b.deleteAt)}</strong>. It bills until it is
        deleted.
      </p>
      {error !== null && <ErrorNotice error={error} />}
      <div className="v2v-buttons">
        <Button kind="danger--tertiary" size="md" disabled={busy} onClick={() => setAsking('release')}>
          Release
        </Button>
        <Button kind="tertiary" size="md" disabled={busy || most < 1} onClick={() => { setHours(''); setAsking('keep'); }}>
          Keep longer
        </Button>
      </div>
      {most < 1 && <InlineNotification kind="info" lowContrast hideCloseButton title="Keep longer is not possible" subtitle={`A server is kept at most ${maxKeepHours} hours from its failure, and that time is almost used.`} />}
      {asking === 'release' && (
        <Modal
          open
          danger
          modalHeading="Delete the kept server now?"
          primaryButtonText="Yes, delete the server now"
          secondaryButtonText="Keep it"
          onRequestClose={() => setAsking(null)}
          onRequestSubmit={() => void run(() => api.release(rec.id))}
        >
          <p>Release deletes the stopped bare metal server and what else the move kept. You cannot start the server again afterwards. The bill for the server ends when it is deleted. The source VM is not changed.</p>
        </Modal>
      )}
      {asking === 'keep' && (
        <Modal
          open
          modalHeading="Keep the server longer?"
          primaryButtonText="Yes, keep it"
          secondaryButtonText="Not now"
          primaryButtonDisabled={!(parseInt(hours, 10) >= 1)}
          onRequestClose={() => setAsking(null)}
          onRequestSubmit={() => void run(() => api.keep(rec.id, parseInt(hours, 10)))}
        >
          <p>
            v2vd then deletes the server this many hours from now instead. A server is kept at most {maxKeepHours} hours from its failure, so at most {most} more {most === 1 ? 'hour' : 'hours'} now. The server bills
            until it is deleted.
          </p>
          <TextInput id="keep-hours" type="number" labelText="Hours from now" value={hours} onChange={(e) => setHours(e.target.value)} />
        </Modal>
      )}
    </section>
  );
}
