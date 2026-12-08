// Copied from veeam-vpc-restore@14e0e58 web/src/components/ErrorNotice.tsx; changed: none.
import { ApiError } from '../api';
import HelpNotice from './HelpNotice';

/** Shows what went wrong in the API's own plain words, and what to do next. */
export default function ErrorNotice({ error }: { error: unknown }) {
  const title = error instanceof ApiError ? error.message : 'Something went wrong in the page.';
  const next = error instanceof ApiError ? error.next : error instanceof Error ? error.message : String(error);
  return <HelpNotice kind="error" title={title} subtitle={`What to do next: ${next}`} help={error instanceof ApiError ? error.help : undefined} />;
}
