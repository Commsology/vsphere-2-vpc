import { useEffect, useState } from 'react';
import { api, type SourceInfo } from './api';

export const kindLabels: Record<string, string> = { vcenter: 'vCenter', vbr: 'Veeam', hyperv: 'Hyper-V', ocpv: 'OpenShift Virtualization', classic: 'Classic' };

/** True when some kind has more than one source: only then do pages name the source. */
export const hasSeveral = (list: SourceInfo[]): boolean => {
  const n = new Map<string, number>();
  for (const s of list) n.set(s.kind, (n.get(s.kind) ?? 0) + 1);
  return [...n.values()].some((c) => c > 1);
};

/**
 * The sources v2vd has. A page that cannot read them is shown as for one source of each kind, so the sources list
 * is never a reason a page fails.
 */
export function useSources(): { sources: SourceInfo[]; several: boolean; loaded: boolean } {
  const [sources, setSources] = useState<SourceInfo[] | null>(null);
  useEffect(() => {
    let live = true;
    api.sources().then((s) => live && setSources(s), () => live && setSources([]));
    return () => {
      live = false;
    };
  }, []);
  return { sources: sources ?? [], several: hasSeveral(sources ?? []), loaded: sources !== null };
}
