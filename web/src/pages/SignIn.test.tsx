// Copied from veeam-vpc-restore@14e0e58 web/src/pages/SignIn.test.tsx; changed: the page and its wording are v2vd's; the expired notice says moves carry on.
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, test, vi } from 'vitest';
import { installFakeApi } from '../test/fakeApi';
import SignIn from './SignIn';

const KEY = 'sekret-api-key-DO-NOT-LEAK';
afterEach(() => vi.unstubAllGlobals());

function type(key: string) {
  fireEvent.change(screen.getByLabelText('IBM Cloud API key'), { target: { value: key } });
}

describe('sign-in page', () => {
  test('asks for the API key in a password field and will not submit it empty', () => {
    installFakeApi({});
    render(<SignIn onSignedIn={() => {}} />);
    const field = screen.getByLabelText('IBM Cloud API key') as HTMLInputElement;
    expect(field.type).toBe('password');
    expect(field.autocomplete).toBe('off');
    expect((screen.getByRole('button', { name: 'Sign in' }) as HTMLButtonElement).disabled).toBe(true);
    type(KEY);
    expect((screen.getByRole('button', { name: 'Sign in' }) as HTMLButtonElement).disabled).toBe(false);
  });

  test('sends the key once to POST /session, then forgets it', async () => {
    const fake = installFakeApi({ 'POST /session': { json: { user: 'IBMid-1', email: 'neil@example.com', csrf: 'c1' } } });
    const onSignedIn = vi.fn();
    render(<SignIn onSignedIn={onSignedIn} />);
    type(KEY);
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledWith({ user: 'IBMid-1', email: 'neil@example.com', csrf: 'c1' }));
    expect(fake.called('POST', '/session')).toHaveLength(1);
    expect(fake.calls[0].body).toEqual({ apiKey: KEY });
    expect((screen.getByLabelText('IBM Cloud API key') as HTMLInputElement).value).toBe('');
    const everywhere = JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage }) + document.body.innerHTML + document.cookie;
    expect(everywhere).not.toContain(KEY);
  });

  test('shows a refused key in plain words with the next step, and clears the field', async () => {
    installFakeApi({
      'POST /session': { status: 401, json: { error: 'IBM Cloud did not accept that API key', next: 'check that you pasted your own API key whole' } },
    });
    const onSignedIn = vi.fn();
    render(<SignIn onSignedIn={onSignedIn} />);
    type(KEY);
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    await screen.findByText('IBM Cloud did not accept that API key');
    expect(screen.getByText(/check that you pasted your own API key whole/)).toBeTruthy();
    expect(onSignedIn).not.toHaveBeenCalled();
    expect((screen.getByLabelText('IBM Cloud API key') as HTMLInputElement).value).toBe('');
    expect(document.body.innerHTML).not.toContain(KEY);
  });

  test('tells a person outside the access group so', async () => {
    installFakeApi({
      'POST /session': { status: 403, json: { error: 'you are not in the IBM Cloud access group ag-1', next: 'ask an account administrator to add you' } },
    });
    render(<SignIn onSignedIn={() => {}} />);
    type(KEY);
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    await screen.findByText(/not in the IBM Cloud access group ag-1/);
  });

  test('can be submitted with the Enter key', async () => {
    const fake = installFakeApi({ 'POST /session': { json: { user: 'u' } } });
    render(<SignIn onSignedIn={() => {}} />);
    type(KEY);
    fireEvent.submit(screen.getByLabelText('IBM Cloud API key').closest('form')!);
    await waitFor(() => expect(fake.called('POST', '/session')).toHaveLength(1));
  });
});

describe('sign-in page title', () => {
  test('has its own title', () => {
    installFakeApi({});
    render(<SignIn onSignedIn={() => {}} />);
    expect(document.title).toBe('Sign in – vSphere to VPC');
  });
});

describe('sign-in page when the sign-in has expired', () => {
  test('says that moves that are running carry on', () => {
    installFakeApi({});
    render(<SignIn expired onSignedIn={() => {}} />);
    expect(screen.getByText(/Moves that are running carry on/)).toBeTruthy();
  });
});
