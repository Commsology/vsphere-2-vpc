// Copied from veeam-vpc-restore@14e0e58 web/src/title.ts; changed: the site name is vSphere to VPC.
import { useEffect } from 'react';

const site = 'vSphere to VPC';

/** Gives the page its own title, so the tab, the history and a screen reader's page announcement say where the person is. */
export function useDocumentTitle(title: string) {
  useEffect(() => {
    document.title = `${title} – ${site}`;
  }, [title]);
}
