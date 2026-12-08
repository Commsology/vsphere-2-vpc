// Copied from veeam-vpc-restore@14e0e58 web/src/wizard.ts; changed: the tab-storage key is v2v-wizard, the wizard is the plan wizard's, and getWizard reads it outside a component.
import { useSyncExternalStore } from 'react';
import type { Flow } from './pages/plan/flow';

// The plan wizard's choices live here, outside the pages, so an expired session, a new sign-in or a visit to another
// page does not lose them. They are also kept in the tab's session storage, which the browser drops when the tab
// closes. Nothing secret is stored: the API key never is, and neither is an OVA link, whose query string can be a signature.

const storageKey = 'v2v-wizard';

export interface Wizard {
  flow: Flow | null;
  step: number;
}

const empty: Wizard = { flow: null, step: 0 };

function load(): Wizard {
  try {
    const raw = window.sessionStorage.getItem(storageKey);
    if (raw) {
      const s = JSON.parse(raw) as Wizard;
      if (s && typeof s.step === 'number') return { flow: s.flow ?? null, step: s.step };
    }
  } catch {
    // storage blocked or unreadable: start empty
  }
  return empty;
}

let state: Wizard = load();
const listeners = new Set<() => void>();

function save() {
  try {
    if (state.flow === null) window.sessionStorage.removeItem(storageKey);
    else window.sessionStorage.setItem(storageKey, JSON.stringify(state, (key, value) => (key === 'ovaUrl' ? undefined : value)));
  } catch {
    // the wizard still works from memory
  }
}

export function getWizard(): Wizard {
  return state;
}

export function setWizard(next: (w: Wizard) => Wizard) {
  state = next(state);
  save();
  listeners.forEach((l) => l());
}

/** Forgets every choice: after a move starts, and when the person signs out. */
export function resetWizard() {
  setWizard(() => empty);
}

export function useWizard(): Wizard {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => state,
  );
}
