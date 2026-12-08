import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import App from '../App';
import { installFakeApi, type Call } from '../test/fakeApi';
import { markup, oneOfEach, plan as coldPlan, session, settings, twoVCenters } from '../test/fixtures';
import { classicPlan, classicServer, hypervPlan, ocpvPlan, ovaPlan, veeamPlan, warmPlan } from '../test/planFixtures';
import { resetWizard } from '../wizard';
import PlanMove from './PlanMove';

const vsphereVMs = [
  {
    moref: 'vm-42',
    name: 'app01',
    powerState: 'poweredOn',
    guestOS: 'Ubuntu Linux (64-bit)',
    firmware: 'bios',
    numCPU: 2,
    memoryMB: 8192,
    hostName: 'app01.example',
    toolsRunning: true,
    changeTracking: true,
    snapshots: 0,
    disks: [{ key: 2000, label: 'app01.vmdk', capacityBytes: 32212254720, datastore: 'ds1', datastoreType: 'nfs' }],
    nics: [{ label: 'Network adapter 1', network: 'vm', mac: '00:50:56:aa:bb:cc', ips: ['fe80::1', '169.254.1.2', '10.0.0.10'] }],
  },
  {
    moref: 'vm-43',
    name: 'noip01',
    powerState: 'poweredOff',
    guestOS: 'Other',
    firmware: 'bios',
    numCPU: 1,
    memoryMB: 2048,
    hostName: '',
    toolsRunning: false,
    changeTracking: false,
    snapshots: 0,
    disks: [{ key: 2000, label: 'noip01.vmdk', capacityBytes: 10737418240, datastore: 'ds1', datastoreType: 'nfs' }],
    nics: [{ label: 'Network adapter 1', network: 'vm', mac: '00:50:56:aa:bb:ee', ips: [] }],
  },
  {
    moref: 'vm-44',
    name: 'vsan01',
    powerState: 'poweredOn',
    guestOS: 'Ubuntu',
    firmware: 'bios',
    numCPU: 1,
    memoryMB: 2048,
    hostName: '',
    toolsRunning: true,
    changeTracking: false,
    snapshots: 0,
    disks: [{ key: 2000, label: 'vsan01.vmdk', capacityBytes: 10737418240, datastore: 'vsan1', datastoreType: 'vsan', blocker: 'the disk is on vSAN' }],
    nics: [],
  },
];
const hypervVMs = [
  { name: 'web01', state: 'Running', generation: 2 },
  { name: 'db01', state: 'Off', generation: 1 },
];
const ocpvVMs = [
  { name: 'web01', state: 'Running', firmware: 'efi' },
  { name: 'db01', state: 'Stopped', firmware: 'bios' },
];
const backupVMs = [
  { name: 'win01', backupId: 'b1', platform: 'VMware', guestOsFamily: 'Windows', restorePoints: 2, latestRestorePointId: 'rp-new', latestRestorePoint: '2026-11-20T08:00:00Z' },
];
const restorePoints = [
  { id: 'rp-old', name: 'win01', type: 'Full', platformName: 'VMware', guestOsFamily: 'Windows', malwareStatus: 'Clean', creationTime: '2026-11-10T08:00:00Z', backupId: 'b1', allowedOperations: [], originalSize: 1, scanned: true },
  { id: 'rp-new', name: 'win01', type: 'Increment', platformName: 'VMware', guestOsFamily: 'Windows', malwareStatus: 'Suspicious', creationTime: '2026-11-20T08:00:00Z', backupId: 'b1', allowedOperations: [], originalSize: 1, scanned: false },
];
const subnets = [{ id: 'sn-1', name: 'v2v-subnet', zone: 'eu-de-3', cidr: '10.0.0.0/24', availableIps: 200, vpc: 'v2v-vpc', resourceGroup: 'vsphere-2-vpc-rg' }];
const profiles = [
  { name: 'bx2-2x8', family: 'balanced' },
  { name: 'bx3d-2x10', family: 'balanced' },
];
const keys = [{ id: 'k-1', name: 'ops-rsa', type: 'rsa' }];
const images = [
  { id: 'i-1', name: 'ibm-ubuntu-24-04-minimal-amd64-1', os: 'Ubuntu Linux' },
  { id: 'i-2', name: 'ibm-ubuntu-22-04-minimal-amd64-1', os: 'Ubuntu Linux' },
];
const groups = [
  { id: 'sg-1', name: 'v2v-sg' },
  { id: 'sg-2', name: 'ssh-in' },
];

const saved = (plan: unknown, warnings: unknown[] = []) => ({ id: 'p1a2b3c4', created: '2026-11-26T10:00:00Z', plan, warnings });
const warning = { code: 'plan-mac-changes', message: 'The MAC address of app01 changes.', help: '/docs/reference/errors/#plan-mac-changes' };
const move = { id: 'm1a2b3c4', plan: coldPlan, steps: [], ledger: { entries: [] }, outcome: { status: 'running' } };

function routes(over: Record<string, unknown> = {}) {
  return {
    'GET /settings': { json: settings },
    'GET /mappings': { json: [{ name: 'lab' }, { name: 'prod' }] },
    'GET /vsphere/vms': { json: vsphereVMs },
    'GET /vbr/vms': { json: backupVMs },
    'GET /hyperv/vms': { json: hypervVMs },
    'GET /vbr/vms/win01/restore-points': { json: restorePoints },
    'GET /vpc/subnets': { json: subnets },
    'GET /vpc/security-groups': { json: groups },
    'GET /vpc/profiles': { json: profiles },
    'GET /vpc/keys': { json: keys },
    'GET /vpc/images': { json: images },
    'POST /plans': ({ body }: Call) => ({ status: 201, json: saved((body as { warm?: boolean }).warm ? warmPlan : coldPlan, [warning]) }),
    'POST /plans/check': { json: { warnings: [warning] } },
    'POST /moves': { status: 202, json: move },
    ...over,
  } as Parameters<typeof installFakeApi>[0];
}

beforeEach(() => window.history.replaceState(null, '', '/plan'));
afterEach(() => vi.unstubAllGlobals());

const nextButton = () => screen.getByRole('button', { name: 'Next' }) as HTMLButtonElement;
async function next() {
  await waitFor(() => expect(nextButton().disabled).toBe(false));
  fireEvent.click(nextButton());
}
const why = () => screen.getByTestId('next-why').textContent;
const radio = (name: string | RegExp) => screen.findByRole('radio', { name });

async function pickVM(name = 'app01') {
  fireEvent.click(await radio(`Choose VM ${name}`));
}
async function network(opts: { groups?: string[] } = {}) {
  await next();
  await screen.findByRole('heading', { name: 'Network' });
  fireEvent.click(await radio('Choose subnet v2v-subnet'));
  for (const g of opts.groups ?? []) fireEvent.click(await screen.findByRole('checkbox', { name: g }));
}
async function toProposal(opts: { groups?: string[] } = {}) {
  render(<PlanMove />);
  await pickVM();
  await network(opts);
  await next();
  await screen.findByRole('heading', { name: 'Proposed plan' });
}
async function propose() {
  fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
  await screen.findByLabelText('Server name');
}
const bodyOf = (fake: ReturnType<typeof installFakeApi>, method: string, path: string, n = -1) => {
  const calls = fake.called(method, path);
  return calls.at(n)?.body as Record<string, any>;
};

describe('batches', () => {
  test('the VM list offers a batch for moving several VMs at once', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await pickVM();
    const link = screen.getByRole('link', { name: 'Start a batch' });
    expect(link.getAttribute('href')).toBe('/batches/new');
    fireEvent.click(link);
    expect(window.location.pathname).toBe('/batches/new');
  });
});

describe('mapping', () => {
  test('the proposal step offers the saved mappings and sends the chosen one', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    const picker = (await screen.findByLabelText('Mapping')) as HTMLSelectElement;
    await waitFor(() => expect(within(picker).getAllByRole('option').map((o) => o.getAttribute('value'))).toEqual(['', 'lab', 'prod']));
    expect(picker.value).toBe('');
    fireEvent.change(picker, { target: { value: 'lab' } });
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').mapping).toBe('lab');
  });

  test('with no mapping chosen the proposal carries none', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    await screen.findByLabelText('Mapping');
    await propose();
    expect('mapping' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('changing the mapping drops the plan, so the next plan is proposed with it', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    await propose();
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
    fireEvent.change(await screen.findByLabelText('Mapping'), { target: { value: 'prod' } });
    expect(screen.queryByLabelText('Server name')).toBeNull();
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').mapping).toBe('prod');
  });

  test('mappings that cannot be listed are said so, and a plan can still be proposed without one', async () => {
    installFakeApi(routes({ 'GET /mappings': { status: 500, json: { error: 'v2vd cannot read its mappings', next: 'try again' } } }));
    await toProposal();
    await screen.findByText('v2vd cannot read its mappings');
    await propose();
  });
});

describe('sources', () => {
  test('offers only the sources v2vd is set up for', async () => {
    installFakeApi(routes({ 'GET /settings': { json: { ...settings, vbr: '' } } }));
    render(<PlanMove />);
    await radio('vSphere VM');
    expect(screen.queryByRole('radio', { name: 'Veeam restore point' })).toBeNull();
  });

  test('a v2vd with only VBR starts on the Veeam source', async () => {
    installFakeApi(routes({ 'GET /settings': { json: { ...settings, vcenter: '' } } }));
    render(<PlanMove />);
    await radio('Choose machine win01');
    expect(screen.queryByRole('radio', { name: 'vSphere VM' })).toBeNull();
  });
});

describe('a vSphere move', () => {
  test('lists the VMs with their disks and addresses, and shows a disk blocker', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await radio('Choose VM app01');
    expect(screen.getByText(/10\.0\.0\.10/)).toBeTruthy();
    expect(screen.getByText('the disk is on vSAN')).toBeTruthy();
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'noip' } });
    expect(screen.queryByRole('radio', { name: 'Choose VM app01' })).toBeNull();
    expect(screen.getByRole('radio', { name: 'Choose VM noip01' })).toBeTruthy();
  });

  test('a cold plan goes from the VM to a started move, sending the Tools address and the security group', async () => {
    const fake = installFakeApi(routes());
    await toProposal({ groups: ['v2v-sg'] });
    await propose();
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
    await screen.findByRole('heading', { name: 'Review' });
    await next();
    await screen.findByRole('heading', { name: 'Start' });
    expect(screen.getByText(/Mode: cold/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(window.location.pathname).toBe('/moves/m1a2b3c4'));
    expect(bodyOf(fake, 'POST', '/plans')).toEqual({
      vm: 'vm-42',
      source: 'vsphere',
      subnet: 'sn-1',
      ip: '10.0.0.10',
      region: 'eu-de',
      warm: false,
      securityGroups: ['v2v-sg'],
    });
    expect(fake.called('GET', '/vpc/security-groups')[0].query.get('vpc')).toBe('v2v-vpc');
    expect(fake.called('GET', '/vpc/security-groups')[0].query.get('region')).toBe('eu-de');
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'cold', planId: 'p1a2b3c4' });
  });

  test('sends no firmware and no restore point for a vSphere VM', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    await propose();
    const body = bodyOf(fake, 'POST', '/plans');
    expect('firmware' in body).toBe(false);
    expect('restorePoint' in body).toBe(false);
    expect('securityGroups' in body).toBe(false);
  });

  test('a typed address is sent instead of the VM address', async () => {
    const fake = installFakeApi(routes());
    render(<PlanMove />);
    await pickVM();
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.click(screen.getByRole('radio', { name: 'Type an address' }));
    expect(why()).toMatch(/Type the address/);
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.77' } });
    await next();
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').ip).toBe('10.0.0.77');
  });

  test('a VM with no reported address needs a typed one', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await pickVM('noip01');
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    expect(screen.queryByRole('radio', { name: /Keep the VM's address/ })).toBeNull();
    expect(screen.getByText(/reports no IPv4 address/)).toBeTruthy();
    expect(why()).toMatch(/Type the address/);
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.8' } });
    expect(why()).toBe('');
  });

  test('a warm plan shows and sends the warm settings and starts with mode warm from the plan', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    fireEvent.click(screen.getByRole('radio', { name: 'Warm' }));
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').warm).toBe(true);
    expect((screen.getByLabelText('Copy interval (minutes)') as HTMLInputElement).value).toBe('60');
    expect((screen.getByLabelText('Final pass limit (minutes)') as HTMLInputElement).value).toBe('5');
    expect((screen.getByLabelText('Catch-up passes') as HTMLInputElement).value).toBe('8');
    expect((screen.getByLabelText('Stop wait (minutes)') as HTMLInputElement).value).toBe('10');
    await next();
    await next();
    await screen.findByText(/Mode: warm/);
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'warm', planId: 'p1a2b3c4' });
  });

  test('an edited warm setting is checked and the plan itself is started', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    fireEvent.click(screen.getByRole('radio', { name: 'Warm' }));
    await propose();
    fireEvent.change(screen.getByLabelText('Copy interval (minutes)'), { target: { value: '30' } });
    await waitFor(() => expect(fake.called('POST', '/plans/check')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/plans/check').warm.intervalMinutes).toBe(30);
    await next();
    await next();
    fireEvent.click(await screen.findByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    const start = bodyOf(fake, 'POST', '/moves');
    expect(start.mode).toBe('warm');
    expect('planId' in start).toBe(false);
    expect(start.plan.warm.intervalMinutes).toBe(30);
  });
});

describe('Next says why it is blocked', () => {
  test('at each step', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await radio('Choose VM app01');
    expect(why()).toMatch(/Choose a VM/);
    expect(nextButton().disabled).toBe(true);
    fireEvent.click(screen.getByRole('radio', { name: 'Choose VM vsan01' }));
    expect(why()).toMatch(/disk the move cannot copy.*the disk is on vSAN/);
    fireEvent.click(screen.getByRole('radio', { name: 'Choose VM app01' }));
    expect(why()).toBe('');
    await next();
    await screen.findByRole('radio', { name: 'Choose subnet v2v-subnet' });
    expect(why()).toMatch(/Choose a subnet/);
    fireEvent.click(screen.getByRole('radio', { name: 'Choose subnet v2v-subnet' }));
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
    expect(why()).toMatch(/Propose a plan/);
  });
});

describe('Next straight after an edit', () => {
  // B-8 gap 12: after a field change the first Next click sometimes did nothing
  test('a click while v2vd checks the edit goes on once the check passes', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    await propose();
    await waitFor(() => expect(nextButton().disabled).toBe(false));
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'app01-new' } });
    fireEvent.click(nextButton());
    await screen.findByRole('heading', { name: 'Review' });
    expect(bodyOf(fake, 'POST', '/plans/check').target.name).toBe('app01-new');
  });

  test('a click while v2vd checks an edit it refuses stays on the step and shows why', async () => {
    const refusal = { code: 'plan-name-invalid', message: 'The server name is not valid.', help: '/docs/reference/errors/#plan-name-invalid' };
    installFakeApi(routes({ 'POST /plans/check': { status: 422, json: { error: refusal.message, code: refusal.code, help: refusal.help, refusals: [refusal] } } }));
    await toProposal();
    await propose();
    await waitFor(() => expect(nextButton().disabled).toBe(false));
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'BAD NAME' } });
    fireEvent.click(nextButton());
    await waitFor(() => expect(why()).toMatch(/v2vd would refuse this plan/));
    expect(screen.getByRole('heading', { name: 'Proposed plan' })).toBeTruthy();
    expect(screen.queryByRole('heading', { name: 'Review' })).toBeNull();
  });
});

describe('Next while an edit is checked, review I-3', () => {
  test('a check that fails disables Next again, so a click is never left waiting', async () => {
    installFakeApi(routes({ 'POST /plans/check': { status: 500, json: { error: 'v2vd could not check the plan', next: 'try again' } } }));
    await toProposal();
    await propose();
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'app01-new' } });
    await screen.findByRole('button', { name: 'Check the plan again' });
    expect(nextButton().disabled).toBe(true);
  });

  test('Back after a waiting click is not undone when the check passes', async () => {
    let pass: (r: { json: unknown }) => void = () => {};
    installFakeApi(routes({ 'POST /plans/check': () => new Promise((resolve) => (pass = resolve)) }));
    await toProposal();
    await propose();
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'app01-new' } });
    fireEvent.click(nextButton());
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    await screen.findByRole('heading', { name: 'Network' });
    await waitFor(() => expect(pass).not.toBe(undefined));
    await new Promise((r) => setTimeout(r, 500));
    pass({ json: { warnings: [] } });
    await new Promise((r) => setTimeout(r, 100));
    expect(screen.getByRole('heading', { name: 'Network' })).toBeTruthy();
    expect(screen.queryByRole('heading', { name: 'Proposed plan' })).toBeNull();
  });
});

describe('Next straight after fixing a refused edit', () => {
  test('a click while v2vd checks the fix goes on once the check passes', async () => {
    const refusal = { code: 'plan-name-invalid', message: 'The server name is not valid.', help: '/docs/reference/errors/#plan-name-invalid' };
    installFakeApi(
      routes({
        'POST /plans/check': ({ body }: Call) =>
          (body as { target: { name: string } }).target.name === 'BAD NAME'
            ? { status: 422, json: { error: refusal.message, code: refusal.code, help: refusal.help, refusals: [refusal] } }
            : { json: { warnings: [] } },
      }),
    );
    await toProposal();
    await propose();
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'BAD NAME' } });
    await waitFor(() => expect(why()).toMatch(/v2vd would refuse this plan/));
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'app01-new' } });
    fireEvent.click(nextButton());
    await screen.findByRole('heading', { name: 'Review' });
  });
});

describe('a guest whose version cannot be read', () => {
  const unknown = {
    code: 'guest-os-version-unknown',
    message: 'neither vCenter nor VMware Tools says which version of Ubuntu the guest runs, and the tool does not guess',
    help: '/docs/reference/errors/#guest-os-version-unknown',
  };
  const refuse = (r: { code: string; message: string; help: string }) => ({ status: 422, json: { error: r.message, next: 'name the image', code: r.code, help: r.help, refusals: [r] } });
  const withImages = [...images, { id: 'i-3', name: 'ibm-windows-server-2022-amd64-1', os: 'Windows Server' }];

  test('offers the stock images and retries the proposal with the one chosen', async () => {
    let n = 0;
    const fake = installFakeApi(
      routes({
        'GET /vpc/images': { json: withImages },
        'POST /plans': () => {
          n++;
          return n === 1 ? refuse(unknown) : { status: 201, json: saved(coldPlan) };
        },
      }),
    );
    await toProposal();
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByText(/does not guess/);
    const select = (await screen.findByLabelText('Stock image for the proposal')) as HTMLSelectElement;
    const options = within(select).getAllByRole('option').map((o) => o.getAttribute('value'));
    expect(options).toContain('ibm-ubuntu-22-04-minimal-amd64-1');
    expect(options).not.toContain('ibm-windows-server-2022-amd64-1');
    fireEvent.change(select, { target: { value: 'ibm-ubuntu-22-04-minimal-amd64-1' } });
    fireEvent.click(screen.getByRole('button', { name: 'Propose with this image' }));
    await screen.findByLabelText('Server name');
    expect(bodyOf(fake, 'POST', '/plans', 0).stockImage).toBeUndefined();
    expect(bodyOf(fake, 'POST', '/plans').stockImage).toBe('ibm-ubuntu-22-04-minimal-amd64-1');
    expect(screen.queryByLabelText('Stock image for the proposal')).toBeNull();
  });

  test('shows a refusal after the retry like any other refusal', async () => {
    let n = 0;
    installFakeApi(
      routes({
        'POST /plans': () => {
          n++;
          return n === 1
            ? refuse(unknown)
            : refuse({ code: 'guest-os-image-mismatch', message: 'the stock image ibm-ubuntu-22-04-minimal-amd64-1 holds Ubuntu 22.04, but the VM runs Ubuntu 24.04', help: '/docs/reference/errors/#guest-os-image-mismatch' });
        },
      }),
    );
    await toProposal();
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    fireEvent.change(await screen.findByLabelText('Stock image for the proposal'), { target: { value: 'ibm-ubuntu-22-04-minimal-amd64-1' } });
    fireEvent.click(screen.getByRole('button', { name: 'Propose with this image' }));
    await screen.findByText(/holds Ubuntu 22.04/);
    expect(screen.getAllByRole('link', { name: /How to fix this/ }).map((a) => a.getAttribute('href'))).toContain('/help/guest-os-image-mismatch');
  });
});

describe('a refused plan', () => {
  test('lists every refusal with its help link and keeps the step', async () => {
    installFakeApi(
      routes({
        'POST /plans': {
          status: 422,
          json: {
            error: 'the plan would be refused',
            next: 'fix every reason',
            code: 'plan-no-subnet',
            help: '/docs/reference/errors/#plan-no-subnet',
            refusals: [
              { code: 'plan-datastore-vsan', message: 'disk app01.vmdk is on vSAN', help: '/docs/reference/errors/#plan-datastore-vsan' },
              { code: 'fixed-ip-in-use', message: 'the address is in use', help: '/docs/reference/errors/#fixed-ip-in-use' },
            ],
          },
        },
      }),
    );
    await toProposal();
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByText(/disk app01.vmdk is on vSAN/);
    expect(screen.getByText(/the address is in use/)).toBeTruthy();
    const links = screen.getAllByRole('link', { name: /How to fix this/ }).map((a) => a.getAttribute('href'));
    expect(links).toContain('/help/plan-datastore-vsan');
    expect(links).toContain('/help/fixed-ip-in-use');
    expect(screen.getByRole('heading', { name: 'Proposed plan' })).toBeTruthy();
    expect(why()).toMatch(/Propose a plan/);
  });

  test('a refusal from the check blocks Next and shows its help link', async () => {
    installFakeApi(
      routes({
        'POST /plans/check': {
          status: 422,
          json: { error: 'refused', next: 'fix it', refusals: [{ code: 'plan-bad-tag', message: 'bad tag', help: '/docs/reference/errors/#plan-bad-tag' }] },
        },
      }),
    );
    await toProposal();
    await propose();
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'app02' } });
    await screen.findByText('bad tag');
    expect(nextButton().disabled).toBe(true);
    expect(why()).toMatch(/would refuse this plan/);
    expect(screen.getByRole('link', { name: /How to fix this/ }).getAttribute('href')).toBe('/help/plan-bad-tag');
  });
});

describe('the plan keeps what the page does not know', () => {
  test('through the check and the start', async () => {
    const odd = { ...coldPlan, futureField: { a: 1 }, vm: { ...coldPlan.vm, nics: [{ key: 4000, label: 'n1', mac: 'aa', carried: true }] } };
    const fake = installFakeApi(routes({ 'POST /plans': { status: 201, json: saved(odd) } }));
    await toProposal();
    await propose();
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'app02' } });
    await waitFor(() => expect(fake.called('POST', '/plans/check')).toHaveLength(1));
    const check = bodyOf(fake, 'POST', '/plans/check');
    expect(check.futureField).toEqual({ a: 1 });
    expect(check.vm.nics).toEqual([{ key: 4000, label: 'n1', mac: 'aa', carried: true }]);
    expect(check.target.name).toBe('app02');
    await next();
    await next();
    fireEvent.click(await screen.findByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    const start = bodyOf(fake, 'POST', '/moves');
    expect(start.plan.futureField).toEqual({ a: 1 });
    expect(start.plan.vm.nics).toHaveLength(1);
    expect(start.plan.target.name).toBe('app02');
  });
});

describe('a Veeam move', () => {
  test('chooses the newest restore point and shows its malware status and scan', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    fireEvent.click(await radio('Veeam restore point'));
    fireEvent.click(await radio('Choose machine win01'));
    const newest = (await radio('Choose restore point rp-new')) as HTMLInputElement;
    expect(newest.checked).toBe(true);
    expect(screen.getByText('Suspicious')).toBeTruthy();
    expect(screen.getAllByText('Not scanned').length).toBe(1);
  });

  test('needs a typed address and says the tool cannot see the old machine', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    fireEvent.click(await radio('Veeam restore point'));
    fireEvent.click(await radio('Choose machine win01'));
    await radio('Choose restore point rp-new');
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    expect(screen.queryByRole('radio', { name: /Keep the VM's address/ })).toBeNull();
    expect(screen.getByText(/cannot tell whether the backed-up machine still answers/)).toBeTruthy();
    expect(why()).toMatch(/Type the address/);
  });

  test('a Suspicious point needs a reason before the plan is proposed, and the reason is sent', async () => {
    const fake = installFakeApi(routes({ 'POST /plans': { status: 201, json: saved(veeamPlan) } }));
    render(<PlanMove />);
    fireEvent.click(await radio('Veeam restore point'));
    fireEvent.click(await radio('Choose machine win01'));
    await radio('Choose restore point rp-new');
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.50' } });
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
    const button = screen.getByRole('button', { name: 'Propose plan' }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(screen.getByText(/VBR marks this restore point Suspicious/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Reason for moving this restore point'), { target: { value: 'drill' } });
    expect(button.disabled).toBe(false);
    fireEvent.click(button);
    await screen.findByLabelText('Server name');
    const body = bodyOf(fake, 'POST', '/plans');
    expect(body).toMatchObject({ vm: 'win01', source: 'veeam', restorePoint: 'rp-new', malwareReason: 'drill', ip: '10.0.0.50', subnet: 'sn-1' });
    expect('warm' in body).toBe(false);
    expect('firmware' in body).toBe(false);
  });

  test('sends the firmware when it is chosen, leaves the profile empty and shows the warnings', async () => {
    const fake = installFakeApi(
      routes({
        'GET /vbr/vms/win01/restore-points': { json: [restorePoints[0]] },
        'POST /plans': {
          status: 201,
          json: saved(veeamPlan, [{ code: 'plan-veeam-firmware-unknown', message: 'The firmware is not known.', help: '/docs/reference/errors/#plan-veeam-firmware-unknown' }]),
        },
      }),
    );
    render(<PlanMove />);
    fireEvent.click(await radio('Veeam restore point'));
    fireEvent.click(await radio('Choose machine win01'));
    await radio('Choose restore point rp-old');
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.50' } });
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
    fireEvent.change(screen.getByLabelText('Firmware'), { target: { value: 'efi' } });
    fireEvent.change(screen.getByLabelText('Boot disk'), { target: { value: 'largest' } });
    await propose();
    const body = bodyOf(fake, 'POST', '/plans');
    expect(body.firmware).toBe('efi');
    expect(body.bootDisk).toBe('largest');
    expect('profile' in body).toBe(false);
    expect(screen.getByText('The firmware is not known.')).toBeTruthy();
  });

  test('not knowing the firmware sends none', async () => {
    const fake = installFakeApi(routes({ 'GET /vbr/vms/win01/restore-points': { json: [restorePoints[0]] }, 'POST /plans': { status: 201, json: saved(veeamPlan) } }));
    render(<PlanMove />);
    fireEvent.click(await radio('Veeam restore point'));
    fireEvent.click(await radio('Choose machine win01'));
    await radio('Choose restore point rp-old');
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.50' } });
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
    fireEvent.change(screen.getByLabelText('Firmware'), { target: { value: 'efi' } });
    fireEvent.change(screen.getByLabelText('Firmware'), { target: { value: 'unknown' } });
    await propose();
    expect('firmware' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('edits the malware reason in the plan where v2v keeps it, and always starts cold', async () => {
    const fake = installFakeApi(routes({ 'POST /plans': { status: 201, json: saved(veeamPlan) } }));
    await toVeeamPlan();
    fireEvent.change(screen.getByLabelText('Malware reason'), { target: { value: 'a better reason' } });
    await waitFor(() => expect(fake.called('POST', '/plans/check')).toHaveLength(1));
    const check = bodyOf(fake, 'POST', '/plans/check');
    expect(check.backup.malware.reason).toBe('a better reason');
    expect('malware' in check).toBe(false);
    await next();
    await next();
    expect(screen.getByText(/Mode: cold/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves').mode).toBe('cold');
  });

  async function toVeeamPlan() {
    render(<PlanMove />);
    fireEvent.click(await radio('Veeam restore point'));
    fireEvent.click(await radio('Choose machine win01'));
    await radio('Choose restore point rp-new');
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.50' } });
    await next();
    fireEvent.change(screen.getByLabelText('Reason for moving this restore point'), { target: { value: 'drill' } });
    await propose();
  }
});

describe('start', () => {
  test('a refused start lists each reason once', async () => {
    const refusals = [
      { code: 'plan-a', message: 'reason one', help: '/docs/reference/errors/#plan-a' },
      { code: 'plan-b', message: 'reason two', help: '/docs/reference/errors/#plan-b' },
    ];
    installFakeApi(routes({ 'POST /moves': { status: 422, json: { error: 'reason one; reason two', next: 'change the plan', code: 'plan-a', refusals } } }));
    await toProposal();
    await propose();
    await next();
    await next();
    fireEvent.click(await screen.findByRole('button', { name: 'Start move' }));
    await screen.findByText('reason two');
    expect(screen.getAllByText(/reason one/)).toHaveLength(1);
  });

  test('a refusal is shown with its help link and the wizard keeps every choice', async () => {
    installFakeApi(
      routes({
        'POST /moves': { status: 409, json: { error: 'a move is already running', next: 'wait for it to end', code: 'move-limit-reached', help: '/docs/reference/errors/#move-limit-reached' } },
      }),
    );
    await toProposal();
    await propose();
    await next();
    await next();
    fireEvent.click(await screen.findByRole('button', { name: 'Start move' }));
    await screen.findByText('a move is already running');
    expect(screen.getByText(/wait for it to end/)).toBeTruthy();
    expect(screen.getAllByRole('link', { name: /How to fix this/ }).map((a) => a.getAttribute('href'))).toContain('/help/move-limit-reached');
    expect(window.location.pathname).toBe('/plan');
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    await screen.findByRole('heading', { name: 'Review' });
    expect(within(screen.getByTestId('plan-summary')).getAllByText('app01').length).toBeGreaterThan(0);
  });
});

describe('the wizard keeps its choices', () => {
  test('leaving the page and coming back shows the same step and plan', async () => {
    installFakeApi(routes());
    const first = render(<PlanMove />);
    await pickVM();
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    first.unmount();
    render(<PlanMove />);
    await screen.findByRole('heading', { name: 'Network' });
  });

  test('is in the tab storage under v2v-wizard, without the key', async () => {
    installFakeApi(routes());
    await toProposal();
    await propose();
    const stored = sessionStorage.getItem('v2v-wizard') ?? '';
    expect(stored).toContain('vm-42');
    expect(stored).toContain('p1a2b3c4');
    expect(stored.toLowerCase()).not.toContain('apikey');
  });

  test('is cleared when the move starts', async () => {
    installFakeApi(routes());
    await toProposal();
    await propose();
    await next();
    await next();
    fireEvent.click(await screen.findByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(window.location.pathname).toBe('/moves/m1a2b3c4'));
    expect(sessionStorage.getItem('v2v-wizard')).toBeNull();
  });

  test('signing out clears it', async () => {
    installFakeApi({ ...routes(), 'GET /session': { json: session }, 'DELETE /session': { status: 204 }, 'GET /healthz': { json: { status: 'ok', version: 'v1' } } });
    render(<App />);
    fireEvent.click(await radio('Choose VM app01'));
    await waitFor(() => expect(sessionStorage.getItem('v2v-wizard') ?? '').toContain('vm-42'));
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    await screen.findByLabelText('IBM Cloud API key');
    expect(sessionStorage.getItem('v2v-wizard')).toBeNull();
  });

  test('the Plan a move link is in the header', async () => {
    installFakeApi({ ...routes(), 'GET /session': { json: session }, 'GET /healthz': { json: { status: 'ok', version: 'v1' } } });
    window.history.replaceState(null, '', '/moves');
    render(<App />);
    fireEvent.click((await screen.findAllByRole('link', { name: 'Plan a move' }))[0]);
    await screen.findByRole('heading', { name: 'Source and machine' });
  });
});

describe('a saved plan', () => {
  test('/plan?saved=<id> opens at Review with that plan, and starts with its id', async () => {
    window.history.replaceState(null, '', '/plan?saved=p9');
    const fake = installFakeApi(routes({ 'GET /plans/p9': { json: { ...saved(warmPlan, [warning]), id: 'p9' } } }));
    render(<PlanMove />);
    await screen.findByRole('heading', { name: 'Review' });
    await screen.findByText('The MAC address of app01 changes.');
    expect(window.location.search).toBe('');
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    await screen.findByRole('heading', { name: 'Proposed plan' });
    expect(screen.queryByRole('button', { name: /^Propose (plan|again)$/ })).toBeNull();
    await next();
    await screen.findByRole('heading', { name: 'Review' });
    expect(screen.getByRole('button', { name: 'Download plan' })).toBeTruthy();
    await next();
    await screen.findByText(/Mode: warm/);
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'warm', planId: 'p9' });
  });

  test('a saved Classic plan is named for its source, and Review and Start show the same warnings once each', async () => {
    window.history.replaceState(null, '', '/plan?saved=c1');
    const note = (code: string) => ({ code, message: `Message of ${code}.`, help: `/docs/reference/errors/#${code}` });
    const fromPlan = [note('note-classic-double-licence'), note('note-classic-cold-stop'), note('plan-mac-changes')];
    const fromDescribe = [note('note-classic-config-disk-left'), note('note-classic-boot-volume-larger'), note('note-classic-cd-left')];
    // the plan call saved all six; the check of the plan alone answers the three it can work out, one of them twice
    const classicPlan = { ...coldPlan, source: 'classic-vsi', vm: { ...coldPlan.vm, name: 'v2v-lab-lin' } };
    installFakeApi(routes({ 'GET /plans/c1': { json: { ...saved(classicPlan, [...fromPlan, ...fromDescribe]), id: 'c1' } }, 'POST /plans/check': { json: { warnings: [...fromPlan, fromPlan[0]] } } }));
    render(<PlanMove />);
    await screen.findByRole('heading', { name: 'Review' });
    await waitFor(() => expect(nextButton().disabled).toBe(false));
    const count = () => screen.getAllByText(/^Message of /).length;
    const panel = () => within(screen.getByRole('complementary', { name: 'Summary' }));
    expect(within(screen.getByTestId('plan-summary')).getByText('Classic virtual server')).toBeTruthy();
    expect(panel().getByText('Classic virtual server')).toBeTruthy();
    expect(count()).toBe(6);
    expect(panel().getByText('Warnings').nextSibling?.textContent).toBe('6');
    await next();
    await screen.findByText(/Mode: cold/);
    expect(count()).toBe(6);
    expect(panel().getByText('Warnings').nextSibling?.textContent).toBe('6');
  });

  test('a plan that is not there says so', async () => {
    window.history.replaceState(null, '', '/plan?saved=nope');
    installFakeApi(routes({ 'GET /plans/nope': { status: 404, json: { error: 'no such plan', next: 'list the plans' } } }));
    render(<PlanMove />);
    await screen.findByText('no such plan');
  });
});

describe('download', () => {
  test('Review offers the plan as YAML', async () => {
    installFakeApi(routes());
    const click = vi.fn();
    const make = vi.fn(() => 'blob:x');
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: make, revokeObjectURL: () => undefined }));
    const original = document.createElement.bind(document);
    vi.spyOn(document, 'createElement').mockImplementation((tag: string) => {
      const el = original(tag);
      if (tag === 'a') el.click = click;
      return el;
    });
    await toProposal();
    await propose();
    await next();
    fireEvent.click(await screen.findByRole('button', { name: 'Download plan' }));
    expect(click).toHaveBeenCalledTimes(1);
    expect(await within(screen.getByTestId('plan-yaml')).findByText(/version: 1/)).toBeTruthy();
    vi.restoreAllMocks();
  });
});

describe('parity with the helper page', () => {
  test('a vSphere move can let the subnet choose the address, and sends no ip', async () => {
    const fake = installFakeApi(routes());
    render(<PlanMove />);
    await pickVM();
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.click(screen.getByRole('radio', { name: 'Let the subnet choose an address' }));
    expect(screen.queryByLabelText('IP address')).toBeNull();
    expect(why()).toBe('');
    await next();
    await propose();
    expect('ip' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('letting the subnet choose on a vSphere VM warns that a guest with a static address may not answer', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await pickVM();
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    expect(screen.queryByText(/static address/)).toBeNull();
    fireEvent.click(screen.getByRole('radio', { name: 'Let the subnet choose an address' }));
    expect(screen.getByText(/static address/).textContent).toMatch(/confirm step/);
  });

  test('the summary says both servers get the default group when none is chosen', async () => {
    installFakeApi(routes({ 'POST /plans': { status: 201, json: saved({ ...coldPlan, target: { ...coldPlan.target, securityGroups: [] }, worker: { ...coldPlan.worker, securityGroups: [] } }) } }));
    await toProposal();
    await propose();
    await next();
    const summary = within(await screen.findByTestId('plan-summary'));
    expect(summary.getAllByText("none chosen, so the VPC's default group")).toHaveLength(2);
  });

  test('a Veeam move can let the subnet choose the address', async () => {
    const fake = installFakeApi(routes({ 'POST /plans': { status: 201, json: saved(veeamPlan) } }));
    render(<PlanMove />);
    fireEvent.click(await radio('Veeam restore point'));
    fireEvent.click(await radio('Choose machine win01'));
    fireEvent.click(await radio('Choose restore point rp-old'));
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.click(screen.getByRole('radio', { name: 'Let the subnet choose an address' }));
    expect(why()).toBe('');
    await next();
    await propose();
    expect('ip' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('duplicate charges chosen before the plan are sent with the request, so the saved plan holds them', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Allow duplicate licence charges' }));
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').acceptDoubleCharge).toBe(true);
    expect(fake.called('POST', '/plans/check')).toHaveLength(0);
  });

  test('the licence is sent with the request and edited in the plan with duplicate charges, and both are checked', async () => {
    // v2vd puts the request's licence in the plan it proposes
    const fake = installFakeApi(
      routes({ 'POST /plans': ({ body }: Call) => ({ status: 201, json: saved({ ...coldPlan, guest: { ...coldPlan.guest, licence: (body as { licence?: string }).licence } }) }) }),
    );
    await toProposal();
    fireEvent.change(screen.getByLabelText('Licence'), { target: { value: 'keep' } });
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').licence).toBe('keep');
    expect((screen.getByLabelText('Licence') as HTMLSelectElement).value).toBe('keep');
    fireEvent.change(screen.getByLabelText('Licence'), { target: { value: 'ibm' } });
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans/check').guest.licence).toBe('ibm'));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Allow duplicate licence charges' }));
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans/check').guest.acceptDoubleCharge).toBe(true));
  });

  test('a Windows plan offers the BitLocker key file and choice, warns for suspend, and checks the edited plan; a Linux plan does not', async () => {
    const winPlan = { ...coldPlan, guest: { ...coldPlan.guest, family: 'windows', os: 'Microsoft Windows Server 2019 (64-bit)' } };
    const fake = installFakeApi(routes({ 'POST /plans': () => ({ status: 201, json: saved(winPlan) }) }));
    await toProposal();
    await propose();
    expect((screen.getByLabelText('BitLocker after the move') as HTMLSelectElement).value).toBe('keep');
    fireEvent.change(screen.getByLabelText('BitLocker recovery key file'), { target: { value: 'win-key' } });
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans/check').guest.diskKeys).toEqual([{ device: 'all', from: 'file:win-key', kind: 'bitlocker' }]));
    fireEvent.change(screen.getByLabelText('BitLocker after the move'), { target: { value: 'suspend' } });
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans/check').guest.bitlockerAfterMove).toBe('suspend'));
    expect(screen.getAllByText(/stored unprotected/i).length).toBeGreaterThan(0);
    expect(screen.getByText(/compliance report will show BitLocker as suspended/)).toBeTruthy();
    // emptying the key file removes the reference and the choice
    fireEvent.change(screen.getByLabelText('BitLocker recovery key file'), { target: { value: '' } });
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans/check').guest.diskKeys).toBeUndefined());
    expect(bodyOf(fake, 'POST', '/plans/check').guest.bitlockerAfterMove).toBeUndefined();
  });

  test('a Linux plan has no BitLocker fields', async () => {
    installFakeApi(routes());
    await toProposal();
    await propose();
    expect(screen.queryByLabelText('BitLocker after the move')).toBeNull();
  });

  test('the fields people get wrong have help beside them', async () => {
    installFakeApi(routes());
    await toProposal();
    await propose();
    for (const name of ['licence', 'duplicate licence charges', 'stock image', 'profile']) {
      fireEvent.click(screen.getByRole('button', { name: `About ${name}` }));
    }
    expect(screen.getByText(/keeps its own licence, which needs a BYOL image/)).toBeTruthy();
  });

  test('the network fields have help beside them', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await pickVM();
    await network();
    expect(await screen.findByRole('button', { name: 'About security groups' })).toBeTruthy();
    fireEvent.click(screen.getByRole('radio', { name: 'Type an address' }));
    fireEvent.click(screen.getByRole('button', { name: 'About fixed IP address' }));
    expect(screen.getByText(/five addresses VPC reserves/)).toBeTruthy();
  });

  test('the VM list can be narrowed to a vCenter folder', async () => {
    const fake = installFakeApi(routes());
    render(<PlanMove />);
    await pickVM();
    fireEvent.change(screen.getByLabelText('vCenter folder'), { target: { value: '/DC1/vm/apps' } });
    fireEvent.click(screen.getByRole('button', { name: 'List VMs' }));
    await waitFor(() => expect(fake.called('GET', '/vsphere/vms').at(-1)?.query.get('folder')).toBe('/DC1/vm/apps'));
    expect(fake.called('GET', '/vsphere/vms')[0].query.get('folder')).toBeNull();
  });

  test('the worker gets the new server\'s security groups by default, or its own', async () => {
    const fake = installFakeApi(routes());
    render(<PlanMove />);
    await pickVM();
    await network({ groups: ['v2v-sg'] });
    const same = screen.getByRole('checkbox', { name: 'The worker uses the same security groups' }) as HTMLInputElement;
    expect(same.checked).toBe(true);
    fireEvent.click(same);
    const worker = within(screen.getByRole('group', { name: 'Security groups of the worker' }));
    fireEvent.click(worker.getByRole('checkbox', { name: 'ssh-in' }));
    await next();
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').securityGroups).toEqual(['v2v-sg']);
    expect(bodyOf(fake, 'POST', '/plans').workerSecurityGroups).toEqual(['ssh-in']);
  });

  test('tags typed before the plan are sent with the request, and edited in the plan and checked', async () => {
    // B-8 gap 3: a move started from the page made untagged resources
    const fake = installFakeApi(
      routes({ 'POST /plans': ({ body }: Call) => ({ status: 201, json: saved({ ...coldPlan, target: { ...coldPlan.target, tags: (body as { tags?: string[] }).tags } }) }) }),
    );
    await toProposal();
    fireEvent.change(screen.getByLabelText('Tags'), { target: { value: 'project:vsphere-2-vpc, owner:ops ,' } });
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').tags).toEqual(['project:vsphere-2-vpc', 'owner:ops']);
    expect((screen.getByLabelText('Tags') as HTMLInputElement).value).toBe('project:vsphere-2-vpc, owner:ops ,');
    fireEvent.change(screen.getByLabelText('Tags'), { target: { value: 'project:vsphere-2-vpc' } });
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans/check').target.tags).toEqual(['project:vsphere-2-vpc']));
  });

  test('the Tags field starts with v2vd\'s default tags, which are sent unless changed', async () => {
    const fake = installFakeApi(routes({ 'GET /settings': { json: { ...settings, defaultTags: ['project:vsphere-2-vpc'] } } }));
    await toProposal();
    expect((screen.getByLabelText('Tags') as HTMLInputElement).value).toBe('project:vsphere-2-vpc');
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').tags).toEqual(['project:vsphere-2-vpc']);
  });

  test('no tags typed sends no tags', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    await propose();
    expect('tags' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });
});

describe('SSH key (#193)', () => {
  const twoKeys = [
    { id: 'k-1', name: 'ops-rsa', type: 'rsa' },
    { id: 'k-2', name: 'ops-ed', type: 'ed25519' },
  ];
  const echoKey = ({ body }: Call) => ({ status: 201, json: saved({ ...coldPlan, target: { ...coldPlan.target, sshKey: (body as { sshKey?: string }).sshKey } }) });

  test('the key chosen before the plan, from the region\'s key list, is sent with the request and kept in the plan', async () => {
    const fake = installFakeApi(routes({ 'GET /vpc/keys': { json: twoKeys }, 'POST /plans': echoKey }));
    await toProposal();
    const picker = (await screen.findByLabelText('SSH key')) as HTMLSelectElement;
    await waitFor(() => expect(within(picker).getByRole('option', { name: 'ops-ed (ed25519)' })).toBeTruthy());
    fireEvent.change(picker, { target: { value: 'ops-ed' } });
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').sshKey).toBe('ops-ed');
    expect((screen.getByLabelText('SSH key') as HTMLSelectElement).value).toBe('ops-ed');
    // a key changed in the plan is checked, and proposing again sends it
    fireEvent.change(screen.getByLabelText('SSH key'), { target: { value: 'ops-rsa' } });
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans/check').target.sshKey).toBe('ops-rsa'));
    fireEvent.click(screen.getByRole('button', { name: 'Propose again' }));
    await waitFor(() => expect(bodyOf(fake, 'POST', '/plans').sshKey).toBe('ops-rsa'));
  });

  test('no key chosen sends no key', async () => {
    const fake = installFakeApi(routes({ 'POST /plans': echoKey }));
    await toProposal();
    await screen.findByLabelText('SSH key');
    await propose();
    expect('sshKey' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });
});

describe('an OVA move', () => {
  beforeEach(() => resetWizard());
  const secretUrl = 'https://s3.eu-de.example/bucket/web01.ova?X-Amz-Signature=SECRET123&X-Amz-Expires=3600';
  const bareUrl = 'https://s3.eu-de.example/bucket/web01.ova';
  const sha = 'ab'.repeat(32);

  async function enterLink(url = secretUrl, checksum = sha) {
    fireEvent.click(await radio('OVA file'));
    fireEvent.change(await screen.findByLabelText('OVA link (HTTPS)'), { target: { value: url } });
    if (checksum) fireEvent.change(screen.getByLabelText('SHA-256 (optional)'), { target: { value: checksum } });
  }
  async function toOVAProposal() {
    render(<PlanMove />);
    await enterLink();
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.60' } });
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
  }
  const ovaRoutes = () => routes({ 'POST /plans': { status: 201, json: saved(ovaPlan) } });

  test('is offered as a source, needs an https link, and a valid checksum when one is typed', async () => {
    installFakeApi(ovaRoutes());
    render(<PlanMove />);
    fireEvent.click(await radio('OVA file'));
    await screen.findByLabelText('OVA link (HTTPS)');
    expect(why()).toMatch(/Type the OVA link/);
    fireEvent.change(screen.getByLabelText('OVA link (HTTPS)'), { target: { value: 'http://s3.example/a.ova' } });
    expect(why()).toMatch(/https/);
    fireEvent.change(screen.getByLabelText('OVA link (HTTPS)'), { target: { value: secretUrl } });
    expect(why()).toBeFalsy();
    fireEvent.change(screen.getByLabelText('SHA-256 (optional)'), { target: { value: 'abc' } });
    expect(why()).toMatch(/64 hexadecimal/);
  });

  test('the address has no keep or subnet-chosen choice, because an OVA has no address of its own', async () => {
    installFakeApi(ovaRoutes());
    render(<PlanMove />);
    await enterLink();
    await next();
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    expect(screen.queryByRole('radio', { name: /Keep the VM's address/ })).toBeNull();
    expect(screen.queryByRole('radio', { name: /Let the subnet choose/ })).toBeNull();
    expect(why()).toMatch(/Type the address/);
  });

  test('proposes from the link, the checksum, the subnet and the address, and shows a cold plan', async () => {
    const fake = installFakeApi(ovaRoutes());
    await toOVAProposal();
    expect(screen.queryByRole('radio', { name: 'Warm' })).toBeNull();
    await propose();
    expect(bodyOf(fake, 'POST', '/plans')).toMatchObject({ source: 'ova', ova: secretUrl, sha256: sha, ip: '10.0.0.60', subnet: 'sn-1' });
    expect('vm' in bodyOf(fake, 'POST', '/plans')).toBe(false);
    expect('warm' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('after the proposal the link is cleared, and its query is never on the page or in the tab storage', async () => {
    installFakeApi(ovaRoutes());
    await toOVAProposal();
    await propose();
    const shown = () => document.body.textContent + [...document.querySelectorAll('input')].map((i) => i.value).join(' ');
    expect(shown()).not.toContain('SECRET123');
    expect(shown()).not.toContain('X-Amz');
    expect(window.sessionStorage.getItem('v2v-wizard') ?? '').not.toContain('SECRET123');
    await next();
    expect(screen.getAllByText(bareUrl).length).toBeGreaterThan(0);
    expect(shown()).not.toContain('SECRET123');
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    expect(((await screen.findByLabelText('OVA link (HTTPS)')) as HTMLInputElement).value).toBe('');
  });

  test('the link is never kept in the tab storage while it is typed', async () => {
    installFakeApi(ovaRoutes());
    render(<PlanMove />);
    await enterLink();
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    expect(window.sessionStorage.getItem('v2v-wizard') ?? '').not.toContain('SECRET123');
  });

  test('starting sends the id of the saved plan alone while the plan is unchanged', async () => {
    const fake = installFakeApi(ovaRoutes());
    await toOVAProposal();
    await propose();
    await next();
    await next();
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'cold', planId: 'p1a2b3c4' });
  });

  test('starting an edited plan sends it with the id of the saved plan, and its link has no query', async () => {
    const fake = installFakeApi(ovaRoutes());
    await toOVAProposal();
    await propose();
    fireEvent.change(screen.getByLabelText('Server name'), { target: { value: 'web01-new' } });
    await next();
    await next();
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    const body = bodyOf(fake, 'POST', '/moves');
    expect(body.planId).toBe('p1a2b3c4');
    expect(body.plan.target.name).toBe('web01-new');
    expect(body.plan.ova.url).toBe(bareUrl);
    expect(JSON.stringify(body)).not.toContain('SECRET123');
  });
});

describe('a Hyper-V move', () => {
  beforeEach(() => resetWizard());
  const withHyperV = () => routes({ 'GET /settings': { json: { ...settings, hyperv: 'hv.example:5986' } }, 'POST /plans': { status: 201, json: saved(hypervPlan) } });

  async function pickHyperV(name = 'web01') {
    fireEvent.click(await radio('Hyper-V VM'));
    fireEvent.click(await radio(`Choose Hyper-V VM ${name}`));
  }
  async function toProposal() {
    render(<PlanMove />);
    await pickHyperV();
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.60' } });
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
  }

  test('is offered only when v2vd reports Hyper-V configured', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await radio('vSphere VM');
    expect(screen.queryByRole('radio', { name: 'Hyper-V VM' })).toBeNull();
  });

  test('lists the VMs of the host with their state and generation', async () => {
    installFakeApi(withHyperV());
    render(<PlanMove />);
    fireEvent.click(await radio('Hyper-V VM'));
    const row = (await screen.findByRole('radio', { name: 'Choose Hyper-V VM web01' })).closest('tr')!;
    expect(row.textContent).toContain('Running');
    expect(row.textContent).toContain('2');
    expect(why()).toMatch(/Choose a VM/);
  });

  test('says why the list is missing when v2vd cannot read the host', async () => {
    installFakeApi({ ...withHyperV(), 'GET /hyperv/vms': { status: 409, json: { error: 'Hyper-V is not set up', next: 'set HYPERV_URL', code: 'source-not-configured' } } });
    render(<PlanMove />);
    fireEvent.click(await radio('Hyper-V VM'));
    await screen.findByText('Hyper-V is not set up');
  });

  test('turning off needs stopping first, and each choice has help', async () => {
    installFakeApi(withHyperV());
    render(<PlanMove />);
    await pickHyperV();
    const stop = screen.getByRole('checkbox', { name: 'Stop the VM if running' }) as HTMLInputElement;
    const off = screen.getByRole('checkbox', { name: 'Turn off if it does not shut down' }) as HTMLInputElement;
    expect(off.disabled).toBe(true);
    fireEvent.click(stop);
    expect(off.disabled).toBe(false);
    fireEvent.click(off);
    fireEvent.click(stop);
    expect(off.checked).toBe(false);
    expect(screen.getByRole('button', { name: 'About stopping the VM' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'About turning the VM off' })).toBeTruthy();
  });

  test('proposes with source, vm and stopSource, and the typed address', async () => {
    const fake = installFakeApi(withHyperV());
    render(<PlanMove />);
    await pickHyperV();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Stop the VM if running' }));
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    expect(screen.queryByRole('radio', { name: /Let the subnet choose/ })).toBeNull();
    expect(why()).toMatch(/Type the address/);
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.60' } });
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
    expect(screen.queryByRole('radio', { name: 'Warm' })).toBeNull();
    await propose();
    expect(bodyOf(fake, 'POST', '/plans')).toMatchObject({ source: 'hyperv', vm: 'web01', stopSource: true, ip: '10.0.0.60', subnet: 'sn-1' });
    expect('allowTurnOff' in bodyOf(fake, 'POST', '/plans')).toBe(false);
    expect('warm' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('without the stop choice the request has no stopSource', async () => {
    const fake = installFakeApi(withHyperV());
    await toProposal();
    await propose();
    expect('stopSource' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('allowTurnOff is sent with stopSource', async () => {
    const fake = installFakeApi(withHyperV());
    render(<PlanMove />);
    await pickHyperV();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Stop the VM if running' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Turn off if it does not shut down' }));
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.60' } });
    await next();
    await propose();
    expect(bodyOf(fake, 'POST', '/plans')).toMatchObject({ source: 'hyperv', stopSource: true, allowTurnOff: true });
  });

  test('the summary names the source and starting sends the saved plan', async () => {
    const fake = installFakeApi(withHyperV());
    await toProposal();
    await propose();
    await next();
    await next();
    expect(screen.getAllByText('Hyper-V VM').length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'cold', planId: 'p1a2b3c4' });
  });
});

describe('an OpenShift Virtualization move', () => {
  beforeEach(() => resetWizard());
  const withOCPV = () =>
    routes({
      'GET /settings': { json: { ...settings, ocpv: 'api.sno.example:6443' } },
      'GET /ocpv/vms': { json: ocpvVMs },
      'POST /plans': { status: 201, json: saved(ocpvPlan) },
    });

  async function loadNamespace(ns = 'v2v-b17') {
    fireEvent.click(await radio('OpenShift Virtualization VM'));
    fireEvent.change(await screen.findByLabelText('Namespace'), { target: { value: ns } });
    fireEvent.click(screen.getByRole('button', { name: 'List VMs' }));
  }
  async function pickVM(name = 'web01') {
    await loadNamespace();
    fireEvent.click(await screen.findByRole('radio', { name: `Choose OpenShift Virtualization VM ${name}` }));
  }
  async function toNetwork() {
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.60' } });
    await next();
  }

  test('is offered only when v2vd reports a cluster configured', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await radio('vSphere VM');
    expect(screen.queryByRole('radio', { name: 'OpenShift Virtualization VM' })).toBeNull();
  });

  test('asks for a namespace, then lists its VMs with state and firmware', async () => {
    const fake = installFakeApi(withOCPV());
    render(<PlanMove />);
    await loadNamespace();
    const row = (await screen.findByRole('radio', { name: 'Choose OpenShift Virtualization VM web01' })).closest('tr')!;
    expect(row.textContent).toContain('Running');
    expect(row.textContent).toContain('efi');
    expect(fake.called('GET', '/ocpv/vms')[0].query.get('namespace')).toBe('v2v-b17');
    expect(why()).toMatch(/Choose a VM/);
  });

  test('does not ask the cluster for a namespace that is not a name', async () => {
    const fake = installFakeApi(withOCPV());
    render(<PlanMove />);
    await loadNamespace('Not A Name');
    expect(await screen.findByText(/lowercase letters, digits or hyphens/)).toBeTruthy();
    expect(fake.called('GET', '/ocpv/vms')).toHaveLength(0);
  });

  test('says why the list is missing when v2vd cannot read the cluster', async () => {
    installFakeApi({ ...withOCPV(), 'GET /ocpv/vms': { status: 502, json: { error: 'the cluster did not answer', next: 'check the token', code: 'ocpv-request-failed' } } });
    render(<PlanMove />);
    await loadNamespace();
    await screen.findByText('the cluster did not answer');
  });

  test('the stop choice has help', async () => {
    installFakeApi(withOCPV());
    render(<PlanMove />);
    await pickVM();
    expect(screen.getByRole('checkbox', { name: 'Stop the VM if running' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'About stopping the VM' })).toBeTruthy();
    expect(screen.queryByRole('checkbox', { name: 'Turn off if it does not shut down' })).toBeNull();
  });

  test('proposes with source, namespace, vm and stopSource, and the typed address', async () => {
    const fake = installFakeApi(withOCPV());
    render(<PlanMove />);
    await pickVM();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Stop the VM if running' }));
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    expect(screen.queryByRole('radio', { name: /Let the subnet choose/ })).toBeNull();
    expect(why()).toMatch(/Type the address/);
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '10.0.0.60' } });
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
    expect(screen.queryByRole('radio', { name: 'Warm' })).toBeNull();
    await propose();
    const body = bodyOf(fake, 'POST', '/plans');
    expect(body).toMatchObject({ source: 'ocpv', namespace: 'v2v-b17', vm: 'web01', stopSource: true, ip: '10.0.0.60', subnet: 'sn-1' });
    expect('allowTurnOff' in body).toBe(false);
    expect('warm' in body).toBe(false);
  });

  test('without the stop choice the request has no stopSource', async () => {
    const fake = installFakeApi(withOCPV());
    render(<PlanMove />);
    await pickVM();
    await toNetwork();
    await propose();
    expect('stopSource' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test('the summary names the source and namespace, and starting sends the saved plan', async () => {
    const fake = installFakeApi(withOCPV());
    render(<PlanMove />);
    await pickVM();
    await toNetwork();
    await propose();
    await next();
    await next();
    expect(screen.getAllByText('OpenShift Virtualization VM').length).toBeGreaterThan(0);
    expect(screen.getByText('v2v-b17')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'cold', planId: 'p1a2b3c4' });
  });
});

describe('a Classic move', () => {
  beforeEach(() => resetWizard());
  const withClassic = (over: Record<string, unknown> = {}) =>
    routes({
      'GET /settings': { json: { ...settings, classic: 'api.softlayer.com' } },
      'GET /classic/virtual-servers': { json: classicServer },
      'GET /classic/bare-metal-servers': { json: { ...classicServer, id: 2002, hostname: 'bm01.example.test', readWay: 'rescue', disks: 2 } },
      'POST /plans': { status: 201, json: saved(classicPlan) },
      ...over,
    });
  async function find(kind = 'Classic virtual server', ref = 'web01') {
    fireEvent.click(await radio(kind));
    fireEvent.change(await screen.findByLabelText('Classic id or host name'), { target: { value: ref } });
    fireEvent.click(screen.getByRole('button', { name: 'Find server' }));
  }
  const found = async (name: string) => within(await screen.findByTestId('classic-server')).getByText(name);
  async function toProposal() {
    await next();
    await screen.findByRole('heading', { name: 'Network' });
    fireEvent.click(await radio('Choose subnet v2v-subnet'));
    fireEvent.click(await radio(/Let the subnet choose/));
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
  }

  test('is offered only when v2vd reports a Classic account', async () => {
    installFakeApi(routes());
    render(<PlanMove />);
    await radio('vSphere VM');
    expect(screen.queryByRole('radio', { name: 'Classic virtual server' })).toBeNull();
    expect(screen.queryByRole('radio', { name: 'Classic bare metal server' })).toBeNull();
  });

  test('offers both Classic sources when an account is set', async () => {
    installFakeApi(withClassic());
    render(<PlanMove />);
    await radio('Classic virtual server');
    await radio('Classic bare metal server');
  });

  test('finds a virtual server by host name and shows what Classic reports', async () => {
    const fake = installFakeApi(withClassic());
    render(<PlanMove />);
    await find();
    await found('web01.example.test');
    const call = fake.called('GET', '/classic/virtual-servers')[0];
    expect(call.query.get('ref')).toBe('web01');
    expect(screen.getByText(/fra02/)).toBeTruthy();
    expect(screen.getByText(/Ubuntu 22.04/)).toBeTruthy();
    expect(screen.getByText(/v2vd starts IBM's rescue system/)).toBeTruthy();
    await waitFor(() => expect(nextButton().disabled).toBe(false));
  });

  test('a bare metal server is found through the bare metal call', async () => {
    const fake = installFakeApi(withClassic());
    render(<PlanMove />);
    await find('Classic bare metal server', '2002');
    await found('bm01.example.test');
    expect(fake.called('GET', '/classic/bare-metal-servers')).toHaveLength(1);
    expect(fake.called('GET', '/classic/virtual-servers')).toHaveLength(0);
  });

  test('says why a server is not found', async () => {
    installFakeApi(withClassic({ 'GET /classic/virtual-servers': { status: 404, json: { error: 'no Classic server "nope" was found', next: 'check the id', code: 'classic-not-found' } } }));
    render(<PlanMove />);
    await find('Classic virtual server', 'nope');
    await screen.findByText('no Classic server "nope" was found');
    expect(why()).toMatch(/Find a Classic server/);
  });

  test('attached storage must be accepted as left behind before going on', async () => {
    installFakeApi(withClassic({ 'GET /classic/virtual-servers': { json: { ...classicServer, networkStorage: 2 } } }));
    render(<PlanMove />);
    await find();
    await found('web01.example.test');
    expect(why()).toMatch(/stays in Classic/);
    expect(nextButton().disabled).toBe(true);
    fireEvent.click(screen.getByRole('checkbox', { name: /Storage stays in Classic/ }));
    await waitFor(() => expect(nextButton().disabled).toBe(false));
  });

  test('a Windows virtual server is read by image, and says what that needs when no Object Storage is set', async () => {
    installFakeApi(withClassic({ 'GET /classic/virtual-servers': { json: { ...classicServer, os: 'Windows Server 2022', readWay: 'image', objectStorage: false, rootPasswordRecorded: false } } }));
    render(<PlanMove />);
    await find();
    await screen.findByText(/captures an image of every disk/);
    expect(screen.getByText(/CLASSIC_COS_INSTANCE/)).toBeTruthy();
    expect(screen.queryByText(/starts IBM's rescue system/)).toBeNull();
    expect(screen.queryAllByText(/no root password/)).toHaveLength(0);
  });

  test('a Windows virtual server with Object Storage set raises no warning about it', async () => {
    installFakeApi(withClassic({ 'GET /classic/virtual-servers': { json: { ...classicServer, os: 'Windows Server 2022', readWay: 'image', objectStorage: true } } }));
    render(<PlanMove />);
    await find();
    await screen.findByText(/captures an image of every disk/);
    expect(screen.queryByText(/CLASSIC_COS_INSTANCE/)).toBeNull();
  });

  test('warns when v2vd is forbidden to start the rescue system, or the server has no recorded password', async () => {
    installFakeApi(withClassic({ 'GET /classic/virtual-servers': { json: { ...classicServer, rescueAllowed: false, rootPasswordRecorded: false } } }));
    render(<PlanMove />);
    await find();
    await screen.findByText(/CLASSIC_ALLOW_RESCUE/);
    expect(screen.getAllByText(/no root password/).length).toBeGreaterThan(0);
    expect(screen.queryByText(/v2vd starts IBM's rescue system/)).toBeNull();
  });

  test('a warm Classic plan sends warm, shows the agent plan and starts with mode warm', async () => {
    const agentPlan = { ...classicPlan, mode: 'warm', sourceMode: 'agent' };
    const fake = installFakeApi(withClassic({ 'POST /plans': { status: 201, json: saved(agentPlan) } }));
    render(<PlanMove />);
    await find();
    await found('web01.example.test');
    await toProposal();
    fireEvent.click(screen.getByRole('radio', { name: 'Warm' }));
    await propose();
    expect(bodyOf(fake, 'POST', '/plans')).toMatchObject({ source: 'classic-vsi', vm: '1001', warm: true });
    await next();
    await next();
    await screen.findByText(/Mode: warm/);
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'warm', planId: 'p1a2b3c4' });
  });

  test('proposes with the Classic source, the server id and no address, and starting sends the saved plan', async () => {
    const fake = installFakeApi(withClassic({ 'GET /classic/virtual-servers': { json: { ...classicServer, networkStorage: 1 } } }));
    render(<PlanMove />);
    await find();
    await found('web01.example.test');
    fireEvent.click(screen.getByRole('checkbox', { name: /Storage stays in Classic/ }));
    await toProposal();
    expect(screen.getByRole('radio', { name: 'Cold' })).toBeTruthy();
    await propose();
    const body = bodyOf(fake, 'POST', '/plans');
    expect(body).toMatchObject({ source: 'classic-vsi', vm: '1001', subnet: 'sn-1', acceptNetworkStorageLeft: true });
    expect('ip' in body).toBe(false);
    expect('warm' in body).toBe(false);
    await next();
    await next();
    expect(screen.getAllByText('Classic virtual server').length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole('button', { name: 'Start move' }));
    await waitFor(() => expect(fake.called('POST', '/moves')).toHaveLength(1));
    expect(bodyOf(fake, 'POST', '/moves')).toEqual({ mode: 'cold', planId: 'p1a2b3c4' });
  });

  test('the review summary names the Classic server and how its disks are read', async () => {
    installFakeApi(withClassic({ 'POST /plans': { status: 201, json: saved({ ...classicPlan, classic: { ...classicPlan.classic, readWay: 'image' } }) } }));
    render(<PlanMove />);
    await find();
    await found('web01.example.test');
    await toProposal();
    await propose();
    await next();
    const summary = within(await screen.findByTestId('plan-summary'));
    expect(summary.getByText('web01.example.test (id 1001, fra02)')).toBeTruthy();
    expect(summary.getByText('by capturing an image and exporting it to Object Storage')).toBeTruthy();
  });

  test('without attached storage the request has no acceptNetworkStorageLeft', async () => {
    const fake = installFakeApi(withClassic());
    render(<PlanMove />);
    await find('Classic bare metal server', '2002');
    await found('bm01.example.test');
    await toProposal();
    await propose();
    const body = bodyOf(fake, 'POST', '/plans');
    expect(body.source).toBe('classic-bm');
    expect(body.vm).toBe('2002');
    expect('acceptNetworkStorageLeft' in body).toBe(false);
  });

  test('with two Classic accounts the account is chosen and goes with the lookup and the plan', async () => {
    const accounts = [
      { name: 'classic', kind: 'classic', address: 'api.softlayer.com', certificate: 'system', default: true, state: 'active' },
      { name: 'other-account', kind: 'classic', address: 'api.softlayer.com', certificate: 'system', default: false, state: 'active' },
    ];
    const fake = installFakeApi(withClassic({ 'GET /sources': { json: accounts } }));
    render(<PlanMove />);
    fireEvent.click(await radio('Classic virtual server'));
    fireEvent.change(await screen.findByLabelText('Source name'), { target: { value: 'other-account' } });
    fireEvent.change(screen.getByLabelText('Classic id or host name'), { target: { value: 'web01' } });
    fireEvent.click(screen.getByRole('button', { name: 'Find server' }));
    await found('web01.example.test');
    expect(fake.called('GET', '/classic/virtual-servers')[0].query.get('source')).toBe('other-account');
    await toProposal();
    await propose();
    expect(bodyOf(fake, 'POST', '/plans').sourceName).toBe('other-account');
  });
});

describe('several sources', () => {
  const parisVMs = [{ ...vsphereVMs[0], moref: 'vm-9', name: 'pa01' }];
  const several = (over: Record<string, unknown> = {}) =>
    routes({
      'GET /sources': { json: twoVCenters },
      'GET /vsphere/vms': ({ query }: Call) => ({ json: query.get('source') === 'paris-vc' ? parisVMs : vsphereVMs }),
      ...over,
    });

  test('a kind with two sources offers a chooser with the default selected, and the VM list follows it', async () => {
    const fake = installFakeApi(several());
    render(<PlanMove />);
    const chooser = (await screen.findByLabelText('Source name')) as HTMLSelectElement;
    expect(chooser.value).toBe('vcenter');
    expect(within(chooser).getAllByRole('option').map((o) => o.getAttribute('value'))).toEqual(['vcenter', 'paris-vc']);
    await radio('Choose VM app01');
    fireEvent.change(chooser, { target: { value: 'paris-vc' } });
    await radio('Choose VM pa01');
    expect(screen.queryByRole('radio', { name: 'Choose VM app01' })).toBeNull();
    expect(fake.called('GET', '/vsphere/vms').at(-1)?.query.get('source')).toBe('paris-vc');
  });

  test('the plan request names the chosen source', async () => {
    const fake = installFakeApi(several());
    render(<PlanMove />);
    fireEvent.change(await screen.findByLabelText('Source name'), { target: { value: 'paris-vc' } });
    await pickVM('pa01');
    await network();
    await next();
    await screen.findByRole('heading', { name: 'Proposed plan' });
    await propose();
    expect(bodyOf(fake, 'POST', '/plans')).toMatchObject({ vm: 'vm-9', sourceName: 'paris-vc' });
  });

  test('a kind with one source has no chooser, and the page is as it was', async () => {
    resetWizard();
    const withSources = installFakeApi(routes({ 'GET /sources': { json: oneOfEach } }));
    const a = render(<PlanMove />);
    await radio('Choose VM app01');
    await waitFor(() => expect(withSources.called('GET', '/sources').length).toBeGreaterThan(0));
    expect(screen.queryByLabelText('Source name')).toBeNull();
    expect(withSources.called('GET', '/vsphere/vms')[0].query.get('source')).toBeNull();
    const shown = markup(a.container);
    a.unmount();
    resetWizard();
    installFakeApi(routes());
    const b = render(<PlanMove />);
    await radio('Choose VM app01');
    expect(markup(b.container)).toBe(shown);
  });
});
