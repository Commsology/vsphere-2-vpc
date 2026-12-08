import { fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { installFakeApi } from '../test/fakeApi';
import { twoVCenters } from '../test/fixtures';
import Sources from './Sources';

beforeEach(() => window.history.replaceState(null, '', '/sources'));
afterEach(() => vi.unstubAllGlobals());

const cell = (name: string, col: number) => within(screen.getByText(name).closest('tr')!).getAllByRole('cell')[col].textContent;

test('lists each source with its kind, address, certificate rule, reachability, default and state', async () => {
  installFakeApi({ 'GET /sources': { json: twoVCenters } });
  render(<Sources />);
  await screen.findByText('paris-vc');
  for (const h of ['Name', 'Kind', 'Address', 'Certificate', 'Reachable', 'Default', 'State']) expect(screen.getByRole('columnheader', { name: h })).toBeTruthy();
  expect(cell('paris-vc', 1)).toBe('vCenter');
  expect(cell('paris-vc', 2)).toBe('paris.example');
  expect(cell('paris-vc', 3)).toBe('pinned thumbprint');
  expect(cell('paris-vc', 4)).toContain('Reachable');
  expect(cell('paris-vc', 5)).toBe('No');
  expect(cell('vbr', 1)).toBe('Veeam');
  expect(cell('vbr', 5)).toBe('Yes');
  expect(cell('vbr', 6)).toBe('active');
});

test('a source that does not answer has a red tag with the problem', async () => {
  installFakeApi({ 'GET /sources': { json: [{ ...twoVCenters[1], reachable: false, problem: 'connection refused' }, twoVCenters[0]] } });
  render(<Sources />);
  const tag = await screen.findByText('Not reachable');
  expect(tag.closest('.cds--tag')?.className).toContain('cds--tag--red');
  expect(screen.getByText(/connection refused/)).toBeTruthy();
  expect(document.querySelectorAll('.cds--tag--green')).toHaveLength(1);
});

test('a source with no check says so, and is not red', async () => {
  installFakeApi({ 'GET /sources': { json: [{ ...twoVCenters[0], reachable: undefined, checkedAt: undefined }] } });
  render(<Sources />);
  const tag = await screen.findByText('Not checked');
  expect(tag.closest('.cds--tag')?.className).not.toContain('red');
});

test('shows a failure with Retry, and has its own title', async () => {
  let n = 0;
  installFakeApi({ 'GET /sources': () => (++n === 1 ? { status: 503, json: { error: 'v2vd has no sources', next: 'wait' } } : { json: twoVCenters }) });
  render(<Sources />);
  await screen.findByText('v2vd has no sources');
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
  await screen.findByText('paris-vc');
  expect(document.title).toBe('Sources – vSphere to VPC');
});
