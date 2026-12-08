import { InlineNotification, MenuButton, MenuItem, MenuItemDivider, Modal } from '@carbon/react';
import { useRef, useState } from 'react';
import { api, type MoveRecord, type MoveView } from '../../api';
import ErrorNotice from '../../components/ErrorNotice';
import { statusOf } from '../../components/StatusTag';
import { isSet } from '../../format';
import { canRelease, keptEntries, publishOpen } from './rules';

type Kind = 'switchover' | 'cancel' | 'resume' | 'release' | 'publish-withdrawn';

const calls: Record<Kind, (id: string) => Promise<MoveRecord>> = {
  switchover: api.switchover,
  cancel: api.cancel,
  resume: api.resume,
  release: api.release,
  'publish-withdrawn': api.publishWithdrawn,
};

/** True once the move's confirm step has ended well: from then on a cancel of a cold or Veeam move cannot remove the new server. */
export function passedConfirm(rec: MoveRecord): boolean {
  return (rec.steps ?? []).some((s) => /-confirm$/.test(s.name) && isSet(s.end) && !s.error);
}

const isWarm = (rec: MoveRecord) => rec.plan.mode === 'warm';
const isVeeam = (rec: MoveRecord) => rec.plan.source === 'veeam';
const keptServerNote = 'The new server already passed its confirm step, so a cancel keeps the new server and the move finishes.';

/**
 * A cancel that v2vd receives while it runs the move, after the new server passed its confirm step, keeps the server
 * and the move finishes. A warm move that no process runs is tidied up by its resume, which falls back, so it keeps
 * the warm text.
 */
const cancelKeepsServer = (view: MoveView) => passedConfirm(view.record) && (!isWarm(view.record) || view.runHere);

function cancelText(view: MoveView): string {
  const rec = view.record;
  if (cancelKeepsServer(view)) return keptServerNote;
  if (isWarm(rec)) {
    return rec.warm?.stop
      ? 'The source VM has already been stopped. The cancel ends the move and removes what it made in VPC. Check the log afterwards for whether the source VM is running again.'
      : 'The cancel ends the move and removes what it made in VPC. It leaves the source VM running.';
  }
  return isVeeam(rec)
    ? 'The cancel removes everything the move made: the new server, its volumes and the restore point VBR presented.'
    : 'The cancel removes the new server, its volumes and everything else the move made in VPC, and removes the move\'s snapshot from the source VM. The source VM is not changed.';
}

/**
 * The move's actions, only those valid in its state. The menu goes at the right of the title line, as the console's
 * Actions menu does; the notices go under the title, and the confirm dialog opens over the page.
 */
export function useMoveActions(view: MoveView, refresh: () => Promise<void>, onExport: () => void, exporting: boolean) {
  const rec = view.record;
  const status = statusOf(rec);
  const [asking, setAsking] = useState<Kind | null>(null);
  const [busy, setBusy] = useState<Kind | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [after, setAfter] = useState('');
  const sending = useRef(false);

  const running = status === 'running';
  const show: Record<Kind, boolean> = {
    switchover: running && isWarm(rec),
    cancel: running,
    resume: running && !view.runHere && !!view.attention,
    release: canRelease(rec),
    'publish-withdrawn': publishOpen(rec),
  };

  async function send(kind: Kind) {
    setAsking(null);
    if (sending.current) return;
    sending.current = true;
    setBusy(kind);
    setError(null);
    setAfter('');
    try {
      await calls[kind](rec.id);
      if (kind === 'cancel' && cancelKeepsServer(view)) setAfter(keptServerNote);
    } catch (e) {
      setError(e);
    } finally {
      await refresh();
      sending.current = false;
      setBusy(null);
    }
  }

  const kept = keptEntries(rec);
  const dialogs: Record<Kind, { heading: string; yes: string; no: string; body: React.ReactNode; danger?: boolean }> = {
    switchover: {
      heading: 'Switch over now?',
      yes: 'Yes, switch over',
      no: 'Not yet',
      body: <p>Switchover stops the source VM {rec.plan.vm.name}, copies the last changes and starts the new server in VPC. The VM is stopped until the new server answers.</p>,
    },
    cancel: { heading: 'Cancel this move?', yes: 'Yes, cancel the move', no: 'Keep the move running', danger: true, body: <p>{cancelText(view)}</p> },
    resume: { heading: 'Resume this move?', yes: 'Yes, resume', no: 'Not now', body: <p>v2vd runs move {rec.id} again from the step where it stopped.</p> },
    release: {
      heading: 'Release what this move kept?',
      yes: 'Yes, release',
      no: 'Keep them',
      danger: true,
      body: (
        <>
          <p>Release deletes the resources the move kept for diagnosis. They bill until they are deleted. The source VM is not changed.</p>
          {kept.length > 0 ? (
            <ul>
              {kept.map((e) => (
                <li key={`${e.type}-${e.name}`}>{`${e.type} ${e.name}${e.id ? ` (${e.id})` : ''}`}</li>
              ))}
            </ul>
          ) : (
            <p>The ledger holds nothing in the state kept.</p>
          )}
        </>
      ),
    },
    'publish-withdrawn': {
      heading: 'Was the publish withdrawn in VBR?',
      yes: 'Yes, it was withdrawn',
      no: 'Not yet',
      body: <p>Answer yes only after you unpublished this move's restore point in VBR. v2vd then records it and finishes the tidy-up.</p>,
    },
  };
  const labels: Record<Kind, string> = {
    switchover: 'Switchover',
    cancel: 'Cancel move',
    resume: 'Resume',
    release: 'Release',
    'publish-withdrawn': 'The publish was withdrawn in VBR',
  };
  const kinds = (Object.keys(show) as Kind[]).filter((k) => show[k]);
  const d = asking ? dialogs[asking] : null;

  const menu = (
    <MenuButton label="Actions..." kind="tertiary" size="lg" menuAlignment="bottom-end" className="v2v-actions-menu" disabled={busy !== null}>
      {kinds.map((k) => (
        <MenuItem key={k} label={labels[k]} kind={k === 'cancel' || k === 'release' ? 'danger' : 'default'} onClick={() => setAsking(k)} />
      ))}
      {kinds.length > 0 && <MenuItemDivider />}
      <MenuItem label="Export" disabled={exporting} onClick={onExport} />
    </MenuButton>
  );
  const notices = (
    <>
      {error !== null && <ErrorNotice error={error} />}
      {after && <InlineNotification kind="info" lowContrast hideCloseButton title="The move carries on" subtitle={after} />}
    </>
  );
  const dialog = asking && d && (
    <Modal
      open
      danger={d.danger}
      modalHeading={d.heading}
      primaryButtonText={d.yes}
      secondaryButtonText={d.no}
      onRequestClose={() => setAsking(null)}
      onRequestSubmit={() => void send(asking)}
    >
      {d.body}
    </Modal>
  );
  return { menu, notices, dialog };
}
