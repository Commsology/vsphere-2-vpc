// Copied from veeam-vpc-restore@14e0e58 web/src/App.test.tsx; changed: v2vd's header, routes and wording; help pages show without a sign-in.
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import App from './App';
import { api, setCsrf } from './api';
import { installFakeApi } from './test/fakeApi';
import { session } from './test/fixtures';

beforeEach(() => {
  setCsrf(undefined);
  window.history.replaceState(null, '', '/');
});
afterEach(() => vi.unstubAllGlobals());

const unauthorised = { status: 401, json: { error: 'you are not signed in', next: 'sign in' } };
const entry = { code: 'plan-no-subnet', kind: 'refusal', template: 'the plan names no subnet', link: '/docs/reference/errors/#plan-no-subnet' };

test('shows the sign-in page when GET /session is 401', async () => {
  installFakeApi({ 'GET /session': unauthorised });
  render(<App />);
  await screen.findByLabelText('IBM Cloud API key');
  expect(screen.queryByRole('link', { name: 'Moves' })).toBeNull();
});

test('shows the shell with the e-mail, the version and the navigation when GET /session is 200', async () => {
  installFakeApi({
    'GET /session': { json: session },
    'GET /healthz': { json: { status: 'ok', version: 'v1.2.3' } },
  });
  render(<App />);
  await screen.findByText('neil@example.com');
  expect(await screen.findByText('v1.2.3')).toBeTruthy();
  expect(screen.getAllByText('vSphere to VPC').length).toBeGreaterThan(0);
  expect(screen.getAllByRole('link', { name: 'Moves' }).length).toBeGreaterThan(0);
  expect(screen.queryByRole('link', { name: 'Guide' })).toBeNull();
});

test('signing in moves to the app', async () => {
  installFakeApi({
    'GET /session': unauthorised,
    'POST /session': { json: session },
  });
  render(<App />);
  fireEvent.change(await screen.findByLabelText('IBM Cloud API key'), { target: { value: 'k' } });
  fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
  await screen.findByText('neil@example.com');
});

test('sign out calls DELETE /session with the CSRF token and returns to the sign-in page', async () => {
  const fake = installFakeApi({
    'GET /session': { json: session },
    'DELETE /session': { status: 204 },
  });
  render(<App />);
  await screen.findByText('neil@example.com');
  fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
  await screen.findByLabelText('IBM Cloud API key');
  expect(fake.called('DELETE', '/session')).toHaveLength(1);
  expect(fake.called('DELETE', '/session')[0].headers['x-csrf-token']).toBe('c1');
});

test('a session that ends while the page is open returns to the sign-in page', async () => {
  let n = 0;
  installFakeApi({
    'GET /session': { json: session },
    'GET /moves': () => (++n === 1 ? { json: [] } : { status: 401, json: { error: 'your sign-in has ended after 8 hours', next: 'sign in again' } }),
  });
  render(<App />);
  await screen.findByText('neil@example.com');
  await api.moves().catch(() => {});
  await api.moves().catch(() => {});
  await waitFor(() => expect(screen.getByLabelText('IBM Cloud API key')).toBeTruthy());
  expect(screen.getByText('Your sign-in has expired; sign in again. Moves that are running carry on.')).toBeTruthy();
});

test('the address / goes to /moves', async () => {
  installFakeApi({ 'GET /session': { json: session } });
  render(<App />);
  await waitFor(() => expect(window.location.pathname).toBe('/moves'));
});

test('a page link that does not exist says so and offers the way back', async () => {
  window.history.replaceState(null, '', '/nope');
  installFakeApi({ 'GET /session': { json: session } });
  render(<App />);
  await screen.findByText('There is no page at /nope');
  expect(document.title).toBe('Page not found – vSphere to VPC');
  fireEvent.click(screen.getByRole('link', { name: 'Go to the Moves page' }));
  await waitFor(() => expect(window.location.pathname).toBe('/moves'));
});

test('a help page shows inside the shell when signed in', async () => {
  window.history.replaceState(null, '', '/help/plan-no-subnet');
  installFakeApi({ 'GET /session': { json: session }, 'GET /help/plan-no-subnet': { json: entry } });
  render(<App />);
  await screen.findByText('neil@example.com');
  expect(await screen.findByText('the plan names no subnet')).toBeTruthy();
});

test('a help page shows without a sign-in, and offers none of the signed-in header', async () => {
  window.history.replaceState(null, '', '/help/plan-no-subnet');
  installFakeApi({ 'GET /session': unauthorised, 'GET /help/plan-no-subnet': { json: entry } });
  render(<App />);
  expect(await screen.findByText('the plan names no subnet')).toBeTruthy();
  expect(screen.queryByLabelText('IBM Cloud API key')).toBeNull();
  expect(screen.queryByRole('button', { name: 'Sign out' })).toBeNull();
});

test('the side navigation has a Batches link, and /batches/new and /batches/<id> open their pages', async () => {
  window.history.replaceState(null, '', '/batches/new');
  installFakeApi({
    'GET /session': { json: session },
    'GET /healthz': { json: { status: 'ok', version: 'v1.2.3' } },
    'GET /vsphere/vms': { json: [] },
    'GET /mappings': { json: [] },
    'GET /batches/b9': { json: { id: 'b9', created: '2026-11-27T10:00:00Z', finished: true, entries: [] } },
  });
  render(<App />);
  await screen.findByRole('heading', { name: 'Start a batch' });
  const links = screen.getAllByRole('link', { name: 'Batches' });
  expect(links.some((l) => l.getAttribute('href') === '/batches')).toBe(true);
  fireEvent.click(links.find((l) => l.getAttribute('href') === '/batches')!);
  await waitFor(() => expect(window.location.pathname).toBe('/batches'));
});

test('a batch opens at /batches/<id>', async () => {
  window.history.replaceState(null, '', '/batches/b9');
  installFakeApi({
    'GET /session': { json: session },
    'GET /healthz': { json: { status: 'ok', version: 'v1.2.3' } },
    'GET /batches/b9': { json: { id: 'b9', created: '2026-11-27T10:00:00Z', finished: true, entries: [] } },
  });
  render(<App />);
  await screen.findByRole('heading', { name: 'Batch b9' });
});

test('the side navigation has a Mappings link, and the mapping pages open at /mappings, /mappings/new and /mappings/<name>', async () => {
  window.history.replaceState(null, '', '/mappings');
  installFakeApi({
    'GET /session': { json: session },
    'GET /healthz': { json: { status: 'ok', version: 'v1.2.3' } },
    'GET /mappings': { json: [{ name: 'lab' }] },
    'GET /mappings/lab': { json: { name: 'lab' } },
    'GET /settings': { json: { defaultRegion: 'eu-de' } },
    'GET /vpc/subnets': { json: [] },
  });
  render(<App />);
  await screen.findByRole('link', { name: 'lab' });
  expect(screen.getAllByRole('link', { name: 'Mappings' }).some((l) => l.getAttribute('href') === '/mappings')).toBe(true);
  fireEvent.click(screen.getByRole('link', { name: 'lab' }));
  await screen.findByRole('heading', { name: 'Mapping lab' });
  window.history.pushState(null, '', '/mappings/new');
  window.dispatchEvent(new PopStateEvent('popstate'));
  await screen.findByRole('heading', { name: 'Create a mapping' });
});

test('the side navigation has a Sources link, and /sources opens the Sources view', async () => {
  window.history.replaceState(null, '', '/sources');
  installFakeApi({
    'GET /session': { json: session },
    'GET /healthz': { json: { status: 'ok', version: 'v1.2.3' } },
    'GET /sources': { json: [] },
  });
  render(<App />);
  await screen.findByRole('heading', { name: 'Sources' });
  expect(screen.getAllByRole('link', { name: 'Sources' }).some((l) => l.getAttribute('href') === '/sources')).toBe(true);
});

test('the side navigation links to the interactive API reference that v2vd serves, in a new tab', async () => {
  installFakeApi({ 'GET /session': { json: session } });
  render(<App />);
  await screen.findByText('neil@example.com');
  const link = screen.getAllByRole('link', { name: 'API reference' })[0] as HTMLAnchorElement;
  expect(link.getAttribute('href')).toBe('/api/docs');
  expect(link.getAttribute('target')).toBe('_blank');
  expect(link.getAttribute('rel')).toContain('noopener');
});
