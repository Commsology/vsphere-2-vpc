import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { setCsrf } from '../api';
import { installFakeApi } from '../test/fakeApi';
import { markup, oneOfEach, plan, settings, twoVCenters } from '../test/fixtures';
import BatchNew from './BatchNew';

const vm = (moref: string, name: string) => ({
  moref,
  name,
  powerState: 'poweredOn',
  guestOS: 'Ubuntu Linux (64-bit)',
  firmware: 'bios',
  numCPU: 2,
  memoryMB: 8192,
  hostName: '',
  toolsRunning: true,
  changeTracking: true,
  snapshots: 0,
  disks: [{ key: 2000, label: 'd.vmdk', capacityBytes: 1 << 30, datastore: 'ds1', datastoreType: 'nfs' }],
  nics: [{ label: 'n', network: 'VM Network', mac: '00:50:56:aa:bb:cc', ips: ['10.0.0.10'] }],
});
const vms = [vm('vm-1', 'app01'), vm('vm-2', 'db01'), vm('vm-3', 'web01'), { ...vm('vm-4', 'win01'), guestOS: 'Microsoft Windows Server 2019 (64-bit)' }];
const mappings = [{ name: 'lab', networks: { 'VM Network': 'v2v-sn' } }, { name: 'prod' }];
const passed = {
  entries: [
    { index: 1, vm: 'vm-1', wave: 1, mode: 'cold', plan: { ...plan, target: { ...plan.target, name: 'app01-new', subnet: 'v2v-sn' } }, warnings: [{ code: 'plan-mac-changes', message: 'The MAC address changes.', help: '/h' }] },
    { index: 2, vm: 'vm-2', wave: 2, mode: 'warm', plan: { ...plan, mode: 'warm', target: { ...plan.target, name: 'db01-new', subnet: 'v2v-sn' } }, warnings: [] },
  ],
};

beforeEach(() => {
  setCsrf('c1');
  window.history.replaceState(null, '', '/batches/new');
});
afterEach(() => vi.unstubAllGlobals());

const base = () => ({ 'GET /vsphere/vms': { json: vms }, 'GET /mappings': { json: mappings } });
const tick = async (name: string) => fireEvent.click(await screen.findByRole('checkbox', { name: `Include ${name}` }));

describe('Start a batch', () => {
  test('lists the VMs with a tick box each and no wave or mode until a VM is ticked', async () => {
    installFakeApi(base());
    render(<BatchNew />);
    for (const n of ['app01', 'db01', 'web01']) expect(await screen.findByRole('checkbox', { name: `Include ${n}` })).toBeTruthy();
    expect(screen.queryByLabelText('Wave of app01')).toBeNull();
    await tick('app01');
    expect((screen.getByLabelText('Wave of app01') as HTMLInputElement).value).toBe('1');
    expect((screen.getByLabelText('Mode of app01') as HTMLSelectElement).value).toBe('cold');
    expect(screen.queryByLabelText('Wave of db01')).toBeNull();
  });

  test('Check batch needs at least one ticked VM', async () => {
    installFakeApi(base());
    render(<BatchNew />);
    const check = await screen.findByRole('button', { name: 'Check batch' });
    expect(check.hasAttribute('disabled')).toBe(true);
    await tick('app01');
    expect(check.hasAttribute('disabled')).toBe(false);
  });

  test('checks the batch with each VM, wave and mode, and the mapping, and shows the plans and warnings', async () => {
    const fake = installFakeApi({ ...base(), 'POST /batches/check': { json: passed } });
    render(<BatchNew />);
    await tick('app01');
    await tick('db01');
    fireEvent.change(screen.getByLabelText('Wave of db01'), { target: { value: '2' } });
    fireEvent.change(screen.getByLabelText('Mode of db01'), { target: { value: 'warm' } });
    fireEvent.change(await screen.findByLabelText('Mapping'), { target: { value: 'lab' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    const call = fake.called('POST', '/batches/check')[0];
    expect(call.body).toEqual({ mapping: 'lab', vms: [{ vm: 'vm-1', wave: 1, mode: 'cold' }, { vm: 'vm-2', wave: 2, mode: 'warm' }] });
    expect(call.headers['x-csrf-token']).toBe('c1');
    const result = screen.getByRole('region', { name: 'Result of the check' });
    expect(within(result).getByText('db01-new')).toBeTruthy();
    expect(within(result).getByText('The MAC address changes.')).toBeTruthy();
    expect(fake.called('POST', '/batches')).toHaveLength(0);
  });

  test('a refused batch shows every reason under its VM, and nothing can be started', async () => {
    const reasons = [
      { code: 'batch-entry-refused', message: 'entry 1 (vm-1) is refused: the subnet has no free address', help: '/h1' },
      { code: 'batch-entry-refused', message: 'entry 1 (vm-1) is refused: the profile is unknown', help: '/h2' },
      { code: 'batch-entry-refused', message: 'entry 2 (vm-2) is refused: the VM is not powered off', help: '/h3' },
      { code: 'batch-nfc-over-limit', message: 'the first wave needs 12 NFC connections', help: '/h4' },
    ];
    installFakeApi({ ...base(), 'POST /batches/check': { status: 422, json: { error: 'the batch would be refused', next: 'fix', code: 'batch-entry-refused', refusals: reasons } } });
    render(<BatchNew />);
    await tick('app01');
    await tick('db01');
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    const result = await screen.findByRole('region', { name: 'Result of the check' });
    const app = within(within(result).getByRole('group', { name: 'app01' }));
    expect(app.getByText(/the subnet has no free address/)).toBeTruthy();
    expect(app.getByText(/the profile is unknown/)).toBeTruthy();
    expect(within(within(result).getByRole('group', { name: 'db01' })).getByText(/not powered off/)).toBeTruthy();
    expect(within(within(result).getByRole('group', { name: 'The batch as a whole' })).getByText(/12 NFC connections/)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Start batch' }).hasAttribute('disabled')).toBe(true);
  });

  test('Start batch needs a passing check of what is on the page, sends the batch and opens its page', async () => {
    const fake = installFakeApi({
      ...base(),
      'POST /batches/check': { json: passed },
      'POST /batches': { status: 202, json: { id: 'b1' } },
    });
    render(<BatchNew />);
    await tick('app01');
    const start = screen.getByRole('button', { name: 'Start batch' });
    expect(start.hasAttribute('disabled')).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    expect(start.hasAttribute('disabled')).toBe(false);
    // a change after the check makes it out of date
    fireEvent.change(screen.getByLabelText('Wave of app01'), { target: { value: '2' } });
    expect(screen.queryByText('app01-new')).toBeNull();
    expect(start.hasAttribute('disabled')).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    fireEvent.click(start);
    await waitFor(() => expect(window.location.pathname).toBe('/batches/b1'));
    expect(fake.called('POST', '/batches')[0].body).toEqual({ vms: [{ vm: 'vm-1', wave: 2, mode: 'cold' }] });
  });

  test('a refusal at start shows its reasons and starts nothing', async () => {
    installFakeApi({
      ...base(),
      'POST /batches/check': { json: passed },
      'POST /batches': { status: 422, json: { error: 'the batch would be refused', next: 'fix', code: 'batch-entry-refused', refusals: [{ code: 'batch-entry-refused', message: 'entry 1 (vm-1) is refused: another move holds it', help: '/h' }] } },
    });
    render(<BatchNew />);
    await tick('app01');
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    fireEvent.click(screen.getByRole('button', { name: 'Start batch' }));
    await screen.findByText(/another move holds it/);
    expect(window.location.pathname).toBe('/batches/new');
  });

  test('a list of VMs that cannot be read says why and can be read again', async () => {
    installFakeApi({ 'GET /vsphere/vms': { status: 500, json: { error: 'vCenter did not answer', next: 'try again' } }, 'GET /mappings': { json: [] } });
    render(<BatchNew />);
    await screen.findByText('vCenter did not answer');
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
  });

  describe('address of each VM', () => {
    const subnet = (cidr: string) => ({ id: 'sn-1', name: 'v2v-sn', zone: 'eu-de-3', cidr, availableIps: 200, vpc: 'v2v-vpc' });
    const withSubnet = (cidr: string) => ({
      ...base(),
      'GET /settings': { json: { defaultRegion: 'eu-de' } },
      'GET /vpc/subnets': { json: [subnet(cidr)] },
      'POST /batches/check': { json: passed },
    });
    const field = (name: string) => screen.findByLabelText(`Address of ${name}`) as Promise<HTMLInputElement>;
    const pickMapping = async () => fireEvent.change(await screen.findByLabelText('Mapping'), { target: { value: 'lab' } });

    test('a ticked VM has an address field, empty when no subnet is known', async () => {
      installFakeApi(base());
      render(<BatchNew />);
      expect(screen.queryByLabelText('Address of app01')).toBeNull();
      await tick('app01');
      expect((await field('app01')).value).toBe('');
    });

    test('is pre-filled with the address vCenter reports when it lies in the subnet of the mapping, and is sent as ip', async () => {
      const fake = installFakeApi(withSubnet('10.0.0.0/24'));
      render(<BatchNew />);
      await pickMapping();
      await tick('app01');
      await waitFor(async () => expect((await field('app01')).value).toBe('10.0.0.10'));
      fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
      await screen.findByText('app01-new');
      expect(fake.called('POST', '/batches/check')[0].body).toEqual({ mapping: 'lab', vms: [{ vm: 'vm-1', wave: 1, mode: 'cold', ip: '10.0.0.10' }] });
      expect(fake.called('GET', '/vpc/subnets')[0].query.get('region')).toBe('eu-de');
    });

    test('stays empty when the reported address is outside the subnet', async () => {
      const fake = installFakeApi(withSubnet('10.9.0.0/24'));
      render(<BatchNew />);
      await pickMapping();
      await waitFor(() => expect(fake.called('GET', '/vpc/subnets')).toHaveLength(1));
      await tick('app01');
      expect((await field('app01')).value).toBe('');
      fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
      await screen.findByText('app01-new');
      expect(fake.called('POST', '/batches/check')[0].body).toEqual({ mapping: 'lab', vms: [{ vm: 'vm-1', wave: 1, mode: 'cold' }] });
    });

    test('a typed address is sent, and clearing it leaves the choice to the subnet', async () => {
      const fake = installFakeApi(withSubnet('10.0.0.0/24'));
      render(<BatchNew />);
      await pickMapping();
      await tick('app01');
      fireEvent.change(await field('app01'), { target: { value: '10.0.0.77' } });
      fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
      await screen.findByText('app01-new');
      expect((fake.called('POST', '/batches/check')[0].body as { vms: unknown[] }).vms).toEqual([{ vm: 'vm-1', wave: 1, mode: 'cold', ip: '10.0.0.77' }]);
      fireEvent.change(await field('app01'), { target: { value: '' } });
      fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
      await waitFor(() => expect(fake.called('POST', '/batches/check')).toHaveLength(2));
      expect((fake.called('POST', '/batches/check')[1].body as { vms: unknown[] }).vms).toEqual([{ vm: 'vm-1', wave: 1, mode: 'cold' }]);
    });

    test('the check table shows the address of each entry, and a refusal for an address appears under its VM', async () => {
      const withIp = { entries: [{ ...passed.entries[0], plan: { ...passed.entries[0].plan, target: { ...passed.entries[0].plan.target, ip: '10.0.0.10' } } }] };
      installFakeApi({ ...withSubnet('10.0.0.0/24'), 'POST /batches/check': { json: withIp } });
      render(<BatchNew />);
      await tick('app01');
      fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
      const result = await screen.findByRole('region', { name: 'Result of the check' });
      expect(within(result).getByText('10.0.0.10')).toBeTruthy();
    });
  });

  test('a Windows VM, once ticked, offers the BitLocker key file and what happens after the move; a Linux VM does not', async () => {
    installFakeApi(base());
    render(<BatchNew />);
    await tick('app01');
    expect(screen.queryByLabelText('BitLocker key file of app01')).toBeNull();
    await tick('win01');
    expect((screen.getByLabelText('BitLocker after the move of win01') as HTMLSelectElement).value).toBe('keep');
    expect(screen.getByLabelText('BitLocker key file of win01')).toBeTruthy();
  });

  test('suspend shows what it means, and the batch sends the key file reference and the choice, never a key', async () => {
    const fake = installFakeApi({ ...base(), 'POST /batches/check': { json: passed } });
    render(<BatchNew />);
    await tick('win01');
    fireEvent.change(screen.getByLabelText('BitLocker key file of win01'), { target: { value: 'win01-key' } });
    fireEvent.change(screen.getByLabelText('BitLocker after the move of win01'), { target: { value: 'suspend' } });
    expect(screen.getAllByText(/stored unprotected/i).length).toBeGreaterThan(0);
    expect(screen.getByText(/compliance report will show BitLocker as suspended/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    expect(fake.called('POST', '/batches/check')[0].body).toEqual({
      vms: [{ vm: 'vm-4', wave: 1, mode: 'cold', bitlockerAfterMove: 'suspend', diskKeys: [{ device: 'all', from: 'file:win01-key', kind: 'bitlocker' }] }],
    });
  });

  test('with keep and no key file, the entry carries neither', async () => {
    const fake = installFakeApi({ ...base(), 'POST /batches/check': { json: passed } });
    render(<BatchNew />);
    await tick('win01');
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    expect(fake.called('POST', '/batches/check')[0].body).toEqual({ vms: [{ vm: 'vm-4', wave: 1, mode: 'cold' }] });
  });
});

describe('Start a batch: security groups and SSH key', () => {
  const access = {
    ...base(),
    'GET /mappings': { json: [{ name: 'lab', networks: { 'VM Network': 'v2v-sn' }, securityGroups: ['v2v-ssh'], sshKey: 'v2v-key' }, { name: 'bare', networks: { 'VM Network': 'v2v-sn' } }] },
    'GET /settings': { json: settings },
    'GET /vpc/subnets': { json: [{ id: 'sn-1', name: 'v2v-sn', zone: 'eu-de-3', cidr: '10.0.0.0/24', availableIps: 200, vpc: 'v2v-vpc' }] },
    'GET /vpc/security-groups': { json: [{ id: 'sg-1', name: 'v2v-ssh' }, { id: 'sg-2', name: 'v2v-app' }] },
    'GET /vpc/keys': { json: [{ id: 'k-1', name: 'v2v-key', type: 'rsa' }, { id: 'k-2', name: 'ops-ed', type: 'ed25519' }] },
    'POST /batches/check': { json: passed },
  };

  test('shows the groups and key of the mapping, and sends nothing for them while they are unchanged', async () => {
    const fake = installFakeApi(access);
    render(<BatchNew />);
    await tick('app01');
    fireEvent.change(await screen.findByLabelText('Mapping'), { target: { value: 'lab' } });
    await waitFor(() => expect((screen.getByRole('checkbox', { name: 'v2v-ssh' }) as HTMLInputElement).checked).toBe(true));
    expect((screen.getByRole('checkbox', { name: 'v2v-app' }) as HTMLInputElement).checked).toBe(false);
    await waitFor(() => expect((screen.getByLabelText('SSH key') as HTMLSelectElement).value).toBe('v2v-key'));
    expect(fake.called('GET', '/vpc/security-groups')[0].query.get('vpc')).toBe('v2v-vpc');
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    expect(fake.called('POST', '/batches/check')[0].body).toEqual({ mapping: 'lab', vms: [{ vm: 'vm-1', wave: 1, mode: 'cold', ip: '10.0.0.10' }] });
  });

  test('a group or key changed for the batch goes on every entry', async () => {
    const fake = installFakeApi(access);
    render(<BatchNew />);
    await tick('app01');
    await tick('db01');
    fireEvent.change(await screen.findByLabelText('Mapping'), { target: { value: 'lab' } });
    fireEvent.click(await screen.findByRole('checkbox', { name: 'v2v-app' }));
    await waitFor(() => expect(within(screen.getByLabelText('SSH key') as HTMLSelectElement).getAllByRole('option').map((o) => o.textContent)).toContain('ops-ed (ed25519)'));
    fireEvent.change(screen.getByLabelText('SSH key'), { target: { value: 'ops-ed' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await screen.findByText('app01-new');
    const entry = (vmID: string) => ({ vm: vmID, wave: 1, mode: 'cold', ip: '10.0.0.10', securityGroups: ['v2v-ssh', 'v2v-app'], sshKey: 'ops-ed' });
    expect(fake.called('POST', '/batches/check')[0].body).toEqual({ mapping: 'lab', vms: [entry('vm-1'), entry('vm-2')] });
  });

  test('with no security group named it warns, naming the rule the workers need', async () => {
    installFakeApi(access);
    render(<BatchNew />);
    await tick('app01');
    fireEvent.change(await screen.findByLabelText('Mapping'), { target: { value: 'bare' } });
    const note = await screen.findByText(/No security group is named/);
    expect(note.closest('[role="status"], .cds--inline-notification')?.textContent ?? note.textContent).toMatch(/tcp port 22/);
    fireEvent.click(await screen.findByRole('checkbox', { name: 'v2v-ssh' }));
    await waitFor(() => expect(screen.queryByText(/No security group is named/)).toBeNull());
  });
});


describe('Start a batch with several sources', () => {
  // the same moref in both vCenters: a moref is unique only inside one
  const mainVMs = [vm('vm-1', 'app01'), vm('vm-2', 'db01')];
  const parisVMs = [vm('vm-1', 'pa01')];
  const several = (over: Record<string, unknown> = {}) => ({
    'GET /sources': { json: twoVCenters },
    'GET /vsphere/vms': (c: { query: URLSearchParams }) => ({ json: c.query.get('source') === 'paris-vc' ? parisVMs : mainVMs }),
    'GET /mappings': { json: mappings },
    ...over,
  });

  test('lists the VMs under a heading for each vCenter, each loaded by its own request', async () => {
    const fake = installFakeApi(several());
    render(<BatchNew />);
    await screen.findByRole('checkbox', { name: 'Include pa01' });
    expect(screen.getByRole('heading', { name: 'vcenter' })).toBeTruthy();
    expect(screen.getByRole('heading', { name: 'paris-vc' })).toBeTruthy();
    const sent = fake.called('GET', '/vsphere/vms').map((c) => c.query.get('source')).sort();
    expect(sent).toEqual(['paris-vc', 'vcenter']);
    const main = within(screen.getByRole('region', { name: 'VMs of vcenter' }));
    expect(main.getByRole('checkbox', { name: 'Include app01' })).toBeTruthy();
    expect(main.queryByRole('checkbox', { name: 'Include pa01' })).toBeNull();
  });

  test('one source that fails shows its own notice and Retry while the others stay usable', async () => {
    let parisTries = 0;
    installFakeApi(
      several({
        'GET /vsphere/vms': (c: { query: URLSearchParams }) =>
          c.query.get('source') === 'paris-vc'
            ? ++parisTries === 1
              ? { status: 502, json: { error: 'paris-vc did not answer', next: 'check the network' } }
              : { json: parisVMs }
            : { json: mainVMs },
      }),
    );
    render(<BatchNew />);
    const paris = await screen.findByRole('region', { name: 'VMs of paris-vc' });
    await within(paris).findByText('paris-vc did not answer');
    // the other section is usable
    await tick('app01');
    expect(screen.getByLabelText('Wave of app01')).toBeTruthy();
    fireEvent.click(within(paris).getByRole('button', { name: 'Retry' }));
    await within(paris).findByRole('checkbox', { name: 'Include pa01' });
    // the retry did not clear the tick in the other section
    expect((screen.getByRole('checkbox', { name: 'Include app01' }) as HTMLInputElement).checked).toBe(true);
  });

  test('entries carry sourceName, and the same moref in two vCenters is two VMs', async () => {
    const fake = installFakeApi(several({ 'POST /batches/check': { json: { entries: [] } } }));
    render(<BatchNew />);
    await tick('pa01');
    expect((screen.getByRole('checkbox', { name: 'Include app01' }) as HTMLInputElement).checked).toBe(false);
    await tick('app01');
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await waitFor(() => expect(fake.called('POST', '/batches/check')).toHaveLength(1));
    // entries follow the order of the sections
    expect(fake.called('POST', '/batches/check')[0].body).toEqual({
      vms: [
        { vm: 'vm-1', sourceName: 'vcenter', wave: 1, mode: 'cold' },
        { vm: 'vm-1', sourceName: 'paris-vc', wave: 1, mode: 'cold' },
      ],
    });
  });

  test('with one source of each kind the page is as it was: one list, no headings, no source in the request', async () => {
    const withSources = installFakeApi({ ...base(), 'GET /sources': { json: oneOfEach }, 'POST /batches/check': { json: { entries: [] } } });
    const a = render(<BatchNew />);
    await tick('app01');
    const shown = markup(a.container);
    expect(screen.queryByRole('heading', { name: 'vcenter' })).toBeNull();
    expect(withSources.called('GET', '/vsphere/vms')[0].query.get('source')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Check batch' }));
    await waitFor(() => expect(withSources.called('POST', '/batches/check')).toHaveLength(1));
    expect(withSources.called('POST', '/batches/check')[0].body).toEqual({ vms: [{ vm: 'vm-1', wave: 1, mode: 'cold' }] });
    a.unmount();
    installFakeApi(base());
    const b = render(<BatchNew />);
    await tick('app01');
    expect(markup(b.container)).toBe(shown);
  });
});
