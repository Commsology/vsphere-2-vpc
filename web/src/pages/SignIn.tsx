// Copied from veeam-vpc-restore@14e0e58 web/src/pages/SignIn.tsx; changed: the page names v2vd, not the helper, and says moves, not restores, carry on.
import { Button, Form, InlineNotification, PasswordInput, Stack } from '@carbon/react';
import { useState, type FormEvent } from 'react';
import { api, type Session } from '../api';
import ErrorNotice from '../components/ErrorNotice';
import { useDocumentTitle } from '../title';

export default function SignIn({ onSignedIn, expired = false }: { onSignedIn: (s: Session) => void; expired?: boolean }) {
  const [key, setKey] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  useDocumentTitle('Sign in');

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!key.trim() || busy) return;
    const sent = key;
    setBusy(true);
    setError(null);
    setKey(''); // the key leaves the page's memory as soon as it is sent
    try {
      onSignedIn(await api.signIn(sent));
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="v2v-signin">
      <Form onSubmit={submit} aria-label="Sign in">
        <Stack gap={6}>
          <h1>vSphere to VPC</h1>
          <p>
            Sign in with your own IBM Cloud API key. v2vd uses it once to check who you are and does not keep it. You must be a member of
            v2vd&apos;s access group.
          </p>
          {expired && (
            <InlineNotification
              kind="warning"
              lowContrast
              hideCloseButton
              title="Your sign-in has expired; sign in again. Moves that are running carry on."
            />
          )}
          {error !== null && <ErrorNotice error={error} />}
          <PasswordInput
            id="api-key"
            labelText="IBM Cloud API key"
            autoComplete="off"
            value={key}
            onChange={(e) => setKey(e.target.value)}
          />
          <Button type="submit" disabled={!key.trim() || busy}>
            Sign in
          </Button>
        </Stack>
      </Form>
    </main>
  );
}
