// Copied from veeam-vpc-restore@14e0e58 web/src/pages/RestoreDetail.tsx; changed: a move's record, with passes, stop times, switchover, resume, release and a withdrawn publish; the stream reconnects only after the session is checked; the ledger comes with the record; Release and the withdrawn publish show from the ledger and the outcome; the serial console panel and Export; laid out as an IBM Cloud console details page, with the actions in an Actions menu and the sections in tabs.
import { Button, InlineLoading, InlineNotification, Tab, TabList, TabPanel, TabPanels, Table, TableBody, TableCell, TableHead, TableHeader, TableRow, Tabs } from '@carbon/react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, ApiError, reportSignedOut, type MoveRecord, type MoveView } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import HelpLink from '../components/HelpLink';
import HelpNotice from '../components/HelpNotice';
import LoadError from '../components/LoadError';
import StatusTag, { isActive, statusOf } from '../components/StatusTag';
import { formatDuration, formatTime, isSet, moveSourceLabel } from '../format';
import PageHeader from '../components/PageHeader';
import { Link } from '../router';
import { useDocumentTitle } from '../title';
import { useMoveActions } from './move/Actions';
import Console from './move/Console';
import KeptServer, { BillNote } from './move/KeptServer';
import { useExport } from './move/useExport';
import Facts, { FactsTile, sourceFacts } from './move/Facts';
import Ledger, { describeEntries, isLeftover } from './move/Ledger';
import Passes from './move/Passes';
import { canRelease, isBareMetalMove, isStuckPublish, keptBills, keptEntries, publishOpen } from './move/rules';

const reconnectMs = 2000;
// while a move runs, the clock moves every second and the move is read again this often
const refreshMs = 5000;

/** The line under the title: only the parts that are known, each ending in one full stop. */
function summary(rec: MoveRecord, now: Date): string {
  const parts = [`${rec.plan.mode === 'warm' ? 'Warm' : 'Cold'} move from ${moveSourceLabel(rec.plan.source)}`];
  if (isSet(rec.started)) parts.push(`Started ${formatTime(rec.started)}${rec.startedBy ? ` by ${rec.startedBy}` : ''}`);
  const took = formatDuration(rec.started, rec.ended, now);
  if (took) parts.push(took);
  if (rec.outcome.targetIp) parts.push(`The new server is at ${rec.outcome.targetIp}`);
  return parts.join('. ') + '.';
}

/** The "what to do next" sentence of a failed or fell-back move, from its ledger and outcome, and the code of its help entry. */
function nextStep(rec: MoveRecord): string {
  const entries = rec.ledger.entries ?? [];
  const leftovers = entries.filter(isLeftover);
  const code = rec.outcome.errorCode ?? '';
  const vpcPart = leftovers.length > 0 ? ` Also delete by hand in VPC what the move left behind, which still bills: ${describeEntries(leftovers)}.` : '';
  const stuck = entries.filter(isStuckPublish);
  const vbrPart = stuck.length > 0 ? ` VBR still presents this move's restore point: unpublish ${stuck.map((e) => `mount ${e.id}`).join(', ')} in VBR.` : '';
  if (publishOpen(rec)) {
    return `What to do next: VBR may still present a restore point for this move, because v2vd lost VBR's answer to the publish. In VBR, find the publish session for this move and unpublish it in VBR, then choose "The publish was withdrawn in VBR" in the Actions menu so v2vd finishes the tidy-up.${vpcPart}`;
  }
  if (leftovers.length > 0) {
    return `What to do next: delete by hand in VPC what the move left behind (these resources are still in your account and still bill: ${describeEntries(leftovers)}). Delete by hand each resource the table marks as not deleted.${vbrPart} Then start the move again if you still need it.`;
  }
  if (stuck.length > 0) return `What to do next:${vbrPart} Then start the move again if you still need it.`;
  if (code === 'tidy-failed') {
    return 'What to do next: the Resources tab lists what is still in your account. Delete by hand in VPC each resource the table marks as not deleted, then start the move again if you still need it.';
  }
  if (code === 'move-cancelled' && statusOf(rec) === 'cancelled') return 'What to do next: nothing. The move was cancelled and tidied up. Nothing is left behind. Start a new move if you still need it.';
  if (canRelease(rec)) {
    const kept = `These resources were kept for diagnosis and still bill until they are deleted: ${describeEntries(keptEntries(rec))}.`;
    if (rec.outcome.status === 'fell-back') {
      return `What to do next: the move fell back to the source VM. Read the Log tab to see why. ${kept} Release deletes them; use it when you have what you need. Then start the move again if you still need it.`;
    }
    return `What to do next: the new server did not pass its confirm step, so it was stopped and kept with its volumes. Read the Log tab to see why, and the Console tab, which shows the console output v2vd saved if it could read the console. ${kept} Release deletes them; use it when you have what you need. Then start the move again if you still need it.`;
  }
  if (statusOf(rec) === 'fell-back') return 'What to do next: the move fell back to the source VM. Read the Log tab to see why, then start the move again if you still need it.';
  return 'What to do next: read the Log tab, then start the move again.';
}

/** The help entry of the outcome: a lost publish is explained by vbr-publish-unknown, whatever step's code the outcome holds. */
function helpCode(rec: MoveRecord): string | undefined {
  if (publishOpen(rec)) return 'vbr-publish-unknown';
  return rec.outcome.errorCode || undefined;
}

export default function MoveDetail({ id }: { id: string }) {
  const [view, setView] = useState<MoveView | null>(null);
  const [lines, setLines] = useState<string[]>([]);
  const [error, setError] = useState<unknown>(null);
  const [logError, setLogError] = useState<unknown>(null);
  const [lostAt, setLostAt] = useState<Date | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [now, setNow] = useState(() => new Date());
  const [tab, setTab] = useState(0);
  const replaceLog = useRef(true);
  const loadedFinished = useRef(false);

  const refresh = useCallback(async () => {
    try {
      setView(await api.move(id));
    } catch (e) {
      // a read that fails while the page already shows the move leaves what it shows; the next read tries again
      setView((v) => {
        if (v === null) setError(e);
        return v;
      });
    }
  }, [id]);

  const loadLog = useCallback(() => {
    setLogError(null);
    api.log(id).then((t) => setLines(t.split('\n').filter((l) => l !== '')), setLogError);
  }, [id]);

  useEffect(() => {
    let live = true;
    let es: EventSource | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;

    const reconnect = () => {
      retry = setTimeout(async () => {
        if (!live) return;
        try {
          // the stream of a signed-out or expired session closes with no end event, so the session says why
          await api.whoAmI();
        } catch (e) {
          if (!live) return;
          if (e instanceof ApiError && e.status === 401) return reportSignedOut();
          return reconnect();
        }
        if (live) open();
      }, reconnectMs);
    };

    const open = () => {
      // v2vd sends the log so far when a stream opens: the first line replaces what is shown
      replaceLog.current = true;
      es = new EventSource(api.eventsUrl(id));
      es.addEventListener('record', (e) => {
        setLostAt(null);
        const rec: MoveRecord = JSON.parse((e as MessageEvent).data);
        setView((v) => (v ? { ...v, record: rec } : v));
      });
      es.addEventListener('log', (e) => {
        setLostAt(null);
        const line: string = JSON.parse((e as MessageEvent).data);
        if (replaceLog.current) {
          replaceLog.current = false;
          setLines([line]);
        } else setLines((l) => [...l, line]);
      });
      es.addEventListener('end', (e) => {
        es?.close();
        const rec: MoveRecord = JSON.parse((e as MessageEvent).data);
        setView((v) => (v ? { ...v, record: rec } : v));
        void refresh();
      });
      es.onerror = () => {
        es?.close();
        if (!live) return;
        const at = new Date();
        setLostAt((was) => was ?? at);
        setNow((n) => (n > at ? n : at));
        reconnect();
      };
    };

    api.move(id).then(
      (v) => {
        if (!live) return;
        setView(v);
        if (isActive(statusOf(v.record))) open();
        else if (!loadedFinished.current) {
          loadedFinished.current = true;
          loadLog();
        }
      },
      (e) => live && setError(e),
    );
    return () => {
      live = false;
      clearTimeout(retry);
      es?.close();
    };
  }, [id, refresh, loadLog, attempt]);

  const rec = view?.record ?? null;
  useDocumentTitle(rec ? `Move ${rec.id} (${rec.plan.vm.name})` : `Move ${id}`);

  const status = rec ? statusOf(rec) : null;
  const running = status !== null && isActive(status);
  const exporter = useExport();

  // Only the status line is live. The log streams in too fast to read aloud, so it is not announced.
  const [polite, setPolite] = useState('');
  const seen = useRef<string | null>(null);
  useEffect(() => {
    if (status === null) return;
    const before = seen.current;
    seen.current = status;
    if (before !== null && before !== status) setPolite(`Move ${id} ${status}.`);
  }, [status, id]);

  useEffect(() => {
    if (!running) return;
    // while contact is lost the clock stands still, so it does not show time the page cannot vouch for
    const tick = lostAt === null ? setInterval(() => setNow(new Date()), 1000) : undefined;
    const poll = setInterval(() => void refresh(), refreshMs);
    return () => {
      clearInterval(tick);
      clearInterval(poll);
    };
  }, [running, lostAt, refresh]);

  if (error !== null) {
    return (
      <>
        <ErrorNotice error={error} />
        <p>
          <Button
            kind="tertiary"
            size="md"
            onClick={() => {
              setError(null);
              setAttempt((a) => a + 1);
            }}
          >
            Retry
          </Button>{' '}
          <Link href="/moves">Back to all moves</Link>
        </p>
      </>
    );
  }
  if (view === null || rec === null || status === null) return <InlineLoading description="Loading the move" />;

  return <Loaded view={view} rec={rec} status={status} running={running} now={now} lostAt={lostAt} polite={polite} lines={lines} logError={logError} loadLog={loadLog} refresh={refresh} tab={tab} setTab={setTab} exporter={exporter} />;
}

interface LoadedProps {
  view: MoveView;
  rec: MoveRecord;
  status: ReturnType<typeof statusOf>;
  running: boolean;
  now: Date;
  lostAt: Date | null;
  polite: string;
  lines: string[];
  logError: unknown;
  loadLog: () => void;
  refresh: () => Promise<void>;
  tab: number;
  setTab: (n: number) => void;
  exporter: ReturnType<typeof useExport>;
}

/** The page of a move once its record is read: the title line with the Actions menu, the notices that belong to every tab, then the tabs. */
function Loaded({ view, rec, status, running, now, lostAt, polite, lines, logError, loadLog, refresh, tab, setTab, exporter }: LoadedProps) {
  const actions = useMoveActions(view, refresh, () => void exporter.run([rec.id]), exporter.busy);
  const cancelled = status === 'cancelled';
  const failedOrFellBack = status === 'failed' || status === 'fell-back' || cancelled;
  const entries = rec.ledger.entries ?? [];
  const warnings = rec.warnings ?? [];
  const warm = rec.plan.mode === 'warm';
  const tabs = ['Overview', ...(warm ? ['Passes'] : []), 'Console', 'Log', 'Resources', `Warnings (${warnings.length})`];
  const logTab = tabs.indexOf('Log');
  // See the log opens the Log tab, then moves focus to the log once its panel shows, as the old jump to #move-log did
  const focusLog = useRef(false);
  useEffect(() => {
    if (tab === logTab && focusLog.current) {
      focusLog.current = false;
      document.getElementById('move-log')?.focus();
    }
  }, [tab, logTab]);
  return (
    <>
      <div role="status" data-testid="announcement" className="cds--visually-hidden">
        {polite}
      </div>
      <PageHeader crumbs={[{ href: '/moves', label: 'Moves' }]} title={rec.plan.vm.name} beside={<StatusTag status={status} />} end={actions.menu} />
      <p className="v2v-lede v2v-page-lede">{summary(rec, now)}</p>
      <div className="v2v-banner">
        {lostAt !== null && running && (
          <InlineNotification
            kind="warning"
            lowContrast
            hideCloseButton
            title="Lost contact with v2vd"
            subtitle={`since ${lostAt.toLocaleTimeString()}. The status, steps, log and clock show what the page last heard, and the clock is stopped. The page checks your sign-in and keeps trying, and updates by itself when contact returns.`}
          />
        )}
        {view.attention && running && <HelpNotice kind="warning" title={view.attention.message} subtitle="The move is not running. Choose Resume in the Actions menu to run it again." help={view.attention.help} />}
        {actions.notices}
        {exporter.error !== null && <ErrorNotice error={exporter.error} />}
        {failedOrFellBack && (
          <HelpNotice
            kind={status === 'fell-back' ? 'warning' : cancelled ? 'info' : 'error'}
            title={rec.outcome.error ?? (status === 'fell-back' ? 'The move fell back to the source VM' : 'The move failed')}
            subtitle={`${rec.outcome.failedStep ? `It stopped at the step "${rec.outcome.failedStep}". ` : ''}${nextStep(rec)}`}
            help={helpCode(rec) ? `/docs/reference/errors/#${helpCode(rec)}` : undefined}
          />
        )}
        {failedOrFellBack && !cancelled && (
          <p>
            <a
              href="#move-log"
              onClick={(e) => {
                e.preventDefault();
                if (tab === logTab) document.getElementById('move-log')?.focus();
                else {
                  focusLog.current = true;
                  setTab(logTab);
                }
              }}
            >
              See the log
            </a>
          </p>
        )}
      </div>
      {actions.dialog}

      <Tabs selectedIndex={tab} onChange={({ selectedIndex }: { selectedIndex: number }) => setTab(selectedIndex)}>
        <TabList aria-label="Sections of the move" className="v2v-tabs">
          {tabs.map((t) => (
            <Tab key={t}>{t}</Tab>
          ))}
        </TabList>
        <TabPanels>
          <TabPanel className="v2v-tab-panel">
            <div className="v2v-detail-grid">
              <div className="v2v-detail-main">
                <Facts rec={rec} />
                {isBareMetalMove(rec) && <BillNote rec={rec} bill={view.bareMetalBill} />}
                <KeptServer rec={rec} refresh={refresh} />
                <section aria-label="Steps" className="cds--tile v2v-tile">
                  <h2>Steps</h2>
                  <Table aria-label="Steps">
                    <TableHead>
                      <TableRow>
                        <TableHeader>Step</TableHeader>
                        <TableHeader>Status</TableHeader>
                        <TableHeader>Start</TableHeader>
                        <TableHeader>End</TableHeader>
                        <TableHeader>Time</TableHeader>
                      </TableRow>
                    </TableHead>
                    <TableBody>
                      {(rec.steps ?? []).map((s) => (
                        <TableRow key={s.name + s.start}>
                          <TableCell>{s.name}</TableCell>
                          <TableCell>
                            {s.error ? (cancelled ? 'cancelled' : `failed: ${s.error}`) : isSet(s.end) ? 'done' : 'running'}
                            {s.error && !cancelled && rec.outcome.errorCode && (
                              <>
                                {' '}
                                <HelpLink href={`/docs/reference/errors/#${rec.outcome.errorCode}`} />
                              </>
                            )}
                          </TableCell>
                          <TableCell>{formatTime(s.start)}</TableCell>
                          <TableCell>{formatTime(s.end)}</TableCell>
                          <TableCell>{formatDuration(s.start, s.end, now)}</TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                </section>
              </div>
              <div className="v2v-detail-side">
                <FactsTile title="Source" rows={sourceFacts(rec)} />
                <section aria-label="What do you want to do next?" className="cds--tile v2v-tile">
                  <h3>What do you want to do next?</h3>
                  <ul className="v2v-tile-links">
                    <li>
                      <Link href="/plan">Plan another move</Link>
                    </li>
                    <li>
                      <Link href="/moves">See all moves</Link>
                    </li>
                  </ul>
                </section>
              </div>
            </div>
          </TabPanel>
          {/* false would still take an index in Carbon's tab panels; an empty list takes none */}
          {warm ? (
            <TabPanel className="v2v-tab-panel">
              <Passes view={view} now={now} />
            </TabPanel>
          ) : []}
          <TabPanel className="v2v-tab-panel">
            <Console id={rec.id} ended={status === 'failed' || status === 'fell-back' || status === 'cancelled'} bareMetal={isBareMetalMove(rec)} />
          </TabPanel>
          <TabPanel className="v2v-tab-panel">
            <section aria-label="Log" className="cds--tile v2v-tile">
              <h2>Log</h2>
              {logError !== null && <LoadError error={logError} onRetry={loadLog} label="Retry the log" />}
              <pre id="move-log" data-testid="move-log" className="v2v-log" tabIndex={0} aria-label="Move log">
                {lines.join('\n')}
              </pre>
            </section>
          </TabPanel>
          <TabPanel className="v2v-tab-panel">
            <Ledger entries={entries} active={running} keptBills={keptBills(rec)} />
          </TabPanel>
          <TabPanel className="v2v-tab-panel">
            <section aria-label="Warnings" className="cds--tile v2v-tile">
              <h2>Warnings</h2>
              {warnings.length === 0 ? (
                <p>v2vd gave no warnings for this move.</p>
              ) : (
                <div className="v2v-notice-list">
                  {warnings.map((w) => (
                    <HelpNotice key={w} kind="warning" title="Warning" subtitle={w} />
                  ))}
                </div>
              )}
            </section>
          </TabPanel>
        </TabPanels>
      </Tabs>
    </>
  );
}
