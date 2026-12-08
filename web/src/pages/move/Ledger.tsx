import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow, Tag } from '@carbon/react';
import type { LedgerEntry } from '../../api';
import { isLostPublish, isStuckPublish } from './rules';

/** Ledger entries a finished move left in VPC: not deleted, not kept (the finished server, or kept for release), and not a VBR publish. */
export const isLeftover = (e: LedgerEntry) => e.state !== 'deleted' && e.state !== 'kept' && e.type !== 'vbr-publish';
export const describeEntries = (es: LedgerEntry[]) => es.map((e) => `${e.type} ${e.name}${e.id ? ` (${e.id})` : ''}`).join(', ');

function stateCell(e: LedgerEntry, active: boolean, keptBills: boolean) {
  if (isLostPublish(e) && !active) return <Tag type="red">{e.state}: withdraw in VBR</Tag>;
  if (isStuckPublish(e) && (!active || e.state === 'tidy-failed')) return <Tag type="red">{e.state}: unpublish in VBR</Tag>;
  if (active ? e.state === 'tidy-failed' : isLeftover(e)) return <Tag type="red">{e.state}: delete by hand</Tag>;
  if (e.state === 'kept' && keptBills && !active) return <Tag type="magenta">kept: still billing</Tag>;
  return e.state;
}

/** keptBills says the kept entries were left behind for diagnosis, so they still bill until Release deletes them. */
export default function Ledger({ entries, active, keptBills = false }: { entries: LedgerEntry[]; active: boolean; keptBills?: boolean }) {
  return (
    <section aria-label="Resources created" className="cds--tile v2v-tile">
      <h2>Resources created</h2>
      <Table aria-label="Resource ledger">
        <TableHead>
          <TableRow>
            <TableHeader>Type</TableHeader>
            <TableHeader>Name</TableHeader>
            <TableHeader>Id</TableHeader>
            <TableHeader>State</TableHeader>
            <TableHeader>Note</TableHeader>
          </TableRow>
        </TableHead>
        <TableBody>
          {entries.map((e) => (
            <TableRow key={`${e.type}-${e.name}-${e.id ?? ''}`}>
              <TableCell>{e.type}</TableCell>
              <TableCell>{e.name}</TableCell>
              <TableCell>{e.id}</TableCell>
              <TableCell>{stateCell(e, active, keptBills)}</TableCell>
              <TableCell>{e.note}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </section>
  );
}
