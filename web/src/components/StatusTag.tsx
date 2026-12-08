// Copied from veeam-vpc-restore@14e0e58 web/src/components/StatusTag.tsx; changed: the status of a move is worked out from its record, with fell-back and cancelled; shown as an icon and text, as the IBM Cloud console shows a status.
import { CheckmarkFilled, ErrorFilled, InProgress, MisuseOutline, WarningAltFilled } from '@carbon/icons-react';
import type { CarbonIconType } from '@carbon/icons-react';
import type { MoveRecord } from '../api';

export type MoveStatus = 'running' | 'succeeded' | 'failed' | 'fell-back' | 'cancelled';

/** A cancelled move is a failed one whose error is move-cancelled: the record has no status of its own for it. */
export function statusOf(rec: MoveRecord): MoveStatus {
  const { status, errorCode } = rec.outcome;
  if (status === 'failed' && errorCode === 'move-cancelled') return 'cancelled';
  if (status === 'succeeded' || status === 'failed' || status === 'fell-back') return status;
  return 'running';
}

const icons: Record<MoveStatus, CarbonIconType> = {
  running: InProgress,
  succeeded: CheckmarkFilled,
  failed: ErrorFilled,
  'fell-back': WarningAltFilled,
  cancelled: MisuseOutline,
};

const labels: Record<MoveStatus, string> = {
  running: 'running',
  succeeded: 'succeeded',
  failed: 'failed',
  'fell-back': 'fell back',
  cancelled: 'cancelled',
};

export const isActive = (status: MoveStatus) => status === 'running';

/** The status as a 16 px icon and plain text; the icon is decoration, the text says the status. */
export default function StatusTag({ status }: { status: MoveStatus }) {
  const Icon = icons[status];
  return (
    <span className={`v2v-status v2v-status--${status}`}>
      <Icon size={16} aria-hidden="true" />
      <span>{labels[status]}</span>
    </span>
  );
}
