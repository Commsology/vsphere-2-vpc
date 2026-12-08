// Copied from veeam-vpc-restore@14e0e58 web/src/components/HelpLink.tsx; changed: the link goes to the page's own help page, /help/<code>, because v2vd serves no guide.
import { Link } from '@carbon/react';

const errorsReference = '/docs/reference/errors/#';

/** The page's own address for a help path from the API: `/docs/reference/errors/#<code>` becomes `/help/<code>`. Any other path is kept. */
export function helpRoute(link: string): string {
  return link.startsWith(errorsReference) ? '/help/' + link.slice(errorsReference.length) : link;
}

/** A link to the entry that explains a message. It opens in a new tab so the page keeps its place, such as a move's live stream. */
export default function HelpLink({ href, label = 'How to fix this' }: { href?: string; label?: string }) {
  if (!href) return null;
  return (
    <Link href={helpRoute(href)} target="_blank" rel="noopener noreferrer" inline>
      {label}
    </Link>
  );
}
