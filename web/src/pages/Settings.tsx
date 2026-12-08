// Copied from veeam-vpc-restore@14e0e58 web/src/pages/Settings.tsx; changed: the fields of v2vd's settings, and "Not set".
import { InlineLoading, Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type Settings as SettingsData } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import PageHeader from '../components/PageHeader';
import { useDocumentTitle } from '../title';

export default function Settings() {
  const [s, setS] = useState<SettingsData | null>(null);
  const [error, setError] = useState<unknown>(null);
  useDocumentTitle('Settings');

  useEffect(() => {
    let live = true;
    api.settings().then((v) => live && setS(v), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, []);

  const text = (v: string) => v || 'Not set';
  const rows: [string, string][] = s
    ? [
        ['vCenter', text(s.vcenter)],
        ['VBR server', text(s.vbr)],
        ['Hyper-V host', text(s.hyperv)],
        ['OpenShift cluster', text(s.ocpv)],
        ['Default region', text(s.defaultRegion)],
        ['Default worker profile', text(s.defaultWorkerProfile)],
        ['Default worker boot disk', `${s.defaultWorkerBootGB} GB`],
        ['Cold and warm moves at once', String(s.maxMoves)],
        ['Veeam moves at once per VBR server', String(s.maxVeeamMoves)],
        ['Access group', text(s.accessGroup)],
        ['Private endpoints', s.privateEndpoints ? 'Yes' : 'No'],
        ['Default tags', (s.defaultTags ?? []).join(', ') || 'None'],
        ['Version', text(s.version)],
      ]
    : [];

  return (
    <>
      <PageHeader title="Settings" />
      <p className="v2v-page-lede">
        These are the settings v2vd was started with. This page is read-only and shows no login details. To change a setting, change it where v2vd is started and start it again.
      </p>
      {error !== null && <ErrorNotice error={error} />}
      {s === null && error === null && <InlineLoading description="Loading settings" />}
      {s && (
        <section aria-label="v2vd's settings" className="cds--tile v2v-tile">
          <h2>v2vd&apos;s settings</h2>
          <Table aria-label="Settings">
            <TableHead>
              <TableRow>
                <TableHeader>Setting</TableHeader>
                <TableHeader>Value</TableHeader>
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.map(([k, v]) => (
                <TableRow key={k}>
                  <TableCell>{k}</TableCell>
                  <TableCell>{v}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </section>
      )}
    </>
  );
}
