import { expect, test } from 'vitest';
import { formatDuration, gib, isSet, moveSourceLabel } from './format';

test('Go\'s zero time is no time', () => {
  expect(isSet('0001-01-01T00:00:00Z')).toBe(false);
  expect(isSet(undefined)).toBe(false);
  expect(isSet('2026-11-26T10:00:00Z')).toBe(true);
});

test('a duration is written in hours, minutes and seconds', () => {
  expect(formatDuration('2026-11-26T10:00:00Z', '2026-11-26T11:02:03Z')).toBe('1 h 02 min 03 s');
  expect(formatDuration('2026-11-26T10:00:00Z', '2026-11-26T10:00:09Z')).toBe('9 s');
});

test('sizes are in GiB', () => {
  expect(gib(32212254720)).toBe('30.0 GiB');
});

test('a move source is named as the page says it', () => {
  expect(moveSourceLabel(undefined)).toBe('vSphere');
  expect(moveSourceLabel('vsphere')).toBe('vSphere');
  expect(moveSourceLabel('veeam')).toBe('Veeam');
  expect(moveSourceLabel('ova')).toBe('OVA file');
  expect(moveSourceLabel('hyperv')).toBe('Hyper-V');
  expect(moveSourceLabel('ocpv')).toBe('OpenShift Virtualization');
  expect(moveSourceLabel('xen')).toBe('xen');
});
