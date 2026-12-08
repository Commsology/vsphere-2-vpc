import { useState } from 'react';
import { api } from '../../api';
import { downloadBlob } from '../../download';

/** Downloads the export archive of the named moves, and keeps whether it is busy and what went wrong. */
export function useExport() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  async function run(ids: string[]) {
    setBusy(true);
    try {
      const { filename, blob } = await api.exportMoves(ids);
      downloadBlob(filename, blob);
      setError(null);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return { run, busy, error };
}
