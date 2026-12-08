import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import App from '../App';
import { setCsrf, type LedgerEntry, type MoveRecord, type MoveView } from '../api';
import { FakeEventSource, installFakeApi } from '../test/fakeApi';
import { plan, record, session } from '../test/fixtures';
import MoveDetail from './MoveDetail';
import publishLostFile from '../../testdata/move-publish-lost.json?raw';
import confirmFailedFile from '../../testdata/move-veeam-confirm-failed.json?raw';

// records the engine wrote for a real failure (internal/engine/webfixture_test.go keeps them in step with the engine)
const publishLost = JSON.parse(publishLostFile) as MoveRecord;
const confirmFailed = JSON.parse(confirmFailedFile) as MoveRecord;

const none = { total: 0, shutdown: 0, finalPass: 0, convert: 0, create: 0, known: false };

function viewOf(over: Partial<MoveRecord> = {}, rest: Partial<MoveView> = {}): MoveView {
  return { record: { ...record, ...over }, runHere: true, predicted: none, ...rest };
}

const warmPlan = { ...plan, mode: 'warm' };
const veeamPlan = { ...plan, source: 'veeam' };
const entry = (e: Partial<LedgerEntry>): LedgerEntry => ({ type: 'volume', name: 'app01-boot', id: 'v-1', state: 'created', time: '2026-11-26T10:00:05Z', ...e });
const confirmed = [
  { name: '09-vsi', start: '2026-11-26T10:00:01Z', end: '2026-11-26T10:00:20Z' },
  { name: '10-confirm', start: '2026-11-26T10:00:21Z', end: '2026-11-26T10:00:30Z' },
];
const keptVolume = { type: 'volume', name: 'app01-boot', id: 'v-1', state: 'kept', time: '2026-11-26T10:00:05Z' };
const fellBack = { outcome: { status: 'fell-back', error: 'the guest has no network', errorCode: 'step-confirm-failed' }, ledger: { entries: [keptVolume] } };

function routes(v: MoveView, over: Record<string, unknown> = {}) {
  return {
    'GET /moves/m1a2b3c4': { json: v },
    'GET /moves/m1a2b3c4/log': { text: 'line one\nline two\n' },
    'GET /session': { json: session },
    ...over,
  } as Parameters<typeof installFakeApi>[0];
}

beforeEach(() => {
  FakeEventSource.install();
  setCsrf('c1');
  window.history.replaceState(null, '', '/moves/m1a2b3c4');
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const openPage = async (v: MoveView, over: Record<string, unknown> = {}) => {
  const fake = installFakeApi(routes(v, over));
  render(<MoveDetail id="m1a2b3c4" />);
  await screen.findByRole('heading', { name: /app01/ });
  return fake;
};
const open = openPage;
// The move's actions are items of the Actions menu, as in the IBM Cloud console: these open the menu first.
const openActions = () => {
  if (!screen.queryByRole('menu')) fireEvent.click(screen.getByRole('button', { name: 'Actions...' }));
};
const buttons = () => {
  openActions();
  return [...screen.queryAllByRole('button'), ...screen.queryAllByRole('menuitem')].map((b) => b.textContent);
};
const press = (name: string | RegExp) => {
  const button = screen.queryByRole('button', { name });
  if (button) return fireEvent.click(button);
  openActions();
  fireEvent.click(screen.getByRole('menuitem', { name }));
};
// The sections of the move are tabs, as in the console; a test of a section opens its tab.
const tab = (name: string | RegExp) => fireEvent.click(screen.getByRole('tab', { name }));

describe('move detail page', () => {
  test.each([
    ['ova', 'OVA file'],
    ['hyperv', 'Hyper-V'],
    ['ocpv', 'OpenShift Virtualization'],
    ['veeam', 'Veeam'],
    ['vsphere', 'vSphere'],
    ['xen', 'xen'],
  ])('names the %s source in the summary and the Source fact', async (source, label) => {
    await open(viewOf({ plan: { ...plan, source } }));
    expect(screen.getByText(new RegExp(`Cold move from ${label}\\.`))).toBeTruthy();
    expect(screen.getByText(label)).toBeTruthy();
  });

  test('shows the steps, the facts, the ledger and a log that grows with each log event', async () => {
    await open(
      viewOf({
        steps: [{ name: '03-copy', start: '2026-11-26T10:00:01Z', end: '2026-11-26T10:00:20Z', error: 'disk read failed' }],
        ledger: { entries: [entry({ note: 'before create' })] },
        outcome: { status: 'running', targetInstanceId: 'i-9', targetIp: '10.0.0.7' },
      }),
    );
    const step = screen.getByText('03-copy').closest('tr')!;
    expect(step.textContent).toContain('disk read failed');
    for (const t of ['app01', 'eu-de-3', 'v2v-subnet', '10.0.0.7', 'i-9']) expect(screen.getAllByText(t).length).toBeGreaterThan(0);
    const row = screen.getByText('app01-boot').closest('tr')!;
    for (const t of ['volume', 'v-1', 'created', 'before create']) expect(within(row).getByText(t)).toBeTruthy();
    act(() => {
      FakeEventSource.instances[0].emit('log', 'line one');
      FakeEventSource.instances[0].emit('log', 'line two');
      FakeEventSource.instances[0].emit('log', 'line three');
    });
    expect(screen.getByTestId('move-log').textContent).toBe('line one\nline two\nline three');
  });

  test('the log has an accessible name', async () => {
    await open(viewOf());
    expect(screen.getByTestId('move-log').getAttribute('aria-label')).toBe('Move log');
  });

  test('a finished move shows its log read from the API and opens no stream', async () => {
    await open(viewOf({ outcome: { status: 'succeeded' } }));
    await waitFor(() => expect(screen.getByTestId('move-log').textContent).toBe('line one\nline two'));
    expect(FakeEventSource.instances).toHaveLength(0);
  });

  test('a record event updates the page', async () => {
    await open(viewOf());
    act(() => FakeEventSource.instances[0].emit('record', { ...record, ledger: { entries: [entry({ name: 'late-volume' })] } }));
    expect(screen.getByText('late-volume')).toBeTruthy();
  });

  test('a warm move shows its passes, the predicted stop once known and the measured stop once set', async () => {
    const passes = [{ pass: 1, disk: 'app01.vmdk', bytes: 32212254720, start: '2026-11-26T10:00:01Z', end: '2026-11-26T10:10:01Z', rate: 52428800 }];
    await open(viewOf({ plan: warmPlan, passes }, { predicted: { ...none, total: 95e9, known: true }, measured: 83e9 }));
    const row = screen.getByText('app01.vmdk', { selector: 'td' }).closest('tr')!;
    expect(row.textContent).toContain('30.0 GiB');
    expect(row.textContent).toContain('50.0 MiB/s');
    expect(screen.getByText(/Predicted stop/).textContent).toContain('1 min 35 s');
    expect(screen.getByText(/Measured stop/).textContent).toContain('1 min 23 s');
  });

  test('no passes table, predicted or measured stop on a cold move or while the prediction is unknown', async () => {
    await open(viewOf());
    expect(screen.queryByText(/Predicted stop/)).toBeNull();
    expect(screen.queryByText(/Measured stop/)).toBeNull();
    expect(screen.queryByRole('table', { name: 'Passes' })).toBeNull();
  });
});

describe('buttons by state', () => {
  test('a running warm move offers Switchover and Cancel, not Resume or Release', async () => {
    await open(viewOf({ plan: warmPlan }));
    expect(buttons()).toEqual(expect.arrayContaining(['Switchover', 'Cancel move']));
    expect(buttons()).not.toContain('Resume');
    expect(buttons()).not.toContain('Release');
  });

  test('a running cold move offers Cancel only', async () => {
    await open(viewOf());
    expect(buttons()).toContain('Cancel move');
    expect(buttons()).not.toContain('Switchover');
  });

  test('Resume shows only for a running move no process runs, with the attention message and its help link', async () => {
    const attention = { code: 'resume-at-start-refused', message: 'v2vd did not resume this move', help: '/docs/reference/errors/#resume-at-start-refused' };
    await open(viewOf({}, { runHere: false, attention }));
    expect(buttons()).toContain('Resume');
    expect(screen.getByText('v2vd did not resume this move')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'How to fix this' }).getAttribute('href')).toBe('/help/resume-at-start-refused');
  });

  test('no Resume when v2vd runs the move or when nothing needs attention', async () => {
    await open(viewOf({}, { runHere: false }));
    expect(buttons()).not.toContain('Resume');
  });

  test('Release shows for a move that fell back and kept something', async () => {
    await open(viewOf(fellBack));
    expect(buttons()).toContain('Release');
    expect(buttons()).not.toContain('Cancel move');
  });

  test('Release shows for a Veeam move that failed its confirm step and kept its server', async () => {
    await open({ record: confirmFailed, runHere: false, predicted: none });
    expect(buttons()).toContain('Release');
  });

  test('no Release once nothing is kept, such as after a release', async () => {
    await open(viewOf({ ...fellBack, ledger: { entries: [entry({ state: 'deleted' })] } }));
    expect(buttons()).not.toContain('Release');
  });

  test.each([
    ['succeeded', { status: 'succeeded' }],
    ['failed', { status: 'failed', error: 'x', errorCode: 'tidy-failed' }],
    ['running', { status: 'running' }],
  ])('no Release for a %s move', async (_n, outcome) => {
    await open(viewOf({ outcome, ledger: { entries: [entry({ state: 'kept' })] } }));
    expect(buttons()).not.toContain('Release');
  });

  test('no Release for a vSphere move that failed at confirm: the engine refuses what it kept', async () => {
    await open(viewOf({ outcome: { status: 'failed', failedStep: '10-confirm', error: 'x', errorCode: 'tidy-failed' }, ledger: { entries: [entry({ state: 'kept' })] } }));
    expect(buttons()).not.toContain('Release');
  });

  test('"The publish was withdrawn in VBR" shows for a move whose publish answer was lost', async () => {
    await open({ record: publishLost, runHere: false, predicted: none });
    expect(buttons()).toContain('The publish was withdrawn in VBR');
  });

  test('no withdrawn-publish button once the entry is closed, while the move runs, or for another failure', async () => {
    const closed = { ...publishLost, ledger: { entries: (publishLost.ledger.entries ?? []).map((e) => ({ ...e, state: 'deleted' })) } };
    await open({ record: closed, runHere: false, predicted: none });
    expect(buttons()).not.toContain('The publish was withdrawn in VBR');
  });

  test('no withdrawn-publish button while the move runs', async () => {
    await open({ record: { ...publishLost, outcome: { status: 'running' } }, runHere: true, predicted: none });
    expect(buttons()).not.toContain('The publish was withdrawn in VBR');
  });

  test('no withdrawn-publish button for a publish entry that has its id', async () => {
    await open(viewOf({ plan: veeamPlan, outcome: { status: 'failed', error: 'x', errorCode: 'tidy-failed' }, ledger: { entries: [entry({ type: 'vbr-publish', id: 'mount-1', state: 'tidy-failed' })] } }));
    expect(buttons()).not.toContain('The publish was withdrawn in VBR');
  });
});

describe('confirmation text', () => {
  test('cancel of a cold move before the new server passed confirm says it removes the server', async () => {
    await open(viewOf());
    press('Cancel move');
    expect(screen.getByText(/removes the new server/)).toBeTruthy();
  });

  test('cancel of a cold move past confirm says the server stays and the move finishes', async () => {
    await open(viewOf({ steps: confirmed }));
    press('Cancel move');
    expect(screen.getByText(/keeps the new server and the move finishes/)).toBeTruthy();
  });

  test('cancel of a Veeam move removes everything the move made, and past confirm keeps the server', async () => {
    await open(viewOf({ plan: veeamPlan }));
    press('Cancel move');
    expect(screen.getByText(/removes everything the move made/)).toBeTruthy();
  });

  test('cancel of a Veeam move past confirm keeps the server and the move finishes', async () => {
    await open(viewOf({ plan: veeamPlan, steps: confirmed }));
    press('Cancel move');
    expect(screen.getByText(/keeps the new server and the move finishes/)).toBeTruthy();
  });

  test('cancel of a warm move before the stop leaves the source running', async () => {
    await open(viewOf({ plan: warmPlan }));
    press('Cancel move');
    expect(screen.getByText(/leaves the source VM running/)).toBeTruthy();
  });

  test('cancel of a warm move past its confirm step, while v2vd runs it, keeps the server and the move finishes', async () => {
    const warmConfirmed = [{ name: '13-confirm', start: '2026-11-26T10:00:21Z', end: '2026-11-26T10:00:30Z' }];
    await open(viewOf({ plan: warmPlan, steps: warmConfirmed, warm: { passes: 3, catchUpPasses: 0, stop: { method: 'shutdown', started: '2026-11-26T10:00:00Z' } } }));
    press('Cancel move');
    expect(screen.getByText(/keeps the new server and the move finishes/)).toBeTruthy();
    expect(screen.queryByText(/removes what it made in VPC/)).toBeNull();
  });

  test('release lists the ledger entries in state kept, the ones it deletes, and not the others', async () => {
    await open(viewOf({ ...fellBack, ledger: { entries: [entry({ name: 'keep-me-vol', state: 'kept' }), entry({ name: 'gone-vol', id: 'v-2', state: 'deleted' })] } }));
    press('Release');
    const dialog = screen.getByRole('dialog', { name: /Release/ });
    expect(within(dialog).getByText(/keep-me-vol/)).toBeTruthy();
    expect(within(dialog).queryByText(/gone-vol/)).toBeNull();
  });
});

describe('actions', () => {
  test.each([
    ['Switchover', 'switchover', { plan: warmPlan }, /Yes, switch over/],
    ['Cancel move', 'cancel', {}, /Yes, cancel the move/],
    ['Resume', 'resume', {}, /Yes, resume/],
    ['Release', 'release', fellBack, /Yes, release/],
    ['The publish was withdrawn in VBR', 'publish-withdrawn', { plan: publishLost.plan, outcome: publishLost.outcome, ledger: publishLost.ledger }, /Yes, it was withdrawn/],
  ])('%s sends one request however often it is clicked', async (label, path, over, confirmText) => {
    let release: () => void = () => {};
    const held = new Promise<void>((r) => (release = r));
    const fake = await open(
      viewOf(over as Partial<MoveRecord>, label === 'Resume' ? { runHere: false, attention: { code: 'a', message: 'needs you', help: '' } } : {}),
      { [`POST /moves/m1a2b3c4/${path}`]: async () => (await held, { status: 202, json: record }) },
    );
    press(label);
    const yes = screen.getByRole('button', { name: confirmText });
    fireEvent.click(yes);
    fireEvent.click(yes);
    fireEvent.click(yes);
    await waitFor(() => expect(fake.called('POST', `/moves/m1a2b3c4/${path}`)).toHaveLength(1));
    const again = screen.queryByRole('button', { name: label });
    if (again) expect((again as HTMLButtonElement).disabled).toBe(true);
    release();
    await waitFor(() => expect(fake.called('GET', '/moves/m1a2b3c4').length).toBeGreaterThan(1));
    expect(fake.called('POST', `/moves/m1a2b3c4/${path}`)).toHaveLength(1);
    expect(fake.called('POST', `/moves/m1a2b3c4/${path}`)[0].headers['x-csrf-token']).toBe('c1');
  });

  test('a 409 shows the API error and what to do next, and the page reads the move again', async () => {
    const fake = await open(viewOf(), {
      'POST /moves/m1a2b3c4/cancel': { status: 409, json: { error: 'move m1a2b3c4 is not running; it is succeeded', next: 'read the move', code: 'move-not-running', help: '/docs/reference/errors/#move-not-running' } },
    });
    press('Cancel move');
    fireEvent.click(screen.getByRole('button', { name: /Yes, cancel the move/ }));
    await screen.findByText('move m1a2b3c4 is not running; it is succeeded');
    expect(screen.getByText(/read the move/)).toBeTruthy();
    expect(fake.called('GET', '/moves/m1a2b3c4').length).toBe(2);
  });
});

describe('next steps', () => {
  test('a failed move says what to do next from its error code', async () => {
    await open(viewOf({ outcome: { status: 'failed', error: 'copy broke', errorCode: 'step-copy-failed', failedStep: '03-copy' } }));
    expect(screen.getByText(/What to do next: read the Log tab/)).toBeTruthy();
  });

  test('a lost publish tells the person to unpublish in VBR and use the button, not to delete it in VPC', async () => {
    await open({ record: publishLost, runHere: false, predicted: none });
    const next = screen.getByText(/What to do next/);
    expect(next.textContent).toMatch(/unpublish it in VBR/);
    expect(next.textContent).toMatch(/The publish was withdrawn in VBR/);
    expect(next.textContent).not.toMatch(/in VPC/);
    expect(screen.getAllByRole('link', { name: 'How to fix this' }).map((l) => l.getAttribute('href'))).toContain('/help/vbr-publish-unknown');
  });

  test('the ledger marks a lost publish as one to withdraw in VBR, not to delete by hand', async () => {
    await open({ record: publishLost, runHere: false, predicted: none });
    tab('Resources');
    const row = within(screen.getByRole('table', { name: 'Resource ledger' })).getByRole('row', { name: /v2v-t-m1a2b3c4-publish/ });
    expect(row.textContent).toMatch(/withdraw in VBR/);
    expect(row.textContent).not.toMatch(/delete by hand/);
  });

  test('a Veeam move that failed its confirm step says what it kept still bills and that Release deletes it', async () => {
    await open({ record: confirmFailed, runHere: false, predicted: none });
    const next = screen.getByText(/What to do next/);
    expect(next.textContent).toMatch(/still bill/);
    expect(next.textContent).toMatch(/app01-moved/);
    expect(next.textContent).toMatch(/Release/);
    tab('Resources');
    const row = within(screen.getByRole('table', { name: 'Resource ledger' })).getByRole('row', { name: /app01-moved/ });
    expect(row.textContent).toMatch(/kept: still billing/);
  });

  test('a publish whose unpublish failed is removed in VBR, not deleted by hand in VPC', async () => {
    await open(
      viewOf({
        plan: veeamPlan,
        outcome: { status: 'failed', error: 'tidy', errorCode: 'tidy-failed' },
        ledger: { entries: [entry({ type: 'vbr-publish', name: 'v2v-m1-publish', id: 'mount-7', state: 'tidy-failed' }), entry({ name: 'stuck-vol', state: 'tidy-failed' })] },
      }),
    );
    const next = screen.getByText(/What to do next/).textContent ?? '';
    expect(next).toMatch(/unpublish.*mount-7.*in VBR/);
    expect(next).toMatch(/delete by hand in VPC.*stuck-vol/);
    expect(next).not.toMatch(/VPC[^.]*v2v-m1-publish/);
    tab('Resources');
    const row = within(screen.getByRole('table', { name: 'Resource ledger' })).getByRole('row', { name: /v2v-m1-publish/ });
    expect(row.textContent).toMatch(/unpublish in VBR/);
    expect(row.textContent).not.toMatch(/delete by hand/);
  });

  test('a succeeded move does not mark its kept server as billing', async () => {
    await open(viewOf({ outcome: { status: 'succeeded' }, ledger: { entries: [entry({ type: 'instance', name: 'app01-moved', state: 'kept' })] } }));
    tab('Resources');
    expect(screen.getByRole('row', { name: /app01-moved/ }).textContent).not.toMatch(/billing/);
  });

  test('See the log opens the Log tab and moves focus to the log', async () => {
    await open(viewOf({ outcome: { status: 'failed', error: 'copy broke', errorCode: 'step-copy-failed', failedStep: '03-copy' } }));
    fireEvent.click(screen.getByRole('link', { name: 'See the log' }));
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId('move-log')));
    expect(screen.getByTestId('move-log').closest('[role="tabpanel"]')?.hasAttribute('hidden')).toBe(false);
  });

  test('a cancelled move with nothing left says nothing is left behind', async () => {
    await open(viewOf({ outcome: { status: 'failed', error: 'the move was cancelled', errorCode: 'move-cancelled' }, ledger: { entries: [entry({ state: 'deleted' })] } }));
    expect(screen.getByText(/Nothing is left behind/)).toBeTruthy();
  });

  test('a tidy-failed move names what is still in the account', async () => {
    await open(viewOf({ outcome: { status: 'failed', error: 'tidy', errorCode: 'tidy-failed' }, ledger: { entries: [entry({ state: 'tidy-failed', name: 'stuck-vol' })] } }));
    expect(screen.getByText(/delete by hand.*stuck-vol/)).toBeTruthy();
  });

  test('a move that fell back says Release deletes what it kept', async () => {
    await open(viewOf(fellBack));
    expect(screen.getByText(/fell back to the source VM/)).toBeTruthy();
    expect(screen.getByText(/Release deletes/)).toBeTruthy();
  });
});

describe('the live stream', () => {
  test('a stream that closes with no end event checks the session after 2 s and opens again when it is still good', async () => {
    const fake = await open(viewOf());
    vi.useFakeTimers();
    const first = FakeEventSource.instances[0];
    act(() => first.onerror?.());
    expect(first.closed).toBe(true);
    expect(screen.getByText(/Lost contact with v2vd/)).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1999);
    });
    expect(fake.called('GET', '/session')).toHaveLength(0);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(fake.called('GET', '/session')).toHaveLength(1);
    expect(FakeEventSource.instances).toHaveLength(2);
    act(() => FakeEventSource.instances[1].emit('log', 'fresh start'));
    expect(screen.getByTestId('move-log').textContent).toBe('fresh start');
  });

  test('an end event closes the stream and shows the final record', async () => {
    await open(viewOf());
    const es = FakeEventSource.instances[0];
    act(() => es.emit('end', { ...record, outcome: { status: 'succeeded' } }));
    expect(es.closed).toBe(true);
    expect(screen.getByText('succeeded')).toBeTruthy();
  });

  test('reconnects and shows sign-in when the session has gone, with the expired notice', async () => {
    window.history.replaceState(null, '', '/moves/m1a2b3c4');
    let signedIn = true;
    installFakeApi({
      ...routes(viewOf()),
      'GET /session': () => (signedIn ? { json: session } : { status: 401, json: { error: 'you are not signed in', next: 'sign in' } }),
    });
    render(<App />);
    await screen.findByRole('heading', { name: /app01/ });
    vi.useFakeTimers();
    signedIn = false;
    act(() => FakeEventSource.instances[0].onerror?.());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    vi.useRealTimers();
    await screen.findByLabelText('IBM Cloud API key');
    expect(screen.getByText(/Your sign-in has expired/)).toBeTruthy();
    expect(FakeEventSource.instances).toHaveLength(1);
  });

  describe('serial console', () => {
    const open = async (...args: Parameters<typeof openPage>) => {
      const fake = await openPage(...args);
      tab('Console');
      return fake;
    };
    const gone = { status: 410, json: { error: 'the move\'s target server of move m1a2b3c4 has been deleted, so its console cannot be read', next: 'read the log', code: 'console-server-gone', help: '/docs/reference/errors/#console-server-gone' } };

    test('is read only when asked, for the new server first, and again by Refresh', async () => {
      let n = 0;
      const fake = await open(viewOf(), { 'GET /moves/m1a2b3c4/console': () => ({ text: `app01 login: ${++n}` }) });
      expect(screen.getByRole('heading', { name: 'Serial console' })).toBeTruthy();
      expect(fake.called('GET', '/moves/m1a2b3c4/console')).toHaveLength(0);
      press('Show console');
      expect((await screen.findByTestId('console-output')).textContent).toBe('app01 login: 1');
      expect(fake.called('GET', '/moves/m1a2b3c4/console')[0].query.get('server')).toBe('target');
      press('Refresh console');
      await waitFor(() => expect(screen.getByTestId('console-output').textContent).toBe('app01 login: 2'));
    });

    test('reads the worker when the worker is chosen', async () => {
      const fake = await open(viewOf(), { 'GET /moves/m1a2b3c4/console': { text: 'worker up' } });
      fireEvent.change(screen.getByLabelText('Server'), { target: { value: 'worker' } });
      press('Show console');
      await screen.findByText('worker up');
      expect(fake.called('GET', '/moves/m1a2b3c4/console')[0].query.get('server')).toBe('worker');
    });

    test.each([
      ['not created', { status: 409, json: { error: 'the move\'s target server of move m1a2b3c4 has not been created yet', next: 'try again once it exists', code: 'console-server-not-created', help: '/docs/reference/errors/#console-server-not-created' } }, /not been created yet/],
      ['gone', gone, /has been deleted/],
      ['failed', { status: 502, json: { error: 'the console could not be read: websocket closed', next: 'try again', code: 'console-read-failed', help: '/docs/reference/errors/#console-read-failed' } }, /could not be read/],
    ])('shows the message of the %s code with its help link', async (_n, reply, text) => {
      await open(viewOf(), { 'GET /moves/m1a2b3c4/console': reply });
      press('Show console');
      expect(await screen.findByText(text)).toBeTruthy();
      expect(screen.queryByTestId('console-output')).toBeNull();
      expect(document.querySelector('a[href*="/help/console-"]')).toBeTruthy();
    });

    test('says truthfully that reading only listens, and Show console sends no request that changes anything', async () => {
      const fake = await open(viewOf(), { 'GET /moves/m1a2b3c4/console': { text: 'boot' } });
      expect(screen.getByText(/only listens/)).toBeTruthy();
      expect(screen.queryByText(/It changes nothing/)).toBeNull();
      press('Show console');
      await screen.findByText('boot');
      expect(fake.called('POST', '/moves/m1a2b3c4/console/wake')).toHaveLength(0);
    });

    test('a console held by another session says so with its help link', async () => {
      await open(viewOf(), {
        'GET /moves/m1a2b3c4/console': { status: 409, json: { error: "the serial console of the move's target server is held by another session", next: 'close the other session', code: 'console-in-use', help: '/docs/reference/errors/#console-in-use' } },
      });
      press('Show console');
      expect(await screen.findByText(/held by another session/)).toBeTruthy();
      expect(document.querySelector('a[href="/help/console-in-use"]')).toBeTruthy();
    });

    test('Wake console warns that it types into the server, and sends one POST only after Yes', async () => {
      const fake = await open(viewOf(), { 'POST /moves/m1a2b3c4/console/wake': { text: 'app01 login: ' } });
      press('Wake console');
      const dialog = screen.getByRole('dialog', { name: /Wake the console/ });
      expect(within(dialog).getByText(/sends a return/)).toBeTruthy();
      expect(fake.called('POST', '/moves/m1a2b3c4/console/wake')).toHaveLength(0);
      fireEvent.click(within(dialog).getByRole('button', { name: /Yes, send a return/ }));
      expect((await screen.findByTestId('console-output')).textContent).toBe('app01 login: ');
      const calls = fake.called('POST', '/moves/m1a2b3c4/console/wake');
      expect(calls).toHaveLength(1);
      expect(calls[0].query.get('server')).toBe('target');
      expect(calls[0].headers['x-csrf-token']).toBe('c1');
    });

    test('a move that ended without success offers the saved copy first and a live read, so a server started again can be read', async () => {
      const fake = await open(
        { record: confirmFailed, runHere: false, predicted: none },
        { 'GET /moves/m1a2b3c4/console': ({ query }: { query: URLSearchParams }) => (query.get('copy') === 'saved' ? { text: 'Kernel panic', headers: { 'X-Console-Saved': 'true' } } : { text: 'app01 login: ' }) },
      );
      expect((screen.getByLabelText('Read') as HTMLSelectElement).value).toBe('saved');
      press('Show console');
      await screen.findByText('Kernel panic');
      fireEvent.change(screen.getByLabelText('Read'), { target: { value: 'live' } });
      press('Refresh console');
      await waitFor(() => expect(screen.getByTestId('console-output').textContent).toBe('app01 login: '));
      expect(screen.queryByText('This is the console output', { exact: false })).toBeNull();
      expect(fake.called('GET', '/moves/m1a2b3c4/console').map((c) => c.query.get('copy'))).toEqual(['saved', 'live']);
    });

    test('a running move offers no saved copy', async () => {
      await open(viewOf());
      expect(screen.queryByLabelText('Read')).toBeNull();
    });

    test('the copy saved when the server failed its confirm step is labelled as saved', async () => {
      await open({ record: confirmFailed, runHere: false, predicted: none }, { 'GET /moves/m1a2b3c4/console': { text: 'Kernel panic', headers: { 'X-Console-Saved': 'true' } } });
      press('Show console');
      await screen.findByText('Kernel panic');
      expect(screen.getByText(/saved when the new server failed its confirm step/)).toBeTruthy();
      expect(screen.getByTestId('console-output').getAttribute('aria-label')).toBe('Serial console output');
    });

    test('a failed Refresh clears the old output', async () => {
      let fail = false;
      await open(viewOf(), { 'GET /moves/m1a2b3c4/console': () => (fail ? gone : { text: 'old text' }) });
      press('Show console');
      await screen.findByText('old text');
      fail = true;
      press('Refresh console');
      await screen.findByText(/has been deleted/);
      expect(screen.queryByText('old text')).toBeNull();
    });
  });

  describe('export', () => {
    test('the Export button downloads this move\'s archive', async () => {
      const create = vi.fn(() => 'blob:x');
      vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: create, revokeObjectURL: vi.fn() }));
      const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
      const fake = await open(viewOf(), {
        'GET /moves/export': { text: 'archive', headers: { 'Content-Disposition': 'attachment; filename="v2v-moves-m1a2b3c4.tar.gz"' } },
      });
      press('Export');
      await waitFor(() => expect(click).toHaveBeenCalled());
      expect(fake.called('GET', '/moves/export')[0].query.getAll('id')).toEqual(['m1a2b3c4']);
      expect(create).toHaveBeenCalled();
    });

    test('a refused export shows v2vd\'s message', async () => {
      await open(viewOf(), { 'GET /moves/export': { status: 500, json: { error: 'the move records could not be exported: disk', next: 'try again' } } });
      press('Export');
      expect(await screen.findByText(/could not be exported/)).toBeTruthy();
    });
  });
});
