import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, test, vi } from 'vitest';
import App from './App';
import HelpNotice from './components/HelpNotice';
import { installFakeApi } from './test/fakeApi';
import { session } from './test/fixtures';

afterEach(() => {
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

// The page was copied from the VBR helper's. Nothing it says may still be about the helper.
const borrowed = /helper|restore wizard|vvr/i;

describe('professional wording', () => {
  test('an information note links with Learn more, a warning with How to fix this', () => {
    render(<HelpNotice kind="info" title="Licence" subtitle="none to pay" help="/docs/reference/errors/#x" />);
    expect(screen.getByRole('link', { name: /Learn more/ })).toBeTruthy();
    render(<HelpNotice kind="warning" title="Warning" subtitle="not scanned" help="/docs/reference/errors/#y" />);
    expect(screen.getByRole('link', { name: /How to fix this/ })).toBeTruthy();
  });

  test('the sign-in page says nothing about the helper, a restore wizard or vvr', async () => {
    installFakeApi({ 'GET /session': { status: 401, json: { error: 'you are not signed in', next: 'sign in' } } });
    render(<App />);
    await screen.findByLabelText('IBM Cloud API key');
    expect(document.body.textContent).not.toMatch(borrowed);
    expect(document.title).not.toMatch(borrowed);
  });

  test('the signed-in shell, the help page and the not-found page say nothing about the helper, a restore wizard or vvr', async () => {
    for (const path of ['/nope', '/help/plan-no-subnet']) {
      window.history.replaceState(null, '', path);
      installFakeApi({
        'GET /session': { json: session },
        'GET /help/plan-no-subnet': { json: { code: 'plan-no-subnet', kind: 'refusal', template: 'the plan names no subnet', link: '' } },
      });
      const { container, unmount } = render(<App />);
      await screen.findByText('neil@example.com');
      await screen.findByText(path === '/nope' ? /There is no page at/ : 'the plan names no subnet');
      expect(container.textContent).not.toMatch(borrowed);
      expect(document.title).not.toMatch(borrowed);
      expect(container.innerHTML).not.toMatch(/\bvvr-/);
      unmount();
    }
  });
});
