import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { installFakeApi } from '../test/fakeApi';
import { plan, savedPlan } from '../test/fixtures';
import Plans from './Plans';

beforeEach(() => window.history.replaceState(null, '', '/plans'));
afterEach(() => vi.unstubAllGlobals());

const older = { ...savedPlan, id: 'old1', created: '2026-11-25T10:00:00Z', createdBy: 'ann@example.com (IBMid-2)', plan: { ...plan, target: { ...plan.target, name: 'app01-new' } } };
const newer = {
  ...savedPlan,
  id: 'new1',
  created: '2026-11-26T12:00:00Z',
  plan: { ...plan, source: 'veeam', vm: { ...plan.vm, name: 'db01' }, target: { ...plan.target, name: 'db01-new', subnet: 'sn-b' }, nics: [{ mac: 'aa' }] },
};

test('lists the saved plans, newest first, with the six columns', async () => {
  installFakeApi({ 'GET /plans': { json: [older, newer] } });
  render(<Plans />);
  await screen.findByText('db01');
  for (const h of ['Machine', 'Source', 'New server', 'Subnet', 'Created', 'Created by']) {
    expect(screen.getByRole('columnheader', { name: h })).toBeTruthy();
  }
  const rows = screen.getAllByRole('row').slice(1);
  expect(rows).toHaveLength(2);
  expect(within(rows[0]).getByText('db01')).toBeTruthy();
  expect(within(rows[0]).getByText('Veeam')).toBeTruthy();
  expect(within(rows[0]).getByText('db01-new')).toBeTruthy();
  expect(within(rows[0]).getByText('sn-b')).toBeTruthy();
  expect(within(rows[1]).getByText('app01')).toBeTruthy();
  expect(within(rows[1]).getByText('app01-new')).toBeTruthy();
  expect(within(rows[1]).getByText('vSphere')).toBeTruthy();
  expect(within(rows[1]).getByText('ann@example.com (IBMid-2)')).toBeTruthy();
});

test('says so when there are no saved plans', async () => {
  installFakeApi({ 'GET /plans': { json: [] } });
  render(<Plans />);
  expect(await screen.findByText('No saved plans yet')).toBeTruthy();
});

test('Check again sends the saved plan unchanged and shows no reason to refuse', async () => {
  const fake = installFakeApi({
    'GET /plans': { json: [newer] },
    'POST /plans/check': { json: { warnings: [{ code: 'w1', message: 'the licence is charged twice', help: '/docs/reference/errors/#w1' }] } },
  });
  render(<Plans />);
  fireEvent.click(await screen.findByRole('button', { name: /^Check again/ }));
  expect(await screen.findByText('No reason to refuse')).toBeTruthy();
  expect(screen.getByText('the licence is charged twice')).toBeTruthy();
  expect(fake.called('POST', '/plans/check')[0].body).toEqual(newer.plan);
});

test('Check again lists every refusal with its help link', async () => {
  installFakeApi({
    'GET /plans': { json: [newer] },
    'POST /plans/check': {
      status: 422,
      json: {
        error: 'the plan was refused',
        next: 'make the plan again',
        refusals: [
          { code: 'plan-no-subnet', message: 'the subnet is gone', help: '/docs/reference/errors/#plan-no-subnet' },
          { code: 'plan-name-taken', message: 'the name is taken', help: '/docs/reference/errors/#plan-name-taken' },
        ],
      },
    },
  });
  render(<Plans />);
  fireEvent.click(await screen.findByRole('button', { name: /^Check again/ }));
  expect(await screen.findByText('the subnet is gone')).toBeTruthy();
  expect(screen.getByText('the name is taken')).toBeTruthy();
  expect(screen.getAllByRole('link', { name: 'How to fix this' })).toHaveLength(2);
  expect(screen.queryByText('No reason to refuse')).toBeNull();
});

test('Open goes to the wizard at Review with the saved plan', async () => {
  installFakeApi({ 'GET /plans': { json: [newer] } });
  render(<Plans />);
  fireEvent.click(await screen.findByRole('link', { name: /^Open/ }));
  await waitFor(() => expect(window.location.pathname + window.location.search).toBe('/plan?saved=new1'));
});

test('a failed read shows the API error with a retry', async () => {
  installFakeApi({ 'GET /plans': { status: 500, json: { error: 'could not read the plans', next: 'try again' } } });
  render(<Plans />);
  expect(await screen.findByText('could not read the plans')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
});

test('each row names its machine to a screen reader, the table has a name, and every state has a heading', async () => {
  installFakeApi({ 'GET /plans': { status: 500, json: { error: 'could not read the plans', next: 'try again' } } });
  const { unmount } = render(<Plans />);
  await screen.findByText('could not read the plans');
  expect(screen.getByRole('heading', { level: 1, name: 'Saved plans' })).toBeTruthy();
  unmount();
  installFakeApi({ 'GET /plans': { json: [older, newer] } });
  render(<Plans />);
  expect(screen.getByRole('heading', { level: 1, name: 'Saved plans' })).toBeTruthy();
  expect(await screen.findByRole('table', { name: 'Saved plans' })).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Check again the plan for db01' })).toBeTruthy();
  expect(screen.getByRole('link', { name: 'Open the plan for app01' })).toBeTruthy();
});

test('names a Hyper-V plan by its own source', async () => {
  installFakeApi({ 'GET /plans': { json: [{ ...newer, plan: { ...newer.plan, source: 'hyperv' } }] } });
  render(<Plans />);
  expect(await screen.findByText('Hyper-V')).toBeTruthy();
  expect(screen.queryByText('vSphere')).toBeNull();
});

test('names an OpenShift Virtualization plan by its own source', async () => {
  installFakeApi({ 'GET /plans': { json: [{ ...newer, plan: { ...newer.plan, source: 'ocpv' } }] } });
  render(<Plans />);
  expect(await screen.findByText('OpenShift Virtualization')).toBeTruthy();
  expect(screen.queryByText('vSphere')).toBeNull();
});
