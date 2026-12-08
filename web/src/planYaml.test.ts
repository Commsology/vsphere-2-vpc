import { describe, expect, test } from 'vitest';
import { planYaml } from './planYaml';
import { veeamPlan, warmPlan } from './test/planFixtures';
import vsphereFile from '../testdata/plan.yaml?raw';
import veeamFile from '../testdata/plan-veeam.yaml?raw';

// web/testdata/plan.yaml and plan-veeam.yaml are also read by the Go test web/plan_yaml_test.go, which loads them with
// the code `v2v move start` uses, so the file this page offers is a file v2v accepts.

describe('planYaml', () => {
  test('writes a warm vSphere plan as the file in testdata/plan.yaml', () => {
    expect(planYaml(warmPlan)).toBe(vsphereFile);
  });

  test('writes a Veeam plan as the file in testdata/plan-veeam.yaml', () => {
    expect(planYaml(veeamPlan)).toBe(veeamFile);
  });

  test('leaves out empty values and false, and keeps zero', () => {
    const y = planYaml({ ...warmPlan, extra: '', none: null, off: false, list: [], empty: {}, zero: 0 });
    expect(y).not.toMatch(/^(extra|none|off|list|empty):/m);
    expect(y).toContain('zero: 0\n');
    expect(y).not.toContain('secureBoot');
  });

  test('keeps a field it does not know, in the order it came', () => {
    const y = planYaml({ ...warmPlan, later: { deep: ['a', 'b'] } });
    expect(y.endsWith('later:\n  deep:\n    - "a"\n    - "b"\n')).toBe(true);
  });

  test('quotes a string that holds quotes or a colon', () => {
    const y = planYaml(veeamPlan);
    expect(y).toContain('reason: "drill: \\"known good\\""');
  });
});
