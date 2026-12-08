import { Loading, Tag } from '@carbon/react';
import { useEffect, useState } from 'react';
import { api, type HelpEntry } from '../api';
import LoadError from '../components/LoadError';
import { useDocumentTitle } from '../title';

/** The text of an entry is a format for Go's Sprintf; each value it takes is shown as an ellipsis. */
export function plainTemplate(template: string): string {
  return template.replace(/%(%|[a-z])/g, (_, c: string) => (c === '%' ? '%' : '…'));
}

const kinds: Record<string, 'red' | 'magenta' | 'blue'> = { error: 'red', refusal: 'red', warning: 'magenta', note: 'blue' };

/** The help entry of one code. It needs no sign-in, so a link from the sign-in page's own error works. */
export default function Help({ code }: { code: string }) {
  const [entry, setEntry] = useState<HelpEntry | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  useDocumentTitle(`Help: ${code}`);

  useEffect(() => {
    let live = true;
    setEntry(null);
    setError(null);
    api.help(code).then(
      (e) => live && setEntry(e),
      (e) => live && setError(e),
    );
    return () => {
      live = false;
    };
  }, [code, attempt]);

  if (error !== null) return <LoadError error={error} onRetry={() => setAttempt(attempt + 1)} />;
  if (!entry) return <Loading description="Loading the help entry" withOverlay={false} small />;
  return (
    <>
      <h1>{entry.code}</h1>
      <p>
        <Tag type={kinds[entry.kind] ?? 'gray'}>{entry.kind}</Tag>
      </p>
      <p>{plainTemplate(entry.template)}</p>
    </>
  );
}
