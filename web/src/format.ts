// Copied from veeam-vpc-restore@14e0e58 web/src/format.ts; changed: no neverStarted (a move has no queue).
/** v2vd writes a time that was never set as Go's zero time, the year 1. That is "no time". */
export function isSet(iso: string | undefined): iso is string {
  return !!iso && !iso.startsWith('0001-');
}

export function formatTime(iso: string | undefined): string {
  if (!isSet(iso)) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString();
}

const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

/** "21 Nov, 18:22": short enough to stay on one line in a table. */
export function formatShortTime(iso: string | undefined): string {
  if (!isSet(iso)) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getDate()} ${months[d.getMonth()]}, ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** "1 h 02 min 03 s" between two times; an open end counts up to `now`. */
export function formatDuration(start: string | undefined, end: string | undefined, now: Date = new Date()): string {
  if (!isSet(start)) return '';
  const from = new Date(start).getTime();
  const to = isSet(end) ? new Date(end).getTime() : now.getTime();
  if (Number.isNaN(from) || Number.isNaN(to) || to < from) return '';
  const s = Math.round((to - from) / 1000);
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const parts = [];
  if (h > 0) parts.push(`${h} h`);
  if (h > 0 || m > 0) parts.push(`${String(m).padStart(h > 0 ? 2 : 1, '0')} min`);
  parts.push(`${String(s % 60).padStart(h > 0 || m > 0 ? 2 : 1, '0')} s`);
  return parts.join(' ');
}

export function gib(bytes: number): string {
  return `${(bytes / 2 ** 30).toFixed(1)} GiB`;
}

const moveSourceLabels: Record<string, string> = { vsphere: 'vSphere', veeam: 'Veeam', ova: 'OVA file', hyperv: 'Hyper-V', ocpv: 'OpenShift Virtualization' };

/** The source of a move as the page says it. A plan with no source is a vSphere plan; an unknown source is shown as it is. */
export const moveSourceLabel = (source: string | undefined): string => (!source ? 'vSphere' : (moveSourceLabels[source] ?? source));
