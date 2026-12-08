import { render, screen } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import { installFakeApi } from '../test/fakeApi';
import Help, { plainTemplate } from './Help';

afterEach(() => vi.unstubAllGlobals());

test('shows the code, the kind and the text of the entry the API answers', async () => {
  const fake = installFakeApi({
    'GET /help/plan-no-subnet': {
      json: { code: 'plan-no-subnet', kind: 'refusal', template: 'the plan names no subnet', link: '/docs/reference/errors/#plan-no-subnet' },
    },
  });
  render(<Help code="plan-no-subnet" />);
  expect(await screen.findByRole('heading', { name: 'plan-no-subnet', level: 1 })).toBeTruthy();
  expect(screen.getByText('refusal')).toBeTruthy();
  expect(screen.getByText('the plan names no subnet')).toBeTruthy();
  expect(fake.called('GET', '/help/plan-no-subnet')).toHaveLength(1);
  expect(document.title).toBe('Help: plan-no-subnet – vSphere to VPC');
});

test('shows each value an entry takes as an ellipsis, so no Go format verb reaches the reader', () => {
  expect(plainTemplate('the subnet %s has %d free addresses, 100%% sure')).toBe('the subnet … has … free addresses, 100% sure');
});

test('an unknown code shows the API\'s own error', async () => {
  installFakeApi({
    'GET /help/nope': { status: 404, json: { error: 'there is no help entry for nope', next: 'list every code with GET /api/v1/help', code: 'help-code-unknown' } },
  });
  render(<Help code="nope" />);
  expect(await screen.findByText('there is no help entry for nope')).toBeTruthy();
  expect(screen.getByText(/list every code with GET/)).toBeTruthy();
});
