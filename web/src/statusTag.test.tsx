import { render, screen } from '@testing-library/react';
import { expect, test } from 'vitest';
import type { MoveRecord } from './api';
import StatusTag, { statusOf, type MoveStatus } from './components/StatusTag';
import { record } from './test/fixtures';

const rec = (status: string, errorCode?: string): MoveRecord => ({ ...record, outcome: { status, errorCode } });

test('statusOf names the five statuses of a move', () => {
  expect(statusOf(rec('running'))).toBe('running');
  expect(statusOf(rec('succeeded'))).toBe('succeeded');
  expect(statusOf(rec('failed', 'step-copy-convert-failed'))).toBe('failed');
  expect(statusOf(rec('fell-back'))).toBe('fell-back');
  expect(statusOf(rec('failed', 'move-cancelled'))).toBe('cancelled');
});

test('a move that failed for another reason is not cancelled, and move-cancelled on a running move is not either', () => {
  expect(statusOf(rec('failed'))).toBe('failed');
  expect(statusOf(rec('running', 'move-cancelled'))).toBe('running');
});

test.each([
  ['running', 'running'],
  ['succeeded', 'succeeded'],
  ['failed', 'failed'],
  ['fell-back', 'fell back'],
  ['cancelled', 'cancelled'],
] as [MoveStatus, string][])('the %s status shows its own icon and reads "%s"', (status, text) => {
  render(<StatusTag status={status} />);
  const shown = screen.getByText(text).closest('.v2v-status');
  expect(shown?.className).toContain(`v2v-status--${status}`);
  expect(shown?.querySelector('svg')).toBeTruthy();
});
