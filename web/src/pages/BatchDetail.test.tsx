import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { setCsrf } from '../api';
import { installFakeApi } from '../test/fakeApi';
import { markup, oneOfEach, twoVCenters } from '../test/fixtures';
import BatchDetail from './BatchDetail';

const batch = (extra = {}, entries?: unknown[]) => ({
  id: 'b1',
  created: '2026-11-27T10:00:00Z',
  startedBy: 'neil@example.com (IBMid-1)',
  finished: false,
  entries: entries ?? [
    { index: 1, wave: 1, mode: 'warm', vm: 'app01', moveID: 'm1', state: 'started', status: 'running', step: '6-repeat' },
    { index: 2, wave: 2, mode: 'cold', vm: 'db01', state: 'waiting' },
    { index: 3, wave: 2, mode: 'cold', vm: 'web01', state: 'failed', reason: 'entry 3 (web01) was not started: the subnet is full' },
  ],
  ...extra,
});

beforeEach(() => {
  setCsrf('c1');
  window.history.replaceState(null, '', '/batches/b1');
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

test('shows each entry with its wave, VM, mode, move link, state and status', async () => {
  installFakeApi({ 'GET /batches/b1': { json: batch() } });
  render(<BatchDetail id="b1" />);
  const row = (await screen.findByText('app01')).closest('tr')!;
  expect(row.textContent).toContain('warm');
  expect(row.textContent).toContain('started');
  expect(row.textContent).toContain('running');
  expect(within(row).getByRole('link', { name: 'm1' }).getAttribute('href')).toBe('/moves/m1');
  expect(within(screen.getByText('db01').closest('tr')!).queryByRole('link')).toBeNull();
  for (const h of ['Wave', 'VM', 'Mode', 'Move', 'State', 'Status']) expect(screen.getByRole('columnheader', { name: h })).toBeTruthy();
  expect(screen.getByText(/the subnet is full/)).toBeTruthy();
});

test('Switch over asks in the page, then asks v2vd', async () => {
  let n = 0;
  const fake = installFakeApi({
    'GET /batches/b1': () => ({ json: batch(n > 0 ? { switchover: true } : {}) }),
    'POST /batches/b1/switchover': () => ({ status: 202, json: batch({ switchover: (n = 1) === 1 }) }),
  });
  render(<BatchDetail id="b1" />);
  fireEvent.click(await screen.findByRole('button', { name: 'Switch over' }));
  const dialog = await screen.findByRole('dialog');
  expect(fake.called('POST', '/batches/b1/switchover')).toHaveLength(0);
  fireEvent.click(within(dialog).getByRole('button', { name: 'Switch over the batch' }));
  await waitFor(() => expect(fake.called('POST', '/batches/b1/switchover')).toHaveLength(1));
  expect(fake.called('POST', '/batches/b1/switchover')[0].headers['x-csrf-token']).toBe('c1');
  await screen.findByText(/Switchover was requested/);
});

test('backing out of the question asks v2vd nothing', async () => {
  const fake = installFakeApi({ 'GET /batches/b1': { json: batch() } });
  render(<BatchDetail id="b1" />);
  fireEvent.click(await screen.findByRole('button', { name: 'Cancel batch' }));
  const dialog = await screen.findByRole('dialog');
  fireEvent.click(within(dialog).getByRole('button', { name: 'Keep the batch running' }));
  expect(fake.calls.filter((c) => c.method === 'POST')).toHaveLength(0);
});

test('Cancel batch asks in the page, then asks v2vd and shows the batch cancelled', async () => {
  let cancelled = false;
  const fake = installFakeApi({
    'GET /batches/b1': () => ({ json: batch(cancelled ? { cancelled: true, finished: true } : {}) }),
    'POST /batches/b1/cancel': () => {
      cancelled = true;
      return { status: 202, json: batch({ cancelled: true, finished: true }) };
    },
  });
  render(<BatchDetail id="b1" />);
  fireEvent.click(await screen.findByRole('button', { name: 'Cancel batch' }));
  fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Cancel the batch' }));
  await screen.findByText('The batch was cancelled.');
  expect(fake.called('POST', '/batches/b1/cancel')).toHaveLength(1);
  expect(screen.queryByRole('button', { name: 'Cancel batch' })).toBeNull();
});

test('a batch with no warm entry has no Switch over button', async () => {
  installFakeApi({ 'GET /batches/b1': { json: batch({}, [{ index: 1, wave: 1, mode: 'cold', vm: 'app01', moveID: 'm1', state: 'started', status: 'running' }]) } });
  render(<BatchDetail id="b1" />);
  await screen.findByText('app01');
  expect(screen.queryByRole('button', { name: 'Switch over' })).toBeNull();
});

test('a refusal from v2vd is shown in its own words', async () => {
  installFakeApi({
    'GET /batches/b1': { json: batch() },
    'POST /batches/b1/switchover': { status: 409, json: { error: 'batch b1 has no warm move to switch over', next: 'nothing to do', code: 'batch-no-warm-moves' } },
  });
  render(<BatchDetail id="b1" />);
  fireEvent.click(await screen.findByRole('button', { name: 'Switch over' }));
  fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Switch over the batch' }));
  await screen.findByText('batch b1 has no warm move to switch over');
});

test('reads again every 3 s until the batch has finished', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  let n = 0;
  const fake = installFakeApi({ 'GET /batches/b1': () => ({ json: ++n === 1 ? batch() : batch({ finished: true }, [{ index: 1, wave: 1, mode: 'cold', vm: 'app01', moveID: 'm1', state: 'started', status: 'succeeded' }]) }) });
  render(<BatchDetail id="b1" />);
  await screen.findByRole('cell', { name: /^running/ });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(3100);
  });
  await screen.findByRole('cell', { name: 'succeeded' });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(10000);
  });
  expect(fake.called('GET', '/batches/b1')).toHaveLength(2);
});

test('a batch that does not exist says so', async () => {
  installFakeApi({ 'GET /batches/zz': { status: 404, json: { error: 'no batch with id zz', next: 'list them', code: 'batch-not-found' } } });
  render(<BatchDetail id="zz" />);
  await screen.findByText('no batch with id zz');
});

test('with several sources each entry shows its source name', async () => {
  const entries = [
    { index: 1, wave: 1, mode: 'cold', vm: 'app01', sourceName: 'paris-vc', state: 'waiting' },
    { index: 2, wave: 1, mode: 'cold', vm: 'db01', state: 'waiting' },
  ];
  installFakeApi({ 'GET /batches/b1': { json: batch({}, entries) }, 'GET /sources': { json: twoVCenters } });
  render(<BatchDetail id="b1" />);
  expect(await screen.findByRole('columnheader', { name: 'Source name' })).toBeTruthy();
  expect(screen.getByText('app01').closest('tr')!.textContent).toContain('paris-vc');
});

test('with one source of each kind the entries are as they were', async () => {
  const entries = [{ index: 1, wave: 1, mode: 'cold', vm: 'app01', sourceName: 'vcenter', state: 'waiting' }];
  const withSources = installFakeApi({ 'GET /batches/b1': { json: batch({}, entries) }, 'GET /sources': { json: oneOfEach } });
  const a = render(<BatchDetail id="b1" />);
  await screen.findByText('app01');
  await waitFor(() => expect(withSources.called('GET', '/sources')).toHaveLength(1));
  expect(screen.queryByRole('columnheader', { name: 'Source name' })).toBeNull();
  const shown = markup(a.container);
  a.unmount();
  installFakeApi({ 'GET /batches/b1': { json: batch({}, entries) } });
  const b = render(<BatchDetail id="b1" />);
  await screen.findByText('app01');
  expect(markup(b.container)).toBe(shown);
});
