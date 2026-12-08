// Copied from veeam-vpc-restore@14e0e58 web/src/pages/Restores.tsx; changed: moves of v2vd with a Source and a Mode column and the VM name from the plan; the status is worked out from the record; Export selected downloads the records of the chosen moves; laid out as an IBM Cloud console list page, with search, refresh, pagination and a menu on each row.
import {
  Button,
  DataTable,
  InlineLoading,
  OverflowMenu,
  OverflowMenuItem,
  Pagination,
  Select,
  SelectItem,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableHeader,
  TableRow,
  TableSelectAll,
  TableSelectRow,
  TableToolbar,
  TableToolbarContent,
  TableToolbarSearch,
  Tag,
} from '@carbon/react';
import { Add, Download, Renew } from '@carbon/icons-react';
import { useEffect, useState } from 'react';
import { api, type MoveRecord } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import LoadError from '../components/LoadError';
import StatusTag, { isActive, statusOf } from '../components/StatusTag';
import { formatDuration, formatShortTime, isSet, moveSourceLabel } from '../format';
import PageHeader from '../components/PageHeader';
import { followLink, Link, navigate } from '../router';
import { useExport } from './move/useExport';
import { useSources } from '../sources';
import { useDocumentTitle } from '../title';

const sourceHeader = { key: 'sourceName', header: 'Source name' };
const headers = [
  { key: 'vm', header: 'Machine' },
  { key: 'status', header: 'Status' },
  { key: 'source', header: 'Source' },
  { key: 'mode', header: 'Mode' },
  { key: 'server', header: 'New server' },
  { key: 'by', header: 'Started by' },
  { key: 'started', header: 'Started' },
  { key: 'duration', header: 'Duration' },
];

const pageSizes = [10, 20, 50, 100];

/** One line that ends in an ellipsis when the column is narrow; the whole value is the tooltip. */
const Truncated = ({ value }: { value: string }) => (
  <span className="v2v-truncate" title={value}>
    {value}
  </span>
);

const pollMs = 3000;
// after a failed read the list is read again after a wait that doubles each time, up to this
const maxBackoffMs = 30000;

export default function Moves() {
  useDocumentTitle('Moves');
  const [records, setRecords] = useState<MoveRecord[] | null>(null);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [reload, setReload] = useState(0);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(pageSizes[0]);
  const exporter = useExport();
  // the Source name column and filter show only when some kind has more than one source
  const { several, sources } = useSources();
  const [sourceFilter, setSourceFilter] = useState('');

  // The list is read again every few seconds while any move is running.
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let failures = 0;
    const load = async () => {
      try {
        const recs = await api.moves();
        if (!live) return;
        failures = 0;
        setRecords(recs);
        setLoadError(null);
        if (recs.some((r) => isActive(statusOf(r)))) timer = setTimeout(load, pollMs);
      } catch (e) {
        if (!live) return;
        failures++;
        setLoadError(e);
        timer = setTimeout(load, Math.min(pollMs * 2 ** (failures - 1), maxBackoffMs));
      }
    };
    void load();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [reload]);

  const sorted = [...(records ?? [])].filter((r) => !several || !sourceFilter || r.sourceName === sourceFilter).sort((a, b) => (b.started ?? '').localeCompare(a.started ?? ''));
  // the words the search box looks in, for each move
  const searchText = new Map(sorted.map((r) => [r.id, [r.id, r.plan.vm.name, r.plan.target.name, r.outcome.targetIp || r.plan.target.ip, r.plan.mode, r.plan.target.kind === 'bare-metal' ? 'bare metal' : '', moveSourceLabel(r.plan.source), several ? r.sourceName : '', r.startedBy, statusOf(r)].join(' ').toLowerCase()]));
  const names = new Map(sorted.map((r) => [r.id, r.plan.vm.name]));
  const rows = sorted.map((r) => ({
      id: r.id,
      vm: (
        <>
          <Link href={`/moves/${r.id}`}>{r.plan.vm.name}</Link>
          <span className="v2v-sub">Move {r.id}</span>
        </>
      ),
      server: (
        <>
          {r.plan.target.name}
          {r.plan.target.kind === 'bare-metal' && (
            <span className="v2v-sub">
              <Tag size="sm" type="gray">
                Bare metal
              </Tag>
            </span>
          )}
          {(r.outcome.targetIp || r.plan.target.ip) && <span className="v2v-sub">{r.outcome.targetIp || r.plan.target.ip}</span>}
        </>
      ),
      source: moveSourceLabel(r.plan.source),
      sourceName: r.sourceName || 'before several sources',
      mode: r.plan.mode,
      by: <Truncated value={r.startedBy ?? ''} />,
      status: (
        <>
          <StatusTag status={statusOf(r)} />
          {r.outcome.failedStep && statusOf(r) !== 'succeeded' && <span className="v2v-sub">at {r.outcome.failedStep}</span>}
        </>
      ),
      started: <span className="v2v-nowrap">{isSet(r.started) ? formatShortTime(r.started) : '–'}</span>,
      duration: <span className="v2v-nowrap">{isSet(r.started) ? formatDuration(r.started, r.ended) : '–'}</span>,
  }));

  return (
    <div className="v2v-list">
      <PageHeader title="Moves" />
      {loadError !== null && records === null && (
        <LoadError
          error={loadError}
          onRetry={() => {
            setLoadError(null);
            setReload((n) => n + 1);
          }}
        />
      )}
      {loadError !== null && records !== null && (
        <div className="v2v-banner">
          <ErrorNotice error={loadError} />
          <p>The table below is not current: the page could not read the list, and keeps trying.</p>
        </div>
      )}
      {exporter.error !== null && (
        <div className="v2v-banner">
          <ErrorNotice error={exporter.error} />
        </div>
      )}
      {records === null && loadError === null && <InlineLoading description="Loading moves" />}
      {records !== null && records.length === 0 && (
        <p>
          <strong>No moves yet</strong>. <Link href="/plan">Plan a move</Link>
        </p>
      )}
      {records !== null && records.length > 0 && (
        <DataTable
          rows={rows}
          headers={several ? [...headers.slice(0, 3), sourceHeader, ...headers.slice(3)] : headers}
          filterRows={({ rowIds, inputValue }) => {
            const q = inputValue.trim().toLowerCase();
            return q ? rowIds.filter((id) => searchText.get(id)?.includes(q)) : rowIds;
          }}
        >
          {({ rows: tableRows, headers: tableHeaders, selectedRows, getTableProps, getHeaderProps, getRowProps, getSelectionProps, getToolbarProps, onInputChange }) => {
            const last = Math.max(1, Math.ceil(tableRows.length / pageSize));
            const shownPage = Math.min(page, last);
            const pageRows = tableRows.slice((shownPage - 1) * pageSize, shownPage * pageSize);
            return (
              <TableContainer>
                <TableToolbar {...getToolbarProps()} aria-label="Moves">
                  <TableToolbarContent>
                    <TableToolbarSearch
                      persistent
                      labelText="Search moves"
                      placeholder="Search moves"
                      onChange={(e: any) => {
                        setPage(1);
                        onInputChange(e);
                      }}
                    />
                    {several && (
                      <Select
                        id="moves-source"
                        size="lg"
                        inline
                        labelText="Source"
                        value={sourceFilter}
                        onChange={(e) => {
                          setPage(1);
                          setSourceFilter(e.target.value);
                        }}
                      >
                        <SelectItem value="" text="All sources" />
                        {sources.map((x) => (
                          <SelectItem key={x.name} value={x.name} text={x.name} />
                        ))}
                      </Select>
                    )}
                    <Button kind="ghost" size="lg" hasIconOnly renderIcon={Renew} iconDescription="Refresh the list" tooltipPosition="bottom" onClick={() => setReload((n) => n + 1)} />
                    <Button
                      kind="ghost"
                      size="lg"
                      renderIcon={Download}
                      disabled={exporter.busy || selectedRows.length === 0}
                      onClick={() => void exporter.run(selectedRows.map((r) => r.id))}
                    >
                      {`Export selected (${selectedRows.length})`}
                    </Button>
                    <Button kind="primary" size="lg" href="/plan" renderIcon={Add} onClick={(e: React.MouseEvent<HTMLElement>) => followLink(e, '/plan')}>
                      Plan a move
                    </Button>
                  </TableToolbarContent>
                </TableToolbar>
                <div className="v2v-table-scroll">
                  <Table {...getTableProps()} size="lg" aria-label="All moves">
                    <TableHead>
                      <TableRow>
                        <TableSelectAll {...getSelectionProps()} />
                        {tableHeaders.map((h) => {
                          const { key, ...props } = getHeaderProps({ header: h });
                          return (
                            <TableHeader key={key} {...props}>
                              {h.header}
                            </TableHeader>
                          );
                        })}
                        <TableHeader aria-label="Row actions" />
                      </TableRow>
                    </TableHead>
                    <TableBody>
                      {pageRows.map((row) => {
                        const { key, ...props } = getRowProps({ row });
                        const name = names.get(row.id) ?? row.id;
                        return (
                          <TableRow key={key} {...props}>
                            <TableSelectRow {...getSelectionProps({ row })} />
                            {row.cells.map((c) => (
                              <TableCell key={c.id}>{c.value}</TableCell>
                            ))}
                            <TableCell className="cds--table-column-menu">
                              <OverflowMenu size="lg" flipped aria-label={`Actions for ${name}`} iconDescription={`Actions for ${name}`}>
                                <OverflowMenuItem itemText="Open" onClick={() => navigate(`/moves/${row.id}`)} />
                                <OverflowMenuItem itemText="Export" disabled={exporter.busy} onClick={() => void exporter.run([row.id])} />
                              </OverflowMenu>
                            </TableCell>
                          </TableRow>
                        );
                      })}
                    </TableBody>
                  </Table>
                </div>
                <Pagination
                  page={shownPage}
                  pageSize={pageSize}
                  pageSizes={pageSizes}
                  totalItems={tableRows.length}
                  itemsPerPageText="Items per page:"
                  onChange={({ page: p, pageSize: size }: { page: number; pageSize: number }) => {
                    setPage(p);
                    setPageSize(size);
                  }}
                />
              </TableContainer>
            );
          }}
        </DataTable>
      )}
    </div>
  );
}
