// Copied from veeam-vpc-restore@14e0e58 web/src/planYaml.ts; changed: generic, so it writes every key of the plan in the order received and a field the page does not know is kept; arrays of objects and nested objects are written.
import type { Plan } from './api';

// Writes a plan as the YAML file `v2v move start` reads (internal/plan): v2vd sends its keys in the order of the Go
// struct, which is the order the file has. Strings are always double-quoted, which JSON quoting makes valid YAML.
// An empty string, null, false, an empty list and an empty object are left out, as the Go side does with omitempty;
// a key the Go side always writes is read back as the same empty value.

const pad = (n: number) => ' '.repeat(n);

type Value = unknown;

const isEmpty = (v: Value): boolean =>
  v === undefined || v === null || v === '' || v === false || (Array.isArray(v) && v.length === 0) || (isObject(v) && Object.keys(v).length === 0);

const isObject = (v: Value): v is Record<string, Value> => typeof v === 'object' && v !== null && !Array.isArray(v);

function scalar(v: Value): string {
  return typeof v === 'string' ? JSON.stringify(v) : String(v);
}

function entries(o: Record<string, Value>, indent: number): string[] {
  const out: string[] = [];
  for (const [k, v] of Object.entries(o)) {
    if (isEmpty(v)) continue;
    if (isObject(v)) {
      const inner = entries(v, indent + 2);
      if (inner.length > 0) out.push(`${pad(indent)}${k}:`, ...inner);
    } else if (Array.isArray(v)) {
      const items = list(v, indent + 2);
      if (items.length > 0) out.push(`${pad(indent)}${k}:`, ...items);
    } else {
      out.push(`${pad(indent)}${k}: ${scalar(v)}`);
    }
  }
  return out;
}

function list(items: Value[], indent: number): string[] {
  const out: string[] = [];
  for (const item of items) {
    if (isObject(item)) {
      const inner = entries(item, indent + 2);
      if (inner.length > 0) out.push(`${pad(indent)}- ${inner[0].slice(indent + 2)}`, ...inner.slice(1));
    } else if (!isEmpty(item)) {
      out.push(`${pad(indent)}- ${scalar(item)}`);
    }
  }
  return out;
}

/** The plan as the YAML file `v2v move start` reads. */
export function planYaml(plan: Plan): string {
  return entries(plan, 0).join('\n') + '\n';
}
