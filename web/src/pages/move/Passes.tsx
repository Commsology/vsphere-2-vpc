import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@carbon/react';
import type { MoveView } from '../../api';
import { formatDuration, formatTime, gib } from '../../format';

/** A length of time v2vd gives in nanoseconds, as "1 min 35 s". */
function nanos(ns: number): string {
  const from = new Date(0).toISOString();
  return formatDuration(from, new Date(Math.round(ns / 1e6)).toISOString());
}

const rate = (bytesPerSecond: number | undefined) => (bytesPerSecond ? `${(bytesPerSecond / 2 ** 20).toFixed(1)} MiB/s` : '');

/** The copy passes of a warm move and how long its stop is predicted to be, or was. */
export default function Passes({ view, now }: { view: MoveView; now: Date }) {
  const { record, predicted, measured } = view;
  if (record.plan.mode !== 'warm') return null;
  const passes = record.passes ?? [];
  return (
    <section aria-label="Passes" className="cds--tile v2v-tile">
      <h2>Passes</h2>
      {predicted.known && <p>Predicted stop: {nanos(predicted.total)}</p>}
      {measured !== undefined && measured > 0 && <p>Measured stop: {nanos(measured)}</p>}
      <Table aria-label="Passes">
        <TableHead>
          <TableRow>
            <TableHeader>Pass</TableHeader>
            <TableHeader>Disk</TableHeader>
            <TableHeader>Start</TableHeader>
            <TableHeader>End</TableHeader>
            <TableHeader>Bytes</TableHeader>
            <TableHeader>Rate</TableHeader>
          </TableRow>
        </TableHead>
        <TableBody>
          {passes.map((p) => (
            <TableRow key={`${p.pass ?? 0}-${p.disk}-${p.start}`}>
              <TableCell>{p.pass || ''}</TableCell>
              <TableCell>{p.disk}</TableCell>
              <TableCell>{formatTime(p.start)}</TableCell>
              <TableCell>{formatTime(p.end)}</TableCell>
              <TableCell>{gib(p.bytes)}</TableCell>
              <TableCell>{rate(p.rate) || (p.end ? '' : formatDuration(p.start, undefined, now))}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </section>
  );
}
