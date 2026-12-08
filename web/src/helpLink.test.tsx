// Copied from veeam-vpc-restore@14e0e58 web/src/helpLink.test.tsx; changed: a help path opens the page's own /help/<code>, and that page shows its entry with no sign-in; the proposal, restore and restore-detail cases come with the pages that have them.
import { render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import App from './App';
import { ApiError, setCsrf } from './api';
import ErrorNotice from './components/ErrorNotice';
import { helpRoute } from './components/HelpLink';
import { installFakeApi } from './test/fakeApi';

const HELP = '/docs/reference/errors/#';

function expectHelpLink(scope: HTMLElement, code: string, name: RegExp = /How to fix this/) {
  const link = within(scope).getByRole('link', { name }) as HTMLAnchorElement;
  expect(link.getAttribute('href')).toBe('/help/' + code);
  expect(link.getAttribute('target')).toBe('_blank');
  expect(link.getAttribute('rel')).toContain('noopener');
  expect(link.className).toContain('cds--link');
}

const notificationOf = (text: RegExp | string) => screen.getByText(text).closest('.v2v-help-notice') as HTMLElement;

describe('help links in the web page', () => {
  beforeEach(() => setCsrf('c1'));
  afterEach(() => {
    vi.unstubAllGlobals();
    window.history.replaceState(null, '', '/');
  });

  test('the errors reference path from the API becomes the page\'s own help path; any other path is kept', () => {
    expect(helpRoute(HELP + 'plan-no-zone')).toBe('/help/plan-no-zone');
    expect(helpRoute('/somewhere/else')).toBe('/somewhere/else');
  });

  test('an error\'s help path opens /help/<code> in a new tab', () => {
    render(<ErrorNotice error={new ApiError(422, 'the plan names no zone', 'fix it', HELP + 'plan-no-zone')} />);
    expectHelpLink(notificationOf('the plan names no zone'), 'plan-no-zone');
  });

  test('an API error with no help path shows no link', () => {
    render(<ErrorNotice error={new ApiError(500, 'something', 'try again')} />);
    expect(screen.queryByRole('link')).toBeNull();
  });

  test('that page shows its entry when GET /session is 401', async () => {
    window.history.replaceState(null, '', '/help/plan-no-zone');
    installFakeApi({
      'GET /session': { status: 401, json: { error: 'you are not signed in', next: 'sign in' } },
      'GET /help/plan-no-zone': { json: { code: 'plan-no-zone', kind: 'refusal', template: 'the plan names no zone', link: HELP + 'plan-no-zone' } },
    });
    render(<App />);
    expect(await screen.findByRole('heading', { name: 'plan-no-zone', level: 1 })).toBeTruthy();
    expect(screen.getByText('the plan names no zone')).toBeTruthy();
  });

  test('a sign-in error\'s help link points at that public page', async () => {
    window.history.replaceState(null, '', '/');
    installFakeApi({
      'GET /session': { status: 401, json: { error: 'you are not signed in', next: 'sign in' } },
      'POST /session': { status: 401, json: { error: 'IBM Cloud did not accept that API key', next: 'check the key', code: 'api-key-rejected', help: HELP + 'api-key-rejected' } },
    });
    render(<App />);
    const { fireEvent } = await import('@testing-library/react');
    fireEvent.change(await screen.findByLabelText('IBM Cloud API key'), { target: { value: 'k' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    expectHelpLink(await screen.findByText('IBM Cloud did not accept that API key').then((e) => e.closest('.v2v-help-notice') as HTMLElement), 'api-key-rejected');
  });
});
