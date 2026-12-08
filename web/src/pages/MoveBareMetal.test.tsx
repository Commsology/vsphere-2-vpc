import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { setCsrf, type BareMetalBill, type MoveRecord, type MoveView } from '../api';
import { FakeEventSource, installFakeApi } from '../test/fakeApi';
import { markup, plan, record, session } from '../test/fixtures';
import MoveDetail from './MoveDetail';
import Moves from './Moves';

const none = { total: 0, shutdown: 0, finalPass: 0, convert: 0, create: 0, known: false };
const bmPlan = { ...plan, target: { ...plan.target, kind: 'bare-metal', profile: 'mx3d-metal-16x128', bareMetal: { disks: [{ diskKey: 2000, drive: 0, driveGB: 480 }] } } };
const failedAt = new Date(Date.now() - 3600_000).toISOString();
const deleteAt = new Date(Date.now() + 3600_000).toISOString();
const running: MoveRecord = {
  ...record,
  plan: bmPlan,
  outcome: { status: 'running' },
  bareMetal: { serverId: 'bm-1', ordered: '2026-11-30T10:00:00Z' },
};
const kept: MoveRecord = {
  ...running,
  ended: '2026-11-30T11:00:00Z',
  outcome: { status: 'fell-back', error: 'the guest has no network', errorCode: 'step-bm-check-failed', failedStep: '10-confirm' },
  ledger: { entries: [{ type: 'bare-metal-server', name: 'v2v-m1a2b3c4', id: 'bm-1', state: 'kept', time: '2026-11-30T10:30:00Z' }] },
  bareMetal: { serverId: 'bm-1', ordered: '2026-11-30T10:00:00Z', failedAt, deleteAt },
};
const view = (rec: MoveRecord, bareMetalBill?: BareMetalBill): MoveView => ({ record: rec, runHere: true, predicted: none, ...(bareMetalBill && { bareMetalBill }) });

function routes(rec: MoveRecord, over: Record<string, unknown> = {}, bill?: BareMetalBill) {
  return {
    'GET /moves/m1a2b3c4': { json: view(rec, bill) },
    'GET /moves/m1a2b3c4/log': { text: 'line\n' },
    'GET /session': { json: session },
    ...over,
  } as Parameters<typeof installFakeApi>[0];
}
async function open(rec: MoveRecord, over: Record<string, unknown> = {}, bill?: BareMetalBill) {
  const fake = installFakeApi(routes(rec, over, bill));
  render(<MoveDetail id="m1a2b3c4" />);
  await screen.findByRole('heading', { name: /app01/ });
  return fake;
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

describe('the move page of a bare metal move', () => {
  test('names the target kind and the server, and says the bill runs from the order until the delete', async () => {
    await open(running);
    const tile = screen.getByRole('region', { name: 'The new server' });
    expect(within(tile).getByText('Bare metal server')).toBeTruthy();
    expect(within(tile).getByText('bm-1')).toBeTruthy();
    expect(within(tile).getByText('mx3d-metal-16x128')).toBeTruthy();
    expect(screen.getByText(/bills by the hour from the order until it is deleted/)).toBeTruthy();
    expect(screen.queryByRole('region', { name: 'Kept server' })).toBeNull();
  });

  test('the console view is read-only and reads live while the move runs', async () => {
    const fake = await open(running, { 'GET /moves/m1a2b3c4/console': { text: 'system> console 1' } });
    fireEvent.click(screen.getByRole('tab', { name: 'Console' }));
    expect(screen.queryByRole('button', { name: 'Wake console' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Show console' }));
    expect((await screen.findByTestId('console-output')).textContent).toBe('system> console 1');
    const q = fake.called('GET', '/moves/m1a2b3c4/console')[0].query;
    expect(q.get('server')).toBe('target');
    expect(q.get('copy')).toBe('live');
    expect(fake.called('POST', '/moves/m1a2b3c4/console/wake')).toHaveLength(0);
  });

  test('a kept server shows its deletion time with Release and Keep longer, each behind a dialog', async () => {
    const fake = await open(kept, { 'POST /moves/m1a2b3c4/release': { json: kept }, 'POST /moves/m1a2b3c4/keep': { json: kept } });
    const tile = screen.getByRole('region', { name: 'Kept server' });
    expect(tile.textContent).toContain('bills until it is deleted');
    expect(tile.textContent).toContain('Deleted by v2vd at');

    fireEvent.click(within(tile).getByRole('button', { name: 'Release' }));
    expect(fake.called('POST', '/moves/m1a2b3c4/release')).toHaveLength(0);
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, delete the server now' }));
    await waitFor(() => expect(fake.called('POST', '/moves/m1a2b3c4/release')).toHaveLength(1));

    fireEvent.click(within(screen.getByRole('region', { name: 'Kept server' })).getByRole('button', { name: 'Keep longer' }));
    expect(fake.called('POST', '/moves/m1a2b3c4/keep')).toHaveLength(0);
    fireEvent.change(await screen.findByLabelText('Hours from now'), { target: { value: '5' } });
    fireEvent.click(screen.getByRole('button', { name: 'Yes, keep it' }));
    await waitFor(() => expect(fake.called('POST', '/moves/m1a2b3c4/keep')).toHaveLength(1));
    expect(fake.called('POST', '/moves/m1a2b3c4/keep')[0].body).toEqual({ hours: 5 });
  });

  test("a refused keep shows v2vd's text", async () => {
    await open(kept, {
      'POST /moves/m1a2b3c4/keep': { status: 422, json: { error: 'a server may be kept at most 22 more hours', next: 'ask for fewer', code: 'bm-keep-limit' } },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Keep longer' }));
    fireEvent.change(await screen.findByLabelText('Hours from now'), { target: { value: '30' } });
    fireEvent.click(screen.getByRole('button', { name: 'Yes, keep it' }));
    await screen.findByText('a server may be kept at most 22 more hours');
  });

  test('once the server is deleted the tile is gone', async () => {
    await open({ ...kept, bareMetal: { ...kept.bareMetal!, deleteAt: '0001-01-01T00:00:00Z', deleted: '2026-11-30T12:00:00Z' } });
    expect(screen.queryByRole('region', { name: 'Kept server' })).toBeNull();
  });

  test('the saved console of a failed move is offered, as for any failed move', async () => {
    await open(kept);
    fireEvent.click(screen.getByRole('tab', { name: 'Console' }));
    expect(screen.getByLabelText('Read')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Wake console' })).toBeNull();
  });
});

describe('server-hours and the cost so far', () => {
  // The record's own times and price disagree with the bill on purpose: the page shows what v2vd answered and works nothing out.
  const ordered = '2026-11-30T10:00:00Z';
  test('shows the hours and the estimated cost v2vd answered, at the hourly price it answered', async () => {
    await open(
      { ...running, bareMetal: { serverId: 'bm-1', ordered, hourlyUsd: 99, hourlyKnown: true } },
      {},
      { serverHours: 3, estimatedUsd: 7.5, hourlyUsd: 2.5, hourlyKnown: true },
    );
    const tile = screen.getByRole('region', { name: 'Billing' });
    expect(tile.textContent).toContain('3.0 server-hours so far');
    expect(tile.textContent).toContain('Estimated cost so far: USD 7.50');
    expect(tile.textContent).toContain('USD 2.50 an hour');
    expect(tile.textContent).toContain('an estimate');
  });

  test('an unknown price is shown as unknown, with the hours still shown', async () => {
    await open({ ...running, bareMetal: { serverId: 'bm-1', ordered, hourlyUsd: 99, hourlyKnown: true } }, {}, { serverHours: 2, estimatedUsd: 0, hourlyUsd: 0, hourlyKnown: false });
    const tile = screen.getByRole('region', { name: 'Billing' });
    expect(tile.textContent).toContain('2.0 server-hours so far');
    expect(tile.textContent).toContain('Estimated cost so far: unknown');
    expect(tile.textContent).toContain('Hourly price: unknown');
  });

  test('a deleted server stops billing at its deletion', async () => {
    await open(
      { ...kept, bareMetal: { serverId: 'bm-1', ordered, deleted: '2026-11-30T13:30:00Z', hourlyUsd: 99, hourlyKnown: true } },
      {},
      { serverHours: 3.5, estimatedUsd: 7, hourlyUsd: 2, hourlyKnown: true },
    );
    const tile = screen.getByRole('region', { name: 'Billing' });
    expect(tile.textContent).toContain('3.5 server-hours');
    expect(tile.textContent).not.toContain('so far');
    expect(tile.textContent).toContain('Estimated cost: USD 7.00');
  });

  test('a server not ordered yet has no hours', async () => {
    await open({ ...running, bareMetal: { hourlyUsd: 2.5, hourlyKnown: true } }, {}, { serverHours: 0, estimatedUsd: 0, hourlyUsd: 2.5, hourlyKnown: true });
    const tile = screen.getByRole('region', { name: 'Billing' });
    expect(tile.textContent).toContain('not been ordered yet');
  });

  test('an answer with no bill shows the rule but no figures', async () => {
    await open({ ...running, bareMetal: { serverId: 'bm-1', ordered } });
    const tile = screen.getByRole('region', { name: 'Billing' });
    expect(tile.textContent).toContain('bills by the hour');
    expect(tile.textContent).not.toContain('server-hours');
  });
});

describe('a virtual server move page is as it was', () => {
  test('has no bare metal parts and still has Wake console', async () => {
    await open(record);
    expect(screen.queryByRole('region', { name: 'Kept server' })).toBeNull();
    expect(screen.queryByText(/bills by the hour/)).toBeNull();
    const tile = screen.getByRole('region', { name: 'The new server' });
    expect(within(tile).queryByText('Bare metal server')).toBeNull();
    fireEvent.click(screen.getByRole('tab', { name: 'Console' }));
    expect(screen.getByRole('button', { name: 'Wake console' })).toBeTruthy();
  });

  test('a record that names the virtual server kind and holds no bare metal part renders the same page', async () => {
    // the page shows how long the move has run, to the second; a clock that ticks between the two renders would differ
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-11-26T13:00:00Z') });
    installFakeApi(routes(record));
    const a = render(<MoveDetail id="m1a2b3c4" />);
    await screen.findByRole('heading', { name: /app01/ });
    const shown = markup(a.container);
    a.unmount();
    installFakeApi(routes({ ...record, plan: { ...plan, target: { ...plan.target, kind: 'vsi' } } }));
    const b = render(<MoveDetail id="m1a2b3c4" />);
    await screen.findByRole('heading', { name: /app01/ });
    expect(markup(b.container)).toBe(shown);
  });
});

describe('the moves list', () => {
  test('marks a bare metal move and leaves a virtual server move alone', async () => {
    installFakeApi({ 'GET /moves': { json: [{ ...running, id: 'm-bm' }, { ...record, id: 'm-vsi', plan: { ...plan, vm: { ...plan.vm, name: 'db01' } } }] } });
    render(<Moves />);
    const bm = (await screen.findByRole('link', { name: 'app01' })).closest('tr')!;
    expect(within(bm).getByText('Bare metal')).toBeTruthy();
    const vsi = screen.getByRole('link', { name: 'db01' }).closest('tr')!;
    expect(within(vsi).queryByText('Bare metal')).toBeNull();
  });
});

describe('the move page of a move that reuses a server', () => {
  const reused: MoveRecord = {
    ...running,
    plan: { ...bmPlan, target: { ...bmPlan.target, bareMetal: { ...bmPlan.target.bareMetal, reuseServer: 'v2v-lab-bm' } } },
    bareMetal: { serverId: 'bm-existing', reused: true },
  };

  test('says the server already exists and bills whether or not the move runs, and never says it was not ordered yet', async () => {
    await open(reused, {}, { serverHours: 0, estimatedUsd: 0, hourlyUsd: 2.5, hourlyKnown: true });
    const billing = screen.getByRole('region', { name: 'Billing' });
    expect(within(billing).getByText(/already exists and bills whether or not this move runs/)).toBeTruthy();
    expect(within(billing).getByText(/v2vd never deletes it/)).toBeTruthy();
    expect(within(billing).queryByText(/has not been ordered yet/)).toBeNull();
    expect(within(billing).queryByText(/bills by the hour from the order until it is deleted/)).toBeNull();
  });
});
