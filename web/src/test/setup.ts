// Copied from veeam-vpc-restore@14e0e58 web/src/test/setup.ts; changed: none.
import { cleanup } from '@testing-library/react';
import { afterEach, beforeEach } from 'vitest';
import { resetWizard } from '../wizard';

// jsdom has no ResizeObserver, which Carbon's code snippet uses. A plain assignment, not vi.stubGlobal,
// so a test's vi.unstubAllGlobals() does not remove it.
globalThis.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

// jsdom has no matchMedia, which Carbon's side navigation uses to tell a wide screen from a narrow one. No query
// matches, as on a narrow screen.
window.matchMedia = (query: string) =>
  ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  }) as MediaQueryList;

afterEach(() => cleanup());

// the wizard keeps its choices for the tab; each test starts with none
beforeEach(() => resetWizard());
