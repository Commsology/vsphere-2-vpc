// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/checkPlan.ts; changed: v2vd's POST /plans/check takes the plan as it is and answers the warnings, or a 422 with every refusal.
import { api, ApiError, type HelpMessage, type Plan } from '../../api';
import { refusalsOfError, type Proposal } from './flow';

/** Each warning once, by its code and message, in the order given. */
export function onceEach(warnings: HelpMessage[]): HelpMessage[] {
  const seen = new Set<string>();
  return warnings.filter((w) => {
    const key = `${w.code}\n${w.message}`;
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

/** The notes taken from a Classic server when the plan was proposed: only those can be kept from a saved plan. */
export const classicNotes = (warnings: HelpMessage[] | undefined): HelpMessage[] => (warnings ?? []).filter((w) => w.code.startsWith('note-classic-'));

/**
 * Asks v2vd to check a plan as it stands now. The plan goes as it is, with every field it holds. A refused plan is an
 * answer, not a failure: it comes back as refusals. Any other failure is thrown.
 */
export async function checkPlan(plan: Plan, notes: HelpMessage[] = []): Promise<Proposal> {
  try {
    const { warnings } = await api.checkPlan(plan);
    return { warnings: onceEach([...(warnings ?? []), ...notes]), refusals: [] };
  } catch (e) {
    if (e instanceof ApiError && e.status === 422) return { warnings: [], refusals: refusalsOfError(e) };
    throw e;
  }
}
