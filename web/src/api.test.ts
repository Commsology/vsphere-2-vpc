import { afterEach, expect, test, vi } from 'vitest';
import { api } from './api';
import { installFakeApi } from './test/fakeApi';

afterEach(() => vi.unstubAllGlobals());

// The paths and queries v2vd's routes take (internal/api/api.go routes).
test('the list calls use the paths and query names of v2vd', async () => {
  const fake = installFakeApi({
    'GET /vsphere/vms': { json: [] },
    'GET /vpc/zones': { json: [] },
    'GET /vpc/subnets': { json: [] },
    'GET /vpc/security-groups': { json: [] },
    'GET /vpc/profiles': { json: [] },
    'GET /vpc/keys': { json: [] },
    'GET /vpc/images': { json: [] },
    'GET /settings': { json: {} },
  });
  await api.vsphereVMs();
  await api.vsphereVMs('/DC/vm/lab');
  await api.zones('eu-de');
  await api.subnets('eu-de');
  await api.subnets('eu-de', 'v2v-vpc');
  await api.securityGroups('eu-de', 'v2v-vpc');
  await api.profiles('eu-de');
  await api.keys('eu-de');
  await api.images('eu-de');
  await api.settings();
  const seen = fake.calls.map((c) => `${c.path}?${c.query.toString()}`);
  expect(seen).toEqual([
    '/vsphere/vms?',
    '/vsphere/vms?folder=%2FDC%2Fvm%2Flab',
    '/vpc/zones?region=eu-de',
    '/vpc/subnets?region=eu-de',
    '/vpc/subnets?region=eu-de&vpc=v2v-vpc',
    '/vpc/security-groups?region=eu-de&vpc=v2v-vpc',
    '/vpc/profiles?region=eu-de',
    '/vpc/keys?region=eu-de',
    '/vpc/images?region=eu-de',
    '/settings?',
  ]);
});

test('a refused plan throws an ApiError that carries the code and every refusal', async () => {
  const refusals = [{ code: 'plan-no-subnet', message: 'the plan names no subnet', help: '/docs/reference/errors/#plan-no-subnet' }];
  installFakeApi({ 'POST /plans': { status: 422, json: { error: 'the plan would be refused: x', next: 'fix it', code: 'plan-no-subnet', help: '/h', refusals } } });
  const err = await api.proposePlan({ vm: 'app01' }).catch((e) => e);
  expect(err.status).toBe(422);
  expect(err.code).toBe('plan-no-subnet');
  expect(err.refusals).toEqual(refusals);
});
