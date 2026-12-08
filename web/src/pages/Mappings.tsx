import { Button, Loading, Modal, Table, TableBody, TableCell, TableContainer, TableHead, TableHeader, TableRow, TableToolbar, TableToolbarContent } from '@carbon/react';
import { Add, TrashCan } from '@carbon/icons-react';
import { useEffect, useState } from 'react';
import { api, type Mapping } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import LoadError from '../components/LoadError';
import PageHeader from '../components/PageHeader';
import { followLink, Link } from '../router';
import { useDocumentTitle } from '../title';

/** The saved mappings: each says which VPC subnet a vCenter network lands in, which volume profile a datastore gets, and the resource group and tags. */
export default function Mappings() {
  useDocumentTitle('Mappings');
  const [mappings, setMappings] = useState<Mapping[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [asking, setAsking] = useState<string | null>(null);
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let live = true;
    setMappings(null);
    setError(null);
    api.mappings().then((m) => live && setMappings(m), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [attempt]);

  async function remove(name: string) {
    setBusy(true);
    setDeleteError(null);
    try {
      await api.deleteMapping(name);
      setAsking(null);
      setAttempt((a) => a + 1);
    } catch (e) {
      setAsking(null);
      setDeleteError(e);
    } finally {
      setBusy(false);
    }
  }

  if (error !== null || !mappings) {
    return (
      <div className="v2v-list">
        <PageHeader title="Mappings" />
        {error !== null ? <LoadError error={error} onRetry={() => setAttempt(attempt + 1)} /> : <Loading description="Loading the mappings" withOverlay={false} small />}
      </div>
    );
  }
  return (
    <div className="v2v-list">
      <PageHeader title="Mappings" />
      {deleteError !== null && <ErrorNotice error={deleteError} />}
      {mappings.length === 0 ? (
        <p>
          <strong>No mappings yet</strong>. <Link href="/mappings/new">Create a mapping</Link> to say where the networks and datastores of your VMs land in VPC.
        </p>
      ) : (
        <TableContainer description="A plan or a batch can name a mapping, and what it does not set itself comes from the mapping.">
          <TableToolbar aria-label="Mappings">
            <TableToolbarContent>
              <Button kind="primary" size="lg" href="/mappings/new" renderIcon={Add} onClick={(e: React.MouseEvent<HTMLElement>) => followLink(e, '/mappings/new')}>
                Create a mapping
              </Button>
            </TableToolbarContent>
          </TableToolbar>
          <div className="v2v-table-scroll">
            <Table aria-label="Mappings" size="lg">
              <TableHead>
                <TableRow>
                  {['Name', 'Networks', 'Datastores', 'Resource group', 'Tags', 'Security groups', 'SSH key', 'Actions'].map((h) => (
                    <TableHeader key={h}>{h === 'Actions' ? <span className="cds--visually-hidden">Actions</span> : h}</TableHeader>
                  ))}
                </TableRow>
              </TableHead>
              <TableBody>
                {mappings.map((m) => (
                  <TableRow key={m.name}>
                    <TableCell>
                      <Link href={`/mappings/${encodeURIComponent(m.name)}`}>{m.name}</Link>
                    </TableCell>
                    <TableCell>{Object.keys(m.networks ?? {}).length}</TableCell>
                    <TableCell>{Object.keys(m.datastores ?? {}).length}</TableCell>
                    <TableCell>{m.resourceGroup}</TableCell>
                    <TableCell>{(m.tags ?? []).join(', ')}</TableCell>
                    <TableCell>{(m.securityGroups ?? []).join(', ')}</TableCell>
                    <TableCell>{m.sshKey}</TableCell>
                    <TableCell className="v2v-nowrap">
                      <Button kind="ghost" size="sm" renderIcon={TrashCan} disabled={busy} onClick={() => setAsking(m.name)}>
                        Delete <span className="cds--visually-hidden">{m.name}</span>
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        </TableContainer>
      )}
      {asking !== null && (
        <Modal open danger modalHeading={`Delete the mapping ${asking}?`} primaryButtonText="Delete the mapping" secondaryButtonText="Keep it" onRequestClose={() => setAsking(null)} onRequestSubmit={() => void remove(asking)}>
          Plans and batches that name {asking} are refused from now on. Moves already started are not changed.
        </Modal>
      )}
    </div>
  );
}
