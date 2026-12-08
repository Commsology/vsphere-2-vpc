import { render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, test, vi } from 'vitest';
import { installFakeApi } from '../test/fakeApi';
import { settings } from '../test/fixtures';
import Settings from './Settings';

afterEach(() => vi.unstubAllGlobals());

const value = (label: string) => within(screen.getByText(label).closest('tr')!).getAllByRole('cell')[1].textContent;

describe('Settings page', () => {
  test('shows each field of the settings', async () => {
    installFakeApi({ 'GET /settings': { json: settings } });
    render(<Settings />);
    await screen.findByText('Access group');
    expect(value('vCenter')).toBe('vc.example');
    expect(value('VBR server')).toBe('vbr.example');
    expect(value('Default region')).toBe('eu-de');
    expect(value('Default worker profile')).toBe('bx2-4x16');
    expect(value('Default worker boot disk')).toBe('50 GB');
    expect(value('Cold and warm moves at once')).toBe('1');
    expect(value('Veeam moves at once per VBR server')).toBe('2');
    expect(value('Private endpoints')).toBe('No');
    expect(value('Version')).toBe('v1.2.3');
  });

  test('shows the default tags, or None', async () => {
    installFakeApi({ 'GET /settings': { json: { ...settings, defaultTags: ['project:vsphere-2-vpc', 'owner:ops'] } } });
    const { unmount } = render(<Settings />);
    await screen.findByText('Default tags');
    expect(value('Default tags')).toBe('project:vsphere-2-vpc, owner:ops');
    unmount();
    installFakeApi({ 'GET /settings': { json: { ...settings, defaultTags: [] } } });
    render(<Settings />);
    await screen.findByText('Default tags');
    expect(value('Default tags')).toBe('None');
  });

  test('shows the access group id', async () => {
    installFakeApi({ 'GET /settings': { json: settings } });
    render(<Settings />);
    await screen.findByText('Access group');
    expect(value('Access group')).toBe('AccessGroupId-1');
  });

  test('says "Not set" for a source with no settings', async () => {
    installFakeApi({ 'GET /settings': { json: { ...settings, vcenter: '', vbr: '', accessGroup: '' } } });
    render(<Settings />);
    await screen.findByText('vCenter');
    expect(value('vCenter')).toBe('Not set');
    expect(value('VBR server')).toBe('Not set');
    expect(value('Hyper-V host')).toBe('Not set');
    expect(value('OpenShift cluster')).toBe('Not set');
    expect(value('Access group')).toBe('Not set');
  });

  test('is read-only', async () => {
    installFakeApi({ 'GET /settings': { json: settings } });
    render(<Settings />);
    await screen.findByText('Access group');
    expect(screen.queryAllByRole('textbox')).toHaveLength(0);
    expect(screen.queryAllByRole('button')).toHaveLength(0);
  });

  test('shows a failure with the next step and has its own title', async () => {
    installFakeApi({ 'GET /settings': { status: 503, json: { error: 'v2vd has no settings', next: 'tell the administrator' } } });
    render(<Settings />);
    await screen.findByText('v2vd has no settings');
    expect(screen.getByText(/administrator/)).toBeTruthy();
    expect(document.title).toBe('Settings – vSphere to VPC');
  });
});
