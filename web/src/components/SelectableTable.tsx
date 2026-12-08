// Copied from veeam-vpc-restore@14e0e58 web/src/components/SelectableTable.tsx; changed: none.
import {
  DataTable,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableHeader,
  TableRow,
  TableSelectRow,
  TableToolbar,
  TableToolbarContent,
  TableToolbarSearch,
} from '@carbon/react';
import { useState, type ReactNode } from 'react';

export interface Col {
  key: string;
  header: string;
}

export interface Row {
  id: string;
  /** Text the search box looks in. */
  searchText?: string;
  [column: string]: ReactNode;
}

interface Props {
  title: string;
  description?: string;
  headers: Col[];
  rows: Row[];
  selectedId?: string;
  onSelect: (id: string) => void;
  /** The accessible name of a row's radio button. */
  radioLabel: (row: Row) => string;
  searchLabel?: string;
}

/** A Carbon table where one row can be chosen with a radio button, with an optional search box. */
export default function SelectableTable({ title, description, headers, rows, selectedId, onSelect, radioLabel, searchLabel }: Props) {
  const [query, setQuery] = useState('');
  const q = query.trim().toLowerCase();
  const shown = q ? rows.filter((r) => (r.searchText ?? '').toLowerCase().includes(q)) : rows;
  const data = shown.map(({ id, ...cells }) => ({ id, ...Object.fromEntries(Object.entries(cells).filter(([k]) => k !== 'searchText')) }));
  return (
    <DataTable rows={data} headers={headers}>
      {({ rows: tableRows, headers: tableHeaders, getTableProps, getHeaderProps, getRowProps }) => (
        <TableContainer title={title} description={description}>
          {searchLabel && (
            <TableToolbar>
              <TableToolbarContent>
                <TableToolbarSearch persistent labelText={searchLabel} placeholder={searchLabel} onChange={(e: any) => setQuery(e.target.value ?? '')} />
              </TableToolbarContent>
            </TableToolbar>
          )}
          <Table {...getTableProps()}>
            <TableHead>
              <TableRow>
                <TableHeader aria-label="Choose" />
                {tableHeaders.map((h) => {
                  const { key, ...props } = getHeaderProps({ header: h });
                  return (
                    <TableHeader key={key} {...props}>
                      {h.header}
                    </TableHeader>
                  );
                })}
              </TableRow>
            </TableHead>
            <TableBody>
              {tableRows.map((row) => {
                const { key, ...props } = getRowProps({ row });
                const source = rows.find((r) => r.id === row.id)!;
                return (
                  <TableRow key={key} {...props} isSelected={row.id === selectedId} onClick={() => onSelect(row.id)}>
                    <TableSelectRow
                      radio
                      id={`select-${title}-${row.id}`}
                      name={`select-${title}`}
                      aria-label={radioLabel(source)}
                      checked={row.id === selectedId}
                      onSelect={() => onSelect(row.id)}
                    />
                    {row.cells.map((cell) => (
                      <TableCell key={cell.id}>{cell.value}</TableCell>
                    ))}
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </TableContainer>
      )}
    </DataTable>
  );
}
