import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { setCsrf } from '../api';
import { installFakeApi } from '../test/fakeApi';
import { settings } from '../test/fixtures';
import MappingForm from './MappingForm';
import Mappings from './Mappings';

const lab = { name: 'lab', networks: { 'VM Network': 'v2v-subnet', 'Backup Net': 'v2v-other' }, datastores: { ds1: 'general-purpose' }, resourceGroup: 'vsphere-2-vpc-rg', tags: ['project:vsphere-2-vpc', 'team:a'] };
const subnets = [
  { id: 'sn-1', name: 'v2v-subnet', zone: 'eu-de-3', cidr: '10.0.0.0/24', availableIps: 200, vpc: 'v2v-vpc' },
  { id: 'sn-2', name: 'v2v-other', zone: 'eu-de-3', cidr: '10.0.1.0/24', availableIps: 100, vpc: 'v2v-vpc' },
];
const profiles = ['general-purpose', '5iops-tier', '10iops-tier', 'custom', 'sdp'];

beforeEach(() => {
  setCsrf('c1');
  window.history.replaceState(null, '', '/mappings');
});
afterEach(() => vi.unstubAllGlobals());

describe('Mappings list', () => {
  test('shows each mapping with its counts, resource group and tags', async () => {
    installFakeApi({ 'GET /mappings': { json: [{ name: 'alpha' }, lab] } });
    render(<Mappings />);
    const row = (await screen.findByRole('link', { name: 'lab' })).closest('tr')!;
    expect(row.textContent).toContain('vsphere-2-vpc-rg');
    expect(within(row).getByText('2')).toBeTruthy();
    expect(row.textContent).toContain('project:vsphere-2-vpc, team:a');
    expect(screen.getByRole('link', { name: 'alpha' })).toBeTruthy();
    fireEvent.click(screen.getByRole('link', { name: 'lab' }));
    expect(window.location.pathname).toBe('/mappings/lab');
  });

  test('shows the security groups and SSH key of a mapping', async () => {
    installFakeApi({ 'GET /mappings': { json: [{ ...lab, securityGroups: ['v2v-ssh', 'v2v-app'], sshKey: 'v2v-key' }] } });
    render(<Mappings />);
    const row = (await screen.findByRole('link', { name: 'lab' })).closest('tr')!;
    expect(row.textContent).toContain('v2v-ssh, v2v-app');
    expect(row.textContent).toContain('v2v-key');
  });

  test('an empty list says there are no mappings and links to Create a mapping', async () => {
    installFakeApi({ 'GET /mappings': { json: [] } });
    render(<Mappings />);
    await screen.findByText('No mappings yet');
    expect(screen.getAllByRole('link', { name: 'Create a mapping' })[0].getAttribute('href')).toBe('/mappings/new');
  });

  test('Delete asks in the page, then asks v2vd, then shows the list without the mapping', async () => {
    let deleted = false;
    const fake = installFakeApi({
      'GET /mappings': () => ({ json: deleted ? [] : [lab] }),
      'DELETE /mappings/lab': () => {
        deleted = true;
        return { json: { deleted: 'lab' } };
      },
    });
    render(<Mappings />);
    fireEvent.click(await screen.findByRole('button', { name: 'Delete lab' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog.textContent).toContain('lab');
    expect(fake.called('DELETE', '/mappings/lab')).toHaveLength(0);
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete the mapping' }));
    await screen.findByText('No mappings yet');
    expect(fake.called('DELETE', '/mappings/lab')[0].headers['x-csrf-token']).toBe('c1');
  });

  test('backing out of the question deletes nothing', async () => {
    const fake = installFakeApi({ 'GET /mappings': { json: [lab] } });
    render(<Mappings />);
    fireEvent.click(await screen.findByRole('button', { name: 'Delete lab' }));
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Keep it' }));
    expect(fake.calls.filter((c) => c.method === 'DELETE')).toHaveLength(0);
  });

  test('a failed delete shows v2vd words and keeps the row', async () => {
    installFakeApi({
      'GET /mappings': { json: [lab] },
      'DELETE /mappings/lab': { status: 404, json: { error: 'no mapping named lab', next: 'list them', code: 'mapping-not-found' } },
    });
    render(<Mappings />);
    fireEvent.click(await screen.findByRole('button', { name: 'Delete lab' }));
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete the mapping' }));
    await screen.findByText('no mapping named lab');
    expect(screen.getByRole('link', { name: 'lab' })).toBeTruthy();
  });
});

const formRoutes = (over = {}) => ({
  'GET /settings': { json: settings },
  'GET /vpc/subnets': { json: subnets },
  ...over,
});

const groups = [
  { id: 'sg-1', name: 'v2v-ssh' },
  { id: 'sg-2', name: 'v2v-app' },
];
const keys = [
  { id: 'k-1', name: 'v2v-key', type: 'rsa' },
  { id: 'k-2', name: 'ops-ed', type: 'ed25519' },
];

describe('Mapping form', () => {
  beforeEach(() => window.history.replaceState(null, '', '/mappings/new'));

  test('creates a mapping: networks to subnets of the region, datastores to the known profiles, resource group and tags', async () => {
    const fake = installFakeApi(formRoutes({ 'PUT /mappings/lab': ({ body }: { body: unknown }) => ({ json: body }) }));
    render(<MappingForm />);
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'lab' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add network' }));
    fireEvent.change(screen.getByLabelText('vCenter network 1'), { target: { value: 'VM Network' } });
    const subnet = (await screen.findByLabelText('Subnet for network 1')) as HTMLSelectElement;
    await waitFor(() => expect(within(subnet).getAllByRole('option').map((o) => o.textContent)).toContain('v2v-subnet (10.0.0.0/24, eu-de-3)'));
    fireEvent.change(subnet, { target: { value: 'v2v-subnet' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add datastore' }));
    fireEvent.change(screen.getByLabelText('Datastore 1'), { target: { value: 'ds1' } });
    const profile = screen.getByLabelText('Volume profile for datastore 1') as HTMLSelectElement;
    expect(within(profile).getAllByRole('option').map((o) => o.getAttribute('value'))).toEqual(profiles);
    fireEvent.change(profile, { target: { value: '5iops-tier' } });
    fireEvent.change(screen.getByLabelText('Resource group'), { target: { value: 'vsphere-2-vpc-rg' } });
    fireEvent.change(screen.getByLabelText('Tags'), { target: { value: 'project:vsphere-2-vpc, team:a' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await waitFor(() => expect(window.location.pathname).toBe('/mappings'));
    expect(fake.called('GET', '/vpc/subnets')[0].query.get('region')).toBe('eu-de');
    const put = fake.called('PUT', '/mappings/lab')[0];
    expect(put.body).toEqual({
      name: 'lab',
      networks: { 'VM Network': 'v2v-subnet' },
      datastores: { ds1: '5iops-tier' },
      resourceGroup: 'vsphere-2-vpc-rg',
      tags: ['project:vsphere-2-vpc', 'team:a'],
    });
    expect(put.headers['x-csrf-token']).toBe('c1');
  });

  test('Save needs a valid name, and a half-filled row says what is missing', async () => {
    installFakeApi(formRoutes());
    render(<MappingForm />);
    const save = await screen.findByRole('button', { name: 'Save mapping' });
    expect(save.hasAttribute('disabled')).toBe(true);
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Bad_Name' } });
    expect(screen.getByText(/lower-case letters, digits and hyphens/)).toBeTruthy();
    expect(save.hasAttribute('disabled')).toBe(true);
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'lab' } });
    expect(save.hasAttribute('disabled')).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Add network' }));
    fireEvent.change(screen.getByLabelText('vCenter network 1'), { target: { value: 'VM Network' } });
    expect(save.hasAttribute('disabled')).toBe(true);
    expect(screen.getByText('Choose the subnet of network 1, or remove the row.')).toBeTruthy();
  });

  test('a mapping with no rows is saved with no networks and no datastores', async () => {
    const fake = installFakeApi(formRoutes({ 'PUT /mappings/bare': ({ body }: { body: unknown }) => ({ json: body }) }));
    render(<MappingForm />);
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'bare' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await waitFor(() => expect(fake.called('PUT', '/mappings/bare')).toHaveLength(1));
    expect(fake.called('PUT', '/mappings/bare')[0].body).toEqual({ name: 'bare' });
  });

  test('edits a mapping: loads it, keeps its name fixed, and sends the change', async () => {
    const fake = installFakeApi(formRoutes({ 'GET /mappings/lab': { json: lab }, 'PUT /mappings/lab': ({ body }: { body: unknown }) => ({ json: body }) }));
    render(<MappingForm name="lab" />);
    const name = (await screen.findByLabelText('Name')) as HTMLInputElement;
    await waitFor(() => expect(name.value).toBe('lab'));
    expect(name.disabled).toBe(true);
    // the rows are in the order of the network names
    expect((screen.getByLabelText('vCenter network 1') as HTMLInputElement).value).toBe('Backup Net');
    const subnet = screen.getByLabelText('Subnet for network 1') as HTMLSelectElement;
    await waitFor(() => expect(subnet.value).toBe('v2v-other'));
    // the select offers only the saved subnet until the region's list arrives; a change to a subnet it does not offer is dropped
    await waitFor(() => expect(within(subnet).getAllByRole('option').map((o) => o.textContent)).toContain('v2v-subnet (10.0.0.0/24, eu-de-3)'));
    fireEvent.change(subnet, { target: { value: 'v2v-subnet' } });
    fireEvent.click(screen.getByRole('button', { name: 'Remove datastore 1' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await waitFor(() => expect(window.location.pathname).toBe('/mappings'));
    expect(fake.called('PUT', '/mappings/lab')[0].body).toEqual({
      name: 'lab',
      networks: { 'VM Network': 'v2v-subnet', 'Backup Net': 'v2v-subnet' },
      resourceGroup: 'vsphere-2-vpc-rg',
      tags: ['project:vsphere-2-vpc', 'team:a'],
    });
  });

  test('a per-source block the mapping was loaded with is sent back unchanged on save', async () => {
    const sources = { 'paris-vc': { networks: { 'VM Network': 'v2v-other' }, datastores: { ds1: '5iops-tier' } } };
    const fake = installFakeApi(formRoutes({ 'GET /mappings/lab': { json: { ...lab, sources } }, 'PUT /mappings/lab': ({ body }: { body: unknown }) => ({ json: body }) }));
    render(<MappingForm name="lab" />);
    await waitFor(() => expect((screen.getByLabelText('Subnet for network 1') as HTMLSelectElement).value).toBe('v2v-other'));
    fireEvent.click(screen.getByRole('button', { name: 'Remove datastore 1' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await waitFor(() => expect(window.location.pathname).toBe('/mappings'));
    expect(fake.called('PUT', '/mappings/lab')[0].body).toMatchObject({ name: 'lab', sources });
  });

  test('a subnet the region does not list is kept as it was saved', async () => {
    installFakeApi(formRoutes({ 'GET /mappings/lab': { json: { name: 'lab', networks: { n: 'gone-subnet' } } } }));
    render(<MappingForm name="lab" />);
    await waitFor(() => expect((screen.getByLabelText('Subnet for network 1') as HTMLSelectElement).value).toBe('gone-subnet'));
  });

  test('a refusal from v2vd is shown in its words and the page stays', async () => {
    installFakeApi(formRoutes({ 'PUT /mappings/lab': { status: 422, json: { error: 'the mapping is not valid: the name', next: 'fix it', code: 'mapping-invalid' } } }));
    render(<MappingForm />);
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'lab' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await screen.findByText('the mapping is not valid: the name');
    expect(window.location.pathname).toBe('/mappings/new');
  });

  test('a mapping that does not exist says so', async () => {
    installFakeApi(formRoutes({ 'GET /mappings/zz': { status: 404, json: { error: 'no mapping named zz', next: 'list them', code: 'mapping-not-found' } } }));
    render(<MappingForm name="zz" />);
    await screen.findByText('no mapping named zz');
  });

  test('subnets that cannot be listed say why and can be listed again', async () => {
    installFakeApi(formRoutes({ 'GET /vpc/subnets': { status: 500, json: { error: 'IBM Cloud did not answer', next: 'try again' } } }));
    render(<MappingForm />);
    await screen.findByText('IBM Cloud did not answer');
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
  });

  test('holds security groups of the mapped subnets VPC and an SSH key', async () => {
    const fake = installFakeApi(
      formRoutes({
        'GET /vpc/security-groups': { json: groups },
        'GET /vpc/keys': { json: keys },
        'PUT /mappings/lab': ({ body }: { body: unknown }) => ({ json: body }),
      }),
    );
    render(<MappingForm />);
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'lab' } });
    fireEvent.click(await screen.findByRole('checkbox', { name: 'v2v-ssh' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'v2v-app' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'v2v-app' }));
    await waitFor(() => expect(within(screen.getByLabelText('SSH key') as HTMLSelectElement).getAllByRole('option').map((o) => o.textContent)).toContain('v2v-key (rsa)'));
    fireEvent.change(screen.getByLabelText('SSH key'), { target: { value: 'v2v-key' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await waitFor(() => expect(window.location.pathname).toBe('/mappings'));
    expect(fake.called('GET', '/vpc/security-groups')[0].query.get('vpc')).toBe('v2v-vpc');
    expect(fake.called('PUT', '/mappings/lab')[0].body).toEqual({ name: 'lab', securityGroups: ['v2v-ssh'], sshKey: 'v2v-key' });
  });

  test('a mapping edited keeps its groups and key, even a group the VPC no longer lists', async () => {
    const fake = installFakeApi(
      formRoutes({
        'GET /mappings/lab': { json: { ...lab, securityGroups: ['v2v-ssh', 'old-group'], sshKey: 'v2v-key' } },
        'GET /vpc/security-groups': { json: groups },
        'GET /vpc/keys': { json: keys },
        'PUT /mappings/lab': ({ body }: { body: unknown }) => ({ json: body }),
      }),
    );
    render(<MappingForm name="lab" />);
    await waitFor(() => expect((screen.getByRole('checkbox', { name: 'v2v-ssh' }) as HTMLInputElement).checked).toBe(true));
    expect((screen.getByRole('checkbox', { name: 'old-group' }) as HTMLInputElement).checked).toBe(true);
    await waitFor(() => expect((screen.getByLabelText('SSH key') as HTMLSelectElement).value).toBe('v2v-key'));
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await waitFor(() => expect(window.location.pathname).toBe('/mappings'));
    expect((fake.called('PUT', '/mappings/lab')[0].body as { securityGroups: string[] }).securityGroups).toEqual(['v2v-ssh', 'old-group']);
  });
});
