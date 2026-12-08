import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { installFakeApi, type Call } from '../test/fakeApi';
import { plan as coldPlan, settings } from '../test/fixtures';
import { resetWizard } from '../wizard';
import PlanMove from './PlanMove';

const vms = [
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
    nics: [{ label: 'Network adapter 1', network: 'vm', mac: '00:50:56:aa:bb:cc', ips: ['10.0.0.10'] }],
  },
];
const subnets = [{ id: 'sn-1', name: 'v2v-subnet', zone: 'eu-de-3', cidr: '10.0.0.0/24', availableIps: 200, vpc: 'v2v-vpc', resourceGroup: 'vsphere-2-vpc-rg' }];
const bmProfiles = [
  {
    name: 'mx3d-metal-16x128',
    family: 'memory',
    cores: 16,
    memoryGB: 128,
    boot: { count: 2, sizeGB: 480, interface: 'sata' },
    secondary: [{ count: 2, sizeGB: 7680, interface: 'nvme' }],
    capacityZones: ['eu-de-2', 'eu-de-3'],
    capacityInZone: true,
    priceKnown: true,
    usdPerHour: 2.5,
    usdPerDay: 60,
  },
  {
    name: 'bx2-metal-96x384',
    family: 'balanced',
    cores: 96,
    memoryGB: 384,
    boot: { count: 2, sizeGB: 480, interface: 'sata' },
    secondary: [],
    capacityZones: ['eu-de-1'],
    capacityInZone: false,
    priceKnown: false,
    priceWhy: 'the catalog has no price for it in eu-de',
  },
];
const twoDisks = [
  { ...coldPlan.disks[0] },
  { key: 2001, name: 'app01_1.vmdk', sizeBytes: 53687091200, role: 'data', capacityGB: 50, volumeProfile: 'general-purpose', datastore: 'ds1', datastoreType: 'nfs' },
];
const bmPlan = {
  ...coldPlan,
  disks: twoDisks,
  target: {
    ...coldPlan.target,
    kind: 'bare-metal',
    profile: 'mx3d-metal-16x128',
    bareMetal: {
      disks: [
        { diskKey: 2000, drive: 0, driveGB: 480 },
        { diskKey: 2001, drive: 1, driveGB: 7680 },
      ],
      nicDriver: 'same-kernel',
      keepFailedHours: 2,
    },
  },
};
const saved = (p: unknown) => ({ id: 'p1a2b3c4', created: '2026-11-30T10:00:00Z', plan: p, warnings: [] });

function routes(over: Record<string, unknown> = {}) {
  return {
    'GET /settings': { json: settings },
    'GET /mappings': { json: [] },
    'GET /vsphere/vms': { json: vms },
    'GET /vpc/subnets': { json: subnets },
    'GET /vpc/security-groups': { json: [] },
    'GET /vpc/profiles': { json: [{ name: 'bx2-2x8', family: 'balanced' }] },
    'GET /vpc/keys': { json: [] },
    'GET /vpc/images': { json: [{ id: 'i-1', name: 'ibm-ubuntu-24-04-minimal-amd64-1', os: 'Ubuntu Linux' }] },
    'GET /vpc/bare-metal-profiles': { json: bmProfiles },
    'POST /plans': ({ body }: Call) => ({ status: 201, json: saved((body as { targetKind?: string }).targetKind === 'bare-metal' ? bmPlan : coldPlan) }),
    'POST /plans/check': { json: { warnings: [] } },
    ...over,
  } as Parameters<typeof installFakeApi>[0];
}

beforeEach(() => {
  resetWizard();
  window.history.replaceState(null, '', '/plan');
});
afterEach(() => vi.unstubAllGlobals());

const nextButton = () => screen.getByRole('button', { name: 'Next' }) as HTMLButtonElement;
async function next() {
  await waitFor(() => expect(nextButton().disabled).toBe(false));
  fireEvent.click(nextButton());
}
async function toProposal() {
  render(<PlanMove />);
  fireEvent.click(await screen.findByRole('radio', { name: 'Choose VM app01' }));
  await next();
  await screen.findByRole('heading', { name: 'Network' });
  fireEvent.click(await screen.findByRole('radio', { name: 'Choose subnet v2v-subnet' }));
  await next();
  await screen.findByRole('heading', { name: 'Proposed plan' });
}
const bodyOf = (fake: ReturnType<typeof installFakeApi>, method: string, path: string) => fake.called(method, path).at(-1)?.body as Record<string, any>;
const chooseBareMetal = () => fireEvent.click(screen.getByRole('radio', { name: 'Bare metal server' }));

describe('the target choice', () => {
  test('defaults to a virtual server: no bare metal call, and none of its fields in the request', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    expect((screen.getByRole('radio', { name: 'Virtual server' }) as HTMLInputElement).checked).toBe(true);
    expect(screen.queryByRole('table', { name: 'Bare metal profiles' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByLabelText('Server name');
    expect(bodyOf(fake, 'POST', '/plans')).toEqual({ vm: 'vm-42', source: 'vsphere', subnet: 'sn-1', ip: '10.0.0.10', region: 'eu-de', warm: false });
    expect(fake.called('GET', '/vpc/bare-metal-profiles')).toHaveLength(0);
  });

  test('bare metal lists the profiles of the subnet zone with drives, capacity and price per hour and per day', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    chooseBareMetal();
    const table = await screen.findByRole('table', { name: 'Bare metal profiles' });
    const q = fake.called('GET', '/vpc/bare-metal-profiles')[0].query;
    expect(q.get('region')).toBe('eu-de');
    expect(q.get('zone')).toBe('eu-de-3');
    const row = within(table).getByRole('row', { name: /mx3d-metal-16x128/ });
    expect(row.textContent).toContain('16');
    expect(row.textContent).toContain('128 GB');
    expect(row.textContent).toContain('2 x 480 GB');
    expect(row.textContent).toContain('2 x 7680 GB');
    expect(row.textContent).toContain('Yes');
    expect(row.textContent).toContain('2.50');
    expect(row.textContent).toContain('60.00');
    const other = within(table).getByRole('row', { name: /bx2-metal-96x384/ });
    expect(other.textContent).toContain('No');
    expect(other.textContent).toContain('eu-de-1');
    expect(other.textContent).toContain('price unknown: the catalog has no price for it in eu-de');
  });

  test('a profile must be chosen before a plan is proposed, and the request carries the bare metal choices', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    chooseBareMetal();
    const propose = screen.getByRole('button', { name: 'Propose plan' }) as HTMLButtonElement;
    expect(propose.disabled).toBe(true);
    fireEvent.click(await screen.findByRole('radio', { name: 'Choose profile mx3d-metal-16x128' }));
    expect(propose.disabled).toBe(false);
    fireEvent.change(screen.getByLabelText('Network card driver'), { target: { value: 'newer-kernel' } });
    fireEvent.change(screen.getByLabelText('Hours to keep a failed server'), { target: { value: '6' } });
    fireEvent.click(propose);
    await screen.findByLabelText('Drive of app01_1.vmdk');
    expect(bodyOf(fake, 'POST', '/plans')).toEqual({
      vm: 'vm-42',
      source: 'vsphere',
      subnet: 'sn-1',
      ip: '10.0.0.10',
      region: 'eu-de',
      warm: false,
      targetKind: 'bare-metal',
      profile: 'mx3d-metal-16x128',
      nicDriver: 'newer-kernel',
      keepFailedHours: 6,
    });
  });

  test('an empty keep time is left out of the request, so the default applies', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    chooseBareMetal();
    fireEvent.click(await screen.findByRole('radio', { name: 'Choose profile mx3d-metal-16x128' }));
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByLabelText('Drive of app01_1.vmdk');
    expect('keepFailedHours' in bodyOf(fake, 'POST', '/plans')).toBe(false);
  });

  test("v2vd's refusal text is shown as it is, for any source: the page holds no rule of its own", async () => {
    installFakeApi(
      routes({
        'POST /plans': {
          status: 422,
          json: {
            error: 'the plan would be refused',
            refusals: [{ code: 'bm-source-not-vsphere', message: "a move onto a bare metal server reads only from these sources so far: hyperv, ocpv, ova, vsphere. This plan's source is veeam; plan a virtual server target, or one of those sources", help: '/docs/reference/errors/#bm-source-not-vsphere' }],
          },
        },
      }),
    );
    await toProposal();
    chooseBareMetal();
    fireEvent.click(await screen.findByRole('radio', { name: 'Choose profile mx3d-metal-16x128' }));
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByText("a move onto a bare metal server reads only from these sources so far: hyperv, ocpv, ova, vsphere. This plan's source is veeam; plan a virtual server target, or one of those sources");
  });

  test('profiles that cannot be listed are said so', async () => {
    installFakeApi(routes({ 'GET /vpc/bare-metal-profiles': { status: 503, json: { error: 'this server cannot make the bare metal calls', next: 'tell the administrator' } } }));
    await toProposal();
    chooseBareMetal();
    await screen.findByText('this server cannot make the bare metal calls');
  });

  test('changing the target drops the plan', async () => {
    installFakeApi(routes());
    await toProposal();
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByLabelText('Server name');
    chooseBareMetal();
    expect(screen.queryByLabelText('Server name')).toBeNull();
  });
});

describe('a bare metal plan', () => {
  async function planned() {
    const fake = installFakeApi(routes());
    await toProposal();
    chooseBareMetal();
    fireEvent.click(await screen.findByRole('radio', { name: 'Choose profile mx3d-metal-16x128' }));
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByLabelText('Drive of app01_1.vmdk');
    return fake;
  }

  test('shows the drive each disk goes to, and no volume settings', async () => {
    await planned();
    const boot = screen.getByLabelText('Drive of app01.vmdk') as HTMLSelectElement;
    const data = screen.getByLabelText('Drive of app01_1.vmdk') as HTMLSelectElement;
    expect(boot.value).toBe('0');
    expect(data.value).toBe('1');
    expect(within(data).getAllByRole('option').map((o) => o.textContent)).toEqual(['Boot drive (480 GB)', 'Drive 1 (7680 GB)', 'Drive 2 (7680 GB)']);
    expect(screen.queryByLabelText('Volume size of app01.vmdk')).toBeNull();
    expect(screen.queryByLabelText('Storage profile of app01.vmdk')).toBeNull();
    expect(screen.queryByLabelText('Stock image')).toBeNull();
    expect(screen.queryByLabelText('Server profile')).toBeNull();
  });

  test('a changed drive goes back to v2vd in the plan, with the drive size, and the plan is checked again', async () => {
    const fake = await planned();
    fireEvent.change(screen.getByLabelText('Drive of app01_1.vmdk'), { target: { value: '2' } });
    await waitFor(() => expect(fake.called('POST', '/plans/check')).toHaveLength(1));
    const sent = bodyOf(fake, 'POST', '/plans/check');
    expect(sent.target.bareMetal.disks).toEqual([
      { diskKey: 2000, drive: 0, driveGB: 480 },
      { diskKey: 2001, drive: 2, driveGB: 7680 },
    ]);
    expect(sent.target.bareMetal.nicDriver).toBe('same-kernel');
    expect(sent.target.kind).toBe('bare-metal');
  });

  test('the bill note says the server bills from the order until it is deleted', async () => {
    await planned();
    expect(screen.getByText(/bills by the hour from the order until it is deleted/)).toBeTruthy();
  });
});

describe('reusing a bare metal server', () => {
  const reusePlan = {
    ...bmPlan,
    target: { ...bmPlan.target, bareMetal: { ...bmPlan.target.bareMetal, reuseServer: 'v2v-lab-bm', confirmWipe: true } },
  };

  test('the request carries the server to reuse and the wipe confirmation, and leaves both out when empty', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    chooseBareMetal();
    fireEvent.click(await screen.findByRole('radio', { name: 'Choose profile mx3d-metal-16x128' }));
    fireEvent.change(screen.getByLabelText('Existing server to reuse'), { target: { value: ' v2v-lab-bm ' } });
    fireEvent.click(screen.getByLabelText('I accept that the move wipes this server'));
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByLabelText('Drive of app01_1.vmdk');
    const sent = bodyOf(fake, 'POST', '/plans');
    expect(sent.reuseServer).toBe('v2v-lab-bm');
    expect(sent.confirmWipe).toBe(true);
  });

  test('no server to reuse sends neither field', async () => {
    const fake = installFakeApi(routes());
    await toProposal();
    chooseBareMetal();
    fireEvent.click(await screen.findByRole('radio', { name: 'Choose profile mx3d-metal-16x128' }));
    fireEvent.click(screen.getByLabelText('I accept that the move wipes this server'));
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByLabelText('Drive of app01_1.vmdk');
    const sent = bodyOf(fake, 'POST', '/plans');
    expect('reuseServer' in sent || 'confirmWipe' in sent).toBe(false);
  });

  test('the plan shows the reused server and carries it when the plan is checked again', async () => {
    const fake = installFakeApi(routes({ 'POST /plans': { status: 201, json: saved(reusePlan) } }));
    await toProposal();
    chooseBareMetal();
    fireEvent.click(await screen.findByRole('radio', { name: 'Choose profile mx3d-metal-16x128' }));
    fireEvent.click(screen.getByRole('button', { name: 'Propose plan' }));
    await screen.findByLabelText('Drive of app01_1.vmdk');
    expect((screen.getByLabelText('Existing server to reuse') as HTMLInputElement).value).toBe('v2v-lab-bm');
    expect(screen.getByText(/already exists, billed whether or not this move runs/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Drive of app01_1.vmdk'), { target: { value: '2' } });
    await waitFor(() => expect(fake.called('POST', '/plans/check')).toHaveLength(1));
    const sent = bodyOf(fake, 'POST', '/plans/check');
    expect(sent.target.bareMetal.reuseServer).toBe('v2v-lab-bm');
    expect(sent.target.bareMetal.confirmWipe).toBe(true);
  });
});
