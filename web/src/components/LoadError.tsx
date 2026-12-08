// Copied from veeam-vpc-restore@14e0e58 web/src/components/LoadError.tsx; changed: none.
import { Button } from '@carbon/react';
import ErrorNotice from './ErrorNotice';

/** A failed read: what went wrong in the API's words, and a button that reads it again. */
export default function LoadError({ error, onRetry, label = 'Retry' }: { error: unknown; onRetry: () => void; label?: string }) {
  return (
    <>
      <ErrorNotice error={error} />
      <p>
        <Button kind="tertiary" size="md" onClick={onRetry}>
          {label}
        </Button>
      </p>
    </>
  );
}
