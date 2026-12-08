import { afterEach, expect, test, vi } from 'vitest';

afterEach(() => {
  sessionStorage.clear();
  vi.resetModules();
});

test('a reload of the tab loads the choices from tab storage, and reset forgets them', async () => {
  vi.resetModules();
  sessionStorage.setItem('v2v-wizard', JSON.stringify({ flow: { source: 'veeam', vm: 'win01' }, step: 2 }));
  const w = await import('./wizard');
  expect(w.getWizard().step).toBe(2);
  expect((w.getWizard().flow as { vm: string }).vm).toBe('win01');
  w.resetWizard();
  expect(sessionStorage.getItem('v2v-wizard')).toBeNull();
  expect(w.getWizard()).toEqual({ flow: null, step: 0 });
});

test('unreadable storage starts empty', async () => {
  vi.resetModules();
  sessionStorage.setItem('v2v-wizard', '{not json');
  const w = await import('./wizard');
  expect(w.getWizard()).toEqual({ flow: null, step: 0 });
});
