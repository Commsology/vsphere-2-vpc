// Copied from veeam-vpc-restore@14e0e58 web/src/fieldHelp.test.tsx; changed: the keys of this page's fields, and a link only where v2vd serves the page.
import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, test } from 'vitest';
import FieldHelp from './components/FieldHelp';
import { bitlockerSuspendWarning, fieldHelp, type FieldHelpEntry, type FieldKey } from './fieldHelp';

const keys = Object.keys(fieldHelp) as FieldKey[];
const entry = (k: FieldKey): FieldHelpEntry => fieldHelp[k];

describe('field help text', () => {
  test('covers the fields people get wrong', () => {
    expect([...keys].sort()).toEqual(['acceptDoubleCharge', 'allowTurnOff', 'bitlockerAfterMove', 'fixedIP', 'licence', 'ovaChecksum', 'ovaLink', 'profile', 'securityGroup', 'stockImage', 'stopSource', 'stopSourceOCPV', 'workerSecurityGroup']);
  });

  test.each(keys)('%s is one or two plain sentences, linked only to a page v2vd serves', (k) => {
    const sentences = entry(k).text.split(/(?<=\.)\s+/).filter(Boolean);
    expect(sentences.length).toBeGreaterThanOrEqual(1);
    expect(sentences.length).toBeLessThanOrEqual(2);
    if (entry(k).href) expect(entry(k).href).toMatch(/^\/help\/[a-z-]+$/);
  });

  test.each(keys)('%s opens a toggletip with its text and a visible icon', (k) => {
    render(<FieldHelp field={k} />);
    const button = screen.getByRole('button', { name: `About ${entry(k).name}` });
    expect(button.querySelector('svg')).not.toBeNull();
    fireEvent.click(button);
    expect(screen.getByText(entry(k).text)).toBeTruthy();
    const link = screen.queryByRole('link', { name: /Learn more/ }) as HTMLAnchorElement | null;
    if (entry(k).href) {
      expect(link?.getAttribute('href')).toBe(entry(k).href);
      expect(link?.getAttribute('rel')).toContain('noopener');
    } else expect(link).toBeNull();
  });

  test('the licence help says when IBM charges and what keep needs', () => {
    expect(fieldHelp.licence.text).toMatch(/stock image/);
    expect(fieldHelp.licence.text).toMatch(/BYOL/);
  });

  test('the BitLocker help says what suspend means, and the full warning names every consequence', () => {
    expect(fieldHelp.bitlockerAfterMove.text).toMatch(/suspend/);
    expect(fieldHelp.bitlockerAfterMove.text).toMatch(/unprotected/);
    for (const want of [/suspended/, /still encrypted|stays encrypted/, /unprotected/, /anyone who can read/i, /compliance/, /bare metal/, /TPM/, /VNC console/]) {
      expect(bitlockerSuspendWarning).toMatch(want);
    }
    expect(bitlockerSuspendWarning).not.toMatch(/decrypt/);
  });
});
