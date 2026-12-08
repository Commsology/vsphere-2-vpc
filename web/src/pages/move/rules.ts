// Which move buttons show, worked out from the facts the engine itself checks: the outcome's status, the failed step
// and the ledger. Error codes are not used, because only some paths put a given code in the outcome.
import type { LedgerEntry, MoveRecord } from '../../api';

const open = (e: LedgerEntry) => e.state === 'planned' || e.state === 'created' || e.state === 'tidy-failed';

/** A VBR publish whose answer was lost: the entry is open and holds no mount id, so v2vd cannot withdraw it. */
export const isLostPublish = (e: LedgerEntry) => e.type === 'vbr-publish' && !e.id && open(e);

/** A VBR publish v2vd could not withdraw although it holds the mount id: it is removed in VBR, not in VPC. */
export const isStuckPublish = (e: LedgerEntry) => e.type === 'vbr-publish' && !!e.id && open(e);

/** True when v2vd accepts "the publish was withdrawn in VBR" for the move (engine ClosePublish). */
export function publishOpen(rec: MoveRecord): boolean {
  return rec.outcome.status !== 'running' && (rec.ledger.entries ?? []).some(isLostPublish);
}

export const keptEntries = (rec: MoveRecord) => (rec.ledger.entries ?? []).filter((e) => e.state === 'kept');

/**
 * True when the engine's Release deletes what the move kept: the move fell back, or it is a Veeam move that failed its
 * confirm step (engine Release). Something must be kept; with nothing kept a release changes nothing.
 */
export function canRelease(rec: MoveRecord): boolean {
  return keptBills(rec) && keptEntries(rec).length > 0;
}

/**
 * True when what the move kept was left behind for diagnosis and still bills, rather than being a working server:
 * the same outcomes the engine's Release accepts kept resources from.
 */
export function keptBills(rec: MoveRecord): boolean {
  const { status, failedStep } = rec.outcome;
  return status === 'fell-back' || (rec.plan.source === 'veeam' && status === 'failed' && failedStep === '10-confirm');
}

/** True for a move onto a bare metal server. */
export const isBareMetalMove = (rec: MoveRecord) => rec.plan.target.kind === 'bare-metal';

/** The longest a failed server may be kept, in hours from its failure (v2vd's limit). */
export const maxKeepHours = 24;
