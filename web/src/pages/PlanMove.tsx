// Copied from veeam-vpc-restore@14e0e58 web/src/pages/Restore.tsx; changed: the five steps of a move (source and machine, network, proposed plan, review, start); /plan?saved=<id> opens a saved plan at Review; laid out as an IBM Cloud console create page, with the form on the left and a Summary panel on the right that holds Back and Next.
import { Button, InlineLoading, ProgressIndicator, ProgressStep } from '@carbon/react';
import { useEffect, useRef, useState } from 'react';
import { api } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import PageHeader from '../components/PageHeader';
import { useDocumentTitle } from '../title';
import { setWizard, useWizard } from '../wizard';
import { checkPlan, classicNotes, onceEach } from './plan/checkPlan';
import { newFlow, sourceName, sourceOfPlan, sourcesOf, whyBlocked, type Flow } from './plan/flow';
import Machine from './plan/Machine';
import Network from './plan/Network';
import Proposal from './plan/Proposal';
import Review from './plan/Review';
import Start from './plan/Start';

const steps = [
  { label: 'Source and machine', Page: Machine },
  { label: 'Network', Page: Network },
  { label: 'Proposed plan', Page: Proposal },
  { label: 'Review', Page: Review },
  { label: 'Start', Page: Start },
];

/** The id in /plan?saved=<id>, read once when the page opens. */
const savedIdInUrl = () => new URLSearchParams(window.location.search).get('saved');

export default function PlanMove() {
  const { flow, step } = useWizard();
  const [error, setError] = useState<unknown>(null);
  const [checkError, setCheckError] = useState<unknown>(null);
  const saved = useRef(savedIdInUrl());

  // the settings are read each time the page opens, so a kept wizard still has v2vd's current sources and defaults
  useEffect(() => {
    let live = true;
    api.settings().then(
      (settings) => {
        if (!live) return;
        const open = saved.current;
        setWizard((w) => {
          if (open) return w;
          const kept = w.flow && sourcesOf(settings).includes(w.flow.source) ? { ...w.flow, settings } : newFlow(settings);
          return { ...w, flow: kept };
        });
        if (open) void openSaved(open, settings);
      },
      (e) => live && setError(e),
    );
    return () => {
      live = false;
    };
  }, []);

  async function openSaved(id: string, settings: Flow['settings']) {
    try {
      const sp = await api.plan(id);
      const base = newFlow(settings, sourceOfPlan(sp.plan));
      setWizard(() => ({
        step: 3,
        flow: { ...base, region: sp.plan.target.region, tags: (sp.plan.target.tags ?? []).join(', '), plan: sp.plan, proposal: { warnings: onceEach(sp.warnings ?? []), refusals: [] }, savedNotes: classicNotes(sp.warnings), savedId: sp.id, savedJson: JSON.stringify(sp.plan), stale: true },
      }));
      // a reload must not load the saved plan again over the person's edits
      window.history.replaceState(null, '', '/plan');
    } catch (e) {
      setError(e);
    }
  }

  const update = (patch: Partial<Flow>) => setWizard((w) => (w.flow ? { ...w, flow: { ...w.flow, ...patch } } : w));
  const setStep = (s: number) => setWizard((w) => ({ ...w, step: s }));

  // an edit v2vd can check is checked again a moment after the last change, so refusals and warnings always belong to the plan on the page
  const plan = flow?.plan;
  const stale = flow?.stale;
  const notes = flow?.savedNotes;
  useEffect(() => {
    if (!plan || !stale) return;
    let live = true;
    setCheckError(null);
    const timer = setTimeout(() => {
      checkPlan(plan, notes).then(
        (proposal) => live && setWizard((w) => (w.flow && w.flow.plan === plan ? { ...w, flow: { ...w.flow, proposal, stale: false } } : w)),
        (e) => live && setCheckError(e),
      );
    }, 400);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [plan, stale, notes]);

  const reason = whyBlocked(flow, step);
  // a Next clicked while v2vd checks an edit goes on when the check passes, so the click straight after a change is not
  // lost; refusals still shown belong to the plan before the edit, so they do not block that click. A failed check is
  // not a check in progress: Next is disabled until it is tried again.
  const checking = !!flow?.plan && !!flow.stale && step >= 2 && step < 4 && checkError === null;
  // the step the waiting click was made on, or null; a click made on another step is dropped, so Back is never undone
  const [nextWaiting, setNextWaiting] = useState<number | null>(null);
  useEffect(() => {
    if (nextWaiting === null) return;
    if (nextWaiting !== step || checkError !== null) {
      setNextWaiting(null);
      return;
    }
    if (checking) return;
    setNextWaiting(null);
    if (reason === null) setStep(step + 1);
  }, [nextWaiting, checking, checkError, reason, step]);

  const { Page } = steps[step];
  const stepText = `Step ${step + 1} of ${steps.length}: ${steps[step].label}`;
  useDocumentTitle(`Plan a move – step ${step + 1} of ${steps.length}: ${steps[step].label}`);

  // when the step changes, focus moves to its heading and the change is announced; opening the page leaves focus alone
  const heading = useRef<HTMLHeadingElement>(null);
  const shownStep = useRef(step);
  const [announced, setAnnounced] = useState('');
  useEffect(() => {
    if (shownStep.current === step) return;
    shownStep.current = step;
    heading.current?.focus();
    setAnnounced(stepText);
  }, [step, stepText]);

  return (
    <>
      <PageHeader crumbs={[{ href: '/moves', label: 'Moves' }]} title="Plan a move" />
      <ProgressIndicator currentIndex={step} spaceEqually className="v2v-create-progress">
        {steps.map((s) => (
          <ProgressStep key={s.label} label={s.label} />
        ))}
      </ProgressIndicator>
      <div role="status" data-testid="announcement" className="cds--visually-hidden">
        {announced}
      </div>
      <div className="v2v-create">
        <div className="v2v-create-form">
          <h2 ref={heading} tabIndex={-1}>
            {steps[step].label}
          </h2>
          {error !== null && <ErrorNotice error={error} />}
          {flow === null && error === null && <InlineLoading description="Loading v2vd's settings" />}
          {flow && <Page flow={flow} update={update} />}
          {checkError !== null && (
            <>
              <ErrorNotice error={checkError} />
              <div>
                <Button kind="tertiary" size="md" onClick={() => update({ plan: flow?.plan && { ...flow.plan } })}>
                  Check the plan again
                </Button>
              </div>
            </>
          )}
        </div>
        <aside className="v2v-summary-panel" aria-label="Summary">
          <h2>Summary</h2>
          <div className="v2v-summary-panel-body">
            <PlanSummary flow={flow} />
          </div>
          <div className="v2v-summary-panel-foot">
            {step < steps.length - 1 && (
              <Button size="lg" disabled={(reason !== null && !checking) || nextWaiting !== null} aria-describedby="next-why" onClick={() => (checking ? setNextWaiting(step) : setStep(step + 1))}>
                Next
              </Button>
            )}
            {step > 0 && (
              <Button kind="secondary" size="lg" onClick={() => setStep(step - 1)}>
                Back
              </Button>
            )}
            {step < steps.length - 1 && (
              <p id="next-why" data-testid="next-why" className="v2v-why">
                {reason ?? ''}
              </p>
            )}
          </div>
        </aside>
      </div>
    </>
  );
}

/** What the move will make, as far as it is chosen: the plan once v2vd proposed it, the choices before that. */
function PlanSummary({ flow }: { flow: Flow | null }) {
  if (!flow) return <p>Nothing chosen yet.</p>;
  const plan = flow.plan;
  const rows: [string, string | undefined][] = plan
    ? [
        ['Source', sourceName[sourceOfPlan(plan)]],
        ['Machine', plan.vm.name],
        ['New server', plan.target.name],
        ['Profile', plan.target.profile],
        ['Subnet', plan.target.subnet],
        ['Mode', plan.mode],
        ['Disks', String(plan.disks.length)],
      ]
    : [
        ['Source', sourceName[flow.source]],
        ['Machine', flow.vmName],
        ['Region', flow.region],
        ['Subnet', flow.subnetName],
      ];
  const p = flow.proposal;
  if (p) {
    rows.push(['Refusals', String(p.refusals.length)], ['Warnings', String(p.warnings.length)]);
  }
  return (
    <dl>
      {rows.map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd>{v || 'Not chosen'}</dd>
        </div>
      ))}
    </dl>
  );
}
