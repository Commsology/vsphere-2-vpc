// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/Start.tsx; changed: a move starts with the plan's own mode and the id of the saved plan while the plan is unchanged, and an edited OVA plan goes with that id; a refusal lists each of its reasons once; no search for a running restore.
import { Button, InlineLoading } from '@carbon/react';
import { useState } from 'react';
import { api, ApiError, type StartRequest } from '../../api';
import ErrorNotice from '../../components/ErrorNotice';
import { navigate } from '../../router';
import { resetWizard } from '../../wizard';
import Summary from './Summary';
import type { StepProps } from './flow';
import { Refusals } from './Notices';

export default function Start({ flow }: StepProps) {
  const plan = flow.plan!;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const mode = plan.mode === 'warm' ? 'warm' : 'cold';

  async function start() {
    if (busy) return;
    setBusy(true);
    setError(null);
    // while the plan is as v2vd saved it, the move starts from the saved plan, so nothing the page does not know can be lost
    const unchanged = !!flow.savedId && JSON.stringify(plan) === flow.savedJson;
    // an edited OVA plan carries its link without the query, so it goes with the id of the plan it came from; v2vd puts
    // that plan's own link back and never reads any other plan
    const req: StartRequest = unchanged ? { mode, planId: flow.savedId } : plan.ova && flow.savedId ? { mode, plan, planId: flow.savedId } : { mode, plan };
    try {
      const rec = await api.startMove(req);
      resetWizard();
      navigate(`/moves/${encodeURIComponent(rec.id)}`);
    } catch (e) {
      setError(e);
      setBusy(false);
    }
  }

  return (
    <>
      <p>
        Move <strong>{plan.vm.name}</strong> to a new server <strong>{plan.target.name}</strong>. v2vd creates a temporary worker server, copies {plan.disks.length} disk
        {plan.disks.length === 1 ? '' : 's'}, and deletes the worker when it is done.
      </p>
      <p>
        Mode: {mode}. The mode is the plan&apos;s and cannot be changed here. To change it, go back to the plan step and propose the plan again.
      </p>
      <Summary flow={flow} />
      {error !== null &&
        (error instanceof ApiError && error.refusals && error.refusals.length > 0 ? <Refusals refusals={error.refusals} title="v2vd refused this plan" /> : <ErrorNotice error={error} />)}
      <Button onClick={() => void start()} disabled={busy}>
        Start move
      </Button>
      {busy && <InlineLoading description="Starting the move" />}
    </>
  );
}
