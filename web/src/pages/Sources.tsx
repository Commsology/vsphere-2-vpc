import { InlineLoading, Table, TableBody, TableCell, TableHead, TableHeader, TableRow, Tag } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type SourceInfo } from '../api';
import LoadError from '../components/LoadError';
import PageHeader from '../components/PageHeader';
import { kindLabels } from '../sources';
import { useDocumentTitle } from '../title';

function Reach({ s }: { s: SourceInfo }) {
  if (s.reachable === undefined) return <Tag type="gray">Not checked</Tag>;
  if (s.reachable) return <Tag type="green">Reachable</Tag>;
  return (
    <>
      <Tag type="red">Not reachable</Tag>
      {s.problem && <span className="v2v-sub">{s.problem}</span>}
    </>
  );
}

/** Where v2vd reads VMs from, with the last check that each answers. */
export default function Sources() {
  useDocumentTitle('Sources');
  const [list, setList] = useState<SourceInfo[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let live = true;
    setError(null);
    api.sources().then((s) => live && setList(s), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [attempt]);

  return (
    <>
      <PageHeader title="Sources" />
      <p className="v2v-page-lede">
        The vCenters, Veeam servers, Hyper-V hosts and OpenShift clusters v2vd reads from. Reachable is the last check of the name and the port; it does not sign in. The default of a
        kind is the one a plan or batch uses when it names none.
      </p>
      {error !== null && <LoadError error={error} onRetry={() => setAttempt((a) => a + 1)} />}
      {list === null && error === null && <InlineLoading description="Loading sources" />}
      {list && (
        <Table aria-label="Sources">
          <TableHead>
            <TableRow>
              {['Name', 'Kind', 'Address', 'Certificate', 'Reachable', 'Default', 'State'].map((h) => (
                <TableHeader key={h}>{h}</TableHeader>
              ))}
            </TableRow>
          </TableHead>
          <TableBody>
            {list.map((s) => (
              <TableRow key={s.name}>
                <TableCell>{s.name}</TableCell>
                <TableCell>{kindLabels[s.kind] ?? s.kind}</TableCell>
                <TableCell>{s.address}</TableCell>
                <TableCell>{s.certificate}</TableCell>
                <TableCell>
                  <Reach s={s} />
                </TableCell>
                <TableCell>{s.default ? 'Yes' : 'No'}</TableCell>
                <TableCell>{s.state}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </>
  );
}
