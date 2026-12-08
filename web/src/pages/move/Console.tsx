import { Button, InlineLoading, InlineNotification, Modal, Select, SelectItem } from '@carbon/react';
import { useRef, useState } from 'react';
import { api } from '../../api';
import ErrorNotice from '../../components/ErrorNotice';

type Which = 'target' | 'worker';
type Copy = 'saved' | 'live';
type Output = { text: string; saved: boolean };

/**
 * The serial console of the move's new server or its worker. It is read from IBM Cloud only when asked, never by
 * itself. Show console only listens. Wake console types a return into the server, so it asks first.
 */
export default function Console({ id, ended = false, bareMetal = false }: { id: string; ended?: boolean; bareMetal?: boolean }) {
  const [which, setWhich] = useState<Which>('target');
  // a move that ended without success may hold the console v2vd saved; its server may still exist and be read live too
  const [copy, setCopy] = useState<Copy>('saved');
  const offerSaved = ended && which === 'target';
  const bareMetalTarget = bareMetal && which === 'target';
  const [out, setOut] = useState<Output | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [loading, setLoading] = useState(false);
  const [asking, setAsking] = useState(false);
  const latest = useRef(0);

  async function read(wake: boolean) {
    setAsking(false);
    const mine = ++latest.current;
    setLoading(true);
    setError(null);
    setOut(null);
    try {
      // a bare metal server's console is read through its controller: while the move runs v2vd reads it live, and it takes no keys
      const o = wake ? await api.wakeConsole(id, which) : await api.console(id, which, offerSaved ? copy : bareMetalTarget ? 'live' : undefined);
      if (mine === latest.current) setOut(o);
    } catch (e) {
      if (mine === latest.current) setError(e);
    } finally {
      if (mine === latest.current) setLoading(false);
    }
  }

  const asked = out !== null || error !== null || loading;
  return (
    <section aria-label="Serial console" className="cds--tile v2v-tile">
      <h2>Serial console</h2>
      <p>
        v2vd reads the console from IBM Cloud when you ask, and shows the last 256 KiB. Show console only listens: it does not take the console from someone who has it open, and it types nothing into the
        server, so you see only what the server printed by itself. Wake console sends a return, so a login prompt prints.
        {bareMetalTarget && " A bare metal server's console is read through its controller and takes no keys from this page, so there is no Wake console for it."}
        {ended && ' For a move that ended without success, Read chooses between the copy v2vd kept from the failed confirm step and the console as it is now.'}
      </p>
      <div className="v2v-buttons v2v-console-controls">
        <Select id="console-server" labelText="Server" value={which} onChange={(e) => setWhich(e.target.value as Which)}>
          <SelectItem value="target" text="New server" />
          <SelectItem value="worker" text="Worker" />
        </Select>
        {offerSaved && (
          <Select id="console-copy" labelText="Read" value={copy} onChange={(e) => setCopy(e.target.value as Copy)}>
            <SelectItem value="saved" text="Saved copy" />
            <SelectItem value="live" text="Live console" />
          </Select>
        )}
        <Button kind="tertiary" size="md" disabled={loading} onClick={() => void read(false)}>
          {asked ? 'Refresh console' : 'Show console'}
        </Button>
        {!bareMetalTarget && (
          <Button kind="danger--tertiary" size="md" disabled={loading} onClick={() => setAsking(true)}>
            Wake console
          </Button>
        )}
      </div>
      {loading && <InlineLoading description="Reading the console" />}
      {error !== null && <ErrorNotice error={error} />}
      {out?.saved && (
        <InlineNotification
          kind="info"
          lowContrast
          hideCloseButton
          title="Saved copy"
          subtitle="This is the console output v2vd saved when the new server failed its confirm step, before the server was deleted or stopped. It is not read again."
        />
      )}
      {out !== null && (
        <pre data-testid="console-output" className="v2v-log" tabIndex={0} aria-label="Serial console output">
          {out.text === '' ? '(the console printed nothing)' : out.text}
        </pre>
      )}
      {asking && (
        <Modal
          open
          danger
          modalHeading="Wake the console?"
          primaryButtonText="Yes, send a return"
          secondaryButtonText="Not now"
          onRequestClose={() => setAsking(false)}
          onRequestSubmit={() => void read(true)}
        >
          <p>
            Wake console sends a return (the Enter key) to the console of the {which === 'target' ? 'new server' : 'worker'}, so a login prompt prints. Whatever runs on the console receives that keypress,
            such as a half-typed command or a boot menu. It does not take the console from someone who has it open.
          </p>
        </Modal>
      )}
    </section>
  );
}
