import { fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { installFakeApi } from '../test/fakeApi';
import Batches from './Batches';

const view = (id: string, created: string, finished: boolean, extra = {}) => ({
  id,
  created,
  finished,
  entries: [
    { index: 1, wave: 1, mode: 'cold', vm: 'app01', moveID: 'm1', state: 'started', status: finished ? 'succeeded' : 'running' },
    { index: 2, wave: 2, mode: 'warm', vm: 'db01', state: 'waiting' },
  ],
  ...extra,
});

beforeEach(() => window.history.replaceState(null, '', '/batches'));
afterEach(() => vi.unstubAllGlobals());

test('lists the batches, each linked to its page', async () => {
  installFakeApi({ 'GET /batches': { json: [view('b0', '2026-11-27T09:00:00Z', true), view('b1', '2026-11-27T10:00:00Z', false)] } });
  render(<Batches />);
  const link = await screen.findByRole('link', { name: 'b1' });
  expect(link.closest('tr')!.textContent).toContain('running');
  expect(screen.getByRole('link', { name: 'b0' }).closest('tr')!.textContent).toContain('finished');
  expect(link.closest('tr')!.textContent).toContain('2');
  fireEvent.click(link);
  expect(window.location.pathname).toBe('/batches/b1');
});

test('an empty list links to Start a batch', async () => {
  installFakeApi({ 'GET /batches': { json: [] } });
  render(<Batches />);
  await screen.findByText('No batches yet');
  expect(screen.getAllByRole('link', { name: 'Start a batch' })[0].getAttribute('href')).toBe('/batches/new');
});

test('a cancelled batch says so', async () => {
  installFakeApi({ 'GET /batches': { json: [view('b2', '2026-11-27T10:00:00Z', true, { cancelled: true })] } });
  render(<Batches />);
  expect((await screen.findByRole('link', { name: 'b2' })).closest('tr')!.textContent).toContain('cancelled');
});
