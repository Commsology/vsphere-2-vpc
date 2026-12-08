// Copied from veeam-vpc-restore@14e0e58 web/src/router.tsx; changed: the class and event prefix is v2v-.
import { useEffect, useState, type MouseEvent, type ReactNode } from 'react';

// The pages need only a path and the Back button, so this small router stands in for a library.

const changed = 'v2v-navigate';

export function navigate(path: string) {
  if (path === window.location.pathname) return;
  window.history.pushState(null, '', path);
  window.dispatchEvent(new Event(changed));
}

export function usePath(): string {
  const [path, setPath] = useState(window.location.pathname);
  useEffect(() => {
    const update = () => setPath(window.location.pathname);
    window.addEventListener('popstate', update);
    window.addEventListener(changed, update);
    update(); // a child's effect may have navigated before this listener existed
    return () => {
      window.removeEventListener('popstate', update);
      window.removeEventListener(changed, update);
    };
  }, []);
  return path;
}

/** Follows a link inside the page without a reload, unless the user means a new tab. */
export function followLink(e: MouseEvent<HTMLElement>, href: string) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  navigate(href);
}

export function Link({ href, children, className }: { href: string; children: ReactNode; className?: string }) {
  return (
    <a href={href} className={className} onClick={(e) => followLink(e, href)}>
      {children}
    </a>
  );
}
