import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { MoveRecord } from '../api';
import { installFakeApi } from '../test/fakeApi';
import { markup, oneOfEach, plan, record, twoVCenters } from '../test/fixtures';
import Moves from './Moves';

const done: MoveRecord = {
  ...record,
  id: 'm-0',
  started: '2026-11-25T09:00:00Z',
  ended: '2026-11-25T09:40:30Z',
  outcome: { status: 'succeeded', targetIp: '10.1.2.3' },
  plan: { ...plan, vm: { ...plan.vm, name: 'db01' }, mode: 'warm', source: 'veeam', target: { ...plan.target, name: 'db01-new' } },
};

beforeEach(() => window.history.replaceState(null, '', '/moves'));
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('Moves table', () => {
  test('has the columns and shows each move', async () => {
    installFakeApi({ 'GET /moves': { json: [record, done] } });
    render(<Moves />);
    const row = (await screen.findByRole('link', { name: 'db01' })).closest('tr')!;
    for (const h of ['Machine', 'Source', 'Mode', 'New server', 'Started by', 'Status', 'Started', 'Duration']) {
      expect(screen.getByRole('columnheader', { name: h })).toBeTruthy();
    }
    for (const t of ['Veeam', 'warm', 'db01-new', '10.1.2.3', 'neil@example.com (IBMid-1)', 'succeeded', '40 min 30 s']) {
      expect(row.textContent).toContain(t);
    }
    const other = screen.getByRole('link', { name: 'app01' }).closest('tr')!;
    expect(other.textContent).toContain('vSphere');
    expect(other.textContent).toContain('cold');
    expect(within(other).getByText('running')).toBeTruthy();
  });

  test('lists the newest move first', async () => {
    installFakeApi({ 'GET /moves': { json: [done, record] } });
    render(<Moves />);
    await screen.findByRole('link', { name: 'db01' });
    const links = screen.getAllByRole('link').map((l) => l.textContent);
    expect(links.indexOf('app01')).toBeLessThan(links.indexOf('db01'));
  });

  test('a row links to its move without reloading', async () => {
    installFakeApi({ 'GET /moves': { json: [done] } });
    render(<Moves />);
    fireEvent.click(await screen.findByRole('link', { name: 'db01' }));
    expect(window.location.pathname).toBe('/moves/m-0');
  });

  test('an empty list says there are no moves and links to the plan page', async () => {
    installFakeApi({ 'GET /moves': { json: [] } });
    render(<Moves />);
    await screen.findByText('No moves yet');
    expect(screen.getByRole('link', { name: 'Plan a move' }).getAttribute('href')).toBe('/plan');
  });

  test('has its own title', async () => {
    installFakeApi({ 'GET /moves': { json: [done] } });
    render(<Moves />);
    await screen.findByRole('link', { name: 'db01' });
    expect(document.title).toBe('Moves – vSphere to VPC');
  });
});

describe('Moves polling', () => {
  test('reads again every 3 s while a move runs', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let n = 0;
    const api = installFakeApi({ 'GET /moves': () => ({ json: [++n === 1 ? record : { ...record, outcome: { status: 'succeeded' } }] }) });
    render(<Moves />);
    await screen.findByText('running');
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3100);
    });
    await waitFor(() => expect(screen.getByText('succeeded')).toBeTruthy());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10000);
    });
    expect(api.called('GET', '/moves')).toHaveLength(2);
  });

  test('does not read again when no move runs', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = installFakeApi({ 'GET /moves': { json: [done] } });
    render(<Moves />);
    await screen.findByRole('link', { name: 'db01' });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10000);
    });
    expect(api.called('GET', '/moves')).toHaveLength(1);
  });

  test('after a failed read waits 3 s, then doubles up to 30 s', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = installFakeApi({ 'GET /moves': { status: 500, json: { error: 'v2vd is not answering', next: 'wait' } } });
    render(<Moves />);
    await screen.findByText('v2vd is not answering');
    const count = () => api.called('GET', '/moves').length;
    expect(count()).toBe(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2900);
    });
    expect(count()).toBe(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(200);
    });
    expect(count()).toBe(2); // after 3 s
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5800);
    });
    expect(count()).toBe(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(count()).toBe(3); // 6 s after the second
    await act(async () => {
      await vi.advanceTimersByTimeAsync(12100); // 12 s
      await vi.advanceTimersByTimeAsync(24100); // 24 s
    });
    expect(count()).toBe(5);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(29500);
    });
    expect(count()).toBe(5); // capped at 30 s, not 48
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(count()).toBe(6);
  });

  test('a failed first read shows the error with a retry', async () => {
    let n = 0;
    installFakeApi({ 'GET /moves': () => (++n === 1 ? { status: 500, json: { error: 'v2vd is not answering', next: 'wait' } } : { json: [done] }) });
    render(<Moves />);
    await screen.findByText('v2vd is not answering');
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByRole('link', { name: 'db01' });
  });

  test('a failed later read keeps the table and says it is not current', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let n = 0;
    installFakeApi({ 'GET /moves': () => (++n === 2 ? { status: 500, json: { error: 'v2vd is not answering', next: 'wait' } } : { json: [record] }) });
    render(<Moves />);
    await screen.findByRole('link', { name: 'app01' });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3100);
    });
    await screen.findByText(/not current/);
    expect(screen.getByRole('link', { name: 'app01' })).toBeTruthy();
  });
});

describe('Export selected moves', () => {
  test('exports the moves whose boxes are ticked, and nothing until one is', async () => {
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: vi.fn() }));
    const fake = installFakeApi({
      'GET /moves': { json: [record, done] },
      'GET /moves/export': { text: 'archive', headers: { 'Content-Disposition': 'attachment; filename="v2v-moves.tar.gz"' } },
    });
    render(<Moves />);
    await screen.findByRole('link', { name: 'db01' });
    const button = screen.getByRole('button', { name: /Export selected/ }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    fireEvent.click(within(screen.getByRole('link', { name: 'db01' }).closest('tr')!).getByRole('checkbox'));
    expect((screen.getByRole('button', { name: /Export selected/ }) as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: /Export selected/ }));
    await waitFor(() => expect(click).toHaveBeenCalled());
    expect(fake.called('GET', '/moves/export')[0].query.getAll('id')).toEqual(['m-0']);
  });

  test('several moves download as one combined archive, from a link in the page that stays until the download starts', async () => {
    // B-8 gap 5: "Export selected (3)" delivered no file
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const seen: { connected: boolean; download: string; href: string }[] = [];
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      seen.push({ connected: this.isConnected, download: this.download, href: this.href });
    });
    const revoke = vi.fn();
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: revoke }));
    const fake = installFakeApi({
      'GET /moves': { json: [record, done] },
      'GET /moves/export': { text: 'archive', headers: { 'Content-Disposition': 'attachment; filename="v2v-records-20261126T100000Z.tar.gz"' } },
    });
    render(<Moves />);
    await screen.findByRole('link', { name: 'db01' });
    fireEvent.click(screen.getByRole('checkbox', { name: /select all/i }));
    fireEvent.click(screen.getByRole('button', { name: 'Export selected (2)' }));
    await waitFor(() => expect(click).toHaveBeenCalledTimes(1));
    expect(fake.called('GET', '/moves/export')).toHaveLength(1);
    expect(fake.called('GET', '/moves/export')[0].query.getAll('id')).toHaveLength(2);
    expect(seen[0]).toEqual({ connected: true, download: 'v2v-records-20261126T100000Z.tar.gz', href: 'blob:x' });
    expect(revoke).not.toHaveBeenCalled();
    vi.advanceTimersByTime(60_000);
    expect(revoke).toHaveBeenCalledWith('blob:x');
    expect(document.querySelectorAll('a[download]')).toHaveLength(0);
    vi.useRealTimers();
  });
});

describe('Moves source column', () => {
  test('names the OVA, Hyper-V and OpenShift Virtualization sources, and an unknown one as it is', async () => {
    const mk = (id: string, name: string, source: string): MoveRecord => ({ ...record, id, plan: { ...plan, vm: { ...plan.vm, name }, source } });
    installFakeApi({ 'GET /moves': { json: [mk('o1', 'ovavm', 'ova'), mk('h1', 'hvvm', 'hyperv'), mk('c1', 'ocvm', 'ocpv'), mk('x1', 'xenvm', 'xen')] } });
    render(<Moves />);
    const rowOf = async (n: string) => (await screen.findByRole('link', { name: n })).closest('tr')!;
    expect((await rowOf('ovavm')).textContent).toContain('OVA file');
    expect((await rowOf('hvvm')).textContent).toContain('Hyper-V');
    expect((await rowOf('ocvm')).textContent).toContain('OpenShift Virtualization');
    expect((await rowOf('xenvm')).textContent).toContain('xen');
    for (const n of ['ovavm', 'hvvm', 'ocvm', 'xenvm']) expect((await rowOf(n)).textContent).not.toContain('vSphere');
  });
});

describe('Moves with several sources', () => {
  const paris: MoveRecord = { ...done, id: 'm-1', sourceName: 'paris-vc', plan: { ...plan, vm: { ...plan.vm, name: 'pa01' } }, started: '2026-11-26T09:00:00Z' };
  const main: MoveRecord = { ...record, id: 'm-2', sourceName: 'vcenter', plan: { ...plan, vm: { ...plan.vm, name: 'ma01' } } };
  const old: MoveRecord = { ...record, id: 'm-3', started: '2026-11-20T10:00:00Z', plan: { ...plan, vm: { ...plan.vm, name: 'ol01' } } };

  test('with two vCenters the list has a Source name column and a Source filter', async () => {
    installFakeApi({ 'GET /moves': { json: [paris, main, old] }, 'GET /sources': { json: twoVCenters } });
    render(<Moves />);
    await screen.findByRole('link', { name: 'pa01' });
    expect(await screen.findByRole('columnheader', { name: 'Source name' })).toBeTruthy();
    expect(screen.getByRole('link', { name: 'pa01' }).closest('tr')!.textContent).toContain('paris-vc');
    expect(screen.getByRole('link', { name: 'ma01' }).closest('tr')!.textContent).toContain('vcenter');
    expect(screen.getByRole('link', { name: 'ol01' }).closest('tr')!.textContent).toContain('before several sources');
    expect(screen.getByLabelText('Source')).toBeTruthy();
  });

  test('the filter keeps the moves of one source', async () => {
    installFakeApi({ 'GET /moves': { json: [paris, main, old] }, 'GET /sources': { json: twoVCenters } });
    render(<Moves />);
    const filter = await screen.findByLabelText('Source');
    fireEvent.change(filter, { target: { value: 'paris-vc' } });
    expect(screen.getByRole('link', { name: 'pa01' })).toBeTruthy();
    expect(screen.queryByRole('link', { name: 'ma01' })).toBeNull();
    expect(screen.queryByRole('link', { name: 'ol01' })).toBeNull();
  });

  test('with one source of each kind the page is as it was: no Source name column, no filter', async () => {
    // ended moves only: the duration of a running move changes with the clock
    const ended = [paris, main, old].map((r) => ({ ...r, ended: '2026-11-29T10:00:00Z', outcome: { status: 'succeeded' } }));
    const withSources = installFakeApi({ 'GET /moves': { json: ended }, 'GET /sources': { json: oneOfEach } });
    const a = render(<Moves />);
    await screen.findByRole('link', { name: 'pa01' });
    await waitFor(() => expect(withSources.called('GET', '/sources')).toHaveLength(1));
    const shown = markup(a.container);
    expect(screen.queryByRole('columnheader', { name: 'Source name' })).toBeNull();
    expect(screen.queryByLabelText('Source')).toBeNull();
    a.unmount();
    installFakeApi({ 'GET /moves': { json: ended } });
    const b = render(<Moves />);
    await screen.findByRole('link', { name: 'pa01' });
    expect(markup(b.container)).toBe(shown);
  });
});
