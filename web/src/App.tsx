// Copied from veeam-vpc-restore@14e0e58 web/src/App.tsx; changed: the header and routes of v2vd (moves, help); no guide link, which v2vd does not serve; the help page shows without a sign-in; the pages are listed in a side navigation, as in the IBM Cloud console.
import {
  Content,
  Header,
  HeaderGlobalAction,
  HeaderGlobalBar,
  HeaderMenuButton,
  HeaderName,
  Loading,
  SideNav,
  SideNavItems,
  SideNavLink,
  SkipToContent,
} from '@carbon/react';
import { Add, Api, DataBase, DocumentMultiple_01, Folders, Logout, Migrate, Network_3, Settings as SettingsIcon, UserAvatar } from '@carbon/icons-react';
import type { CarbonIconType } from '@carbon/icons-react';
import { useEffect, useState, type ReactNode } from 'react';
import { api, ApiError, onSignedOut, type Session } from './api';
import ErrorNotice from './components/ErrorNotice';
import SignIn from './pages/SignIn';
import Help from './pages/Help';
import Moves from './pages/Moves';
import BatchDetail from './pages/BatchDetail';
import BatchNew from './pages/BatchNew';
import Batches from './pages/Batches';
import MappingForm from './pages/MappingForm';
import Mappings from './pages/Mappings';
import Settings from './pages/Settings';
import Sources from './pages/Sources';
import MoveDetail from './pages/MoveDetail';
import Plans from './pages/Plans';
import PlanMove from './pages/PlanMove';
import { followLink, Link, navigate, usePath } from './router';
import { useDocumentTitle } from './title';
import { resetWizard } from './wizard';

/** The side navigation's links. Each page a later task adds puts one line here. */
const nav: { href: string; label: string; icon: CarbonIconType }[] = [
  { href: '/moves', label: 'Moves', icon: Migrate },
  { href: '/plan', label: 'Plan a move', icon: Add },
  { href: '/batches', label: 'Batches', icon: Folders },
  { href: '/plans', label: 'Saved plans', icon: DocumentMultiple_01 },
  { href: '/mappings', label: 'Mappings', icon: Network_3 },
  { href: '/sources', label: 'Sources', icon: DataBase },
  { href: '/settings', label: 'Settings', icon: SettingsIcon },
];

/** The interactive API reference v2vd serves from its own program, so the link works with no internet; its calls use the session cookie. The raw description stays at /api/v1/openapi.yaml. */
const apiReferenceHref = '/api/docs';

const productName = 'vSphere to VPC';

/** The console's header bar: the menu button on narrow screens, then the product name. */
function Brand({ onClick }: { onClick?: (e: React.MouseEvent<HTMLElement>) => void }) {
  return (
    <HeaderName href="/moves" prefix="IBM Cloud" onClick={onClick}>
      <span className="v2v-product">{productName}</span>
    </HeaderName>
  );
}

/** The page for each path. Each page a later task adds puts one line here, and a page that must show before sign-in is in `publicRoutes` too. */
const routes: { pattern: RegExp; render: (m: RegExpExecArray) => ReactNode }[] = [
  { pattern: /^\/moves$/, render: () => <Moves /> },
  { pattern: /^\/moves\/([^/]+)$/, render: (m) => <MoveDetail key={m[1]} id={decodeURIComponent(m[1])} /> },
  { pattern: /^\/batches$/, render: () => <Batches /> },
  { pattern: /^\/batches\/new$/, render: () => <BatchNew /> },
  { pattern: /^\/batches\/([^/]+)$/, render: (m) => <BatchDetail key={m[1]} id={decodeURIComponent(m[1])} /> },
  { pattern: /^\/mappings$/, render: () => <Mappings /> },
  { pattern: /^\/mappings\/new$/, render: () => <MappingForm /> },
  { pattern: /^\/mappings\/([^/]+)$/, render: (m) => <MappingForm key={m[1]} name={decodeURIComponent(m[1])} /> },
  { pattern: /^\/plans$/, render: () => <Plans /> },
  { pattern: /^\/help\/([^/]+)$/, render: (m) => <Help key={m[1]} code={decodeURIComponent(m[1])} /> },
  { pattern: /^\/sources$/, render: () => <Sources /> },
  { pattern: /^\/settings$/, render: () => <Settings /> },
  { pattern: /^\/plan$/, render: () => <PlanMove /> },
];

/** Pages that need no sign-in. A help link opens in a new tab, so it works when the tab's sign-in is gone, and from the sign-in page's own error. */
const publicRoutes = [/^\/help\/[^/]+$/];

function Page({ path }: { path: string }) {
  useEffect(() => {
    if (path === '/') navigate('/moves');
  }, [path]);
  if (path === '/') return null;
  for (const r of routes) {
    const m = r.pattern.exec(path);
    if (m) return <>{r.render(m)}</>;
  }
  return <NotFound path={path} />;
}

function NotFound({ path }: { path: string }) {
  useDocumentTitle('Page not found');
  return (
    <>
      <h1>There is no page at {path}</h1>
      <p>
        <Link href="/moves">Go to the Moves page</Link>
      </p>
    </>
  );
}

function Shell({ session, onSignedOut: signOut }: { session: Session; onSignedOut: () => void }) {
  const path = usePath();
  const [version, setVersion] = useState('');
  const [navOpen, setNavOpen] = useState(false);
  useEffect(() => {
    api.health().then((h) => setVersion(h.version), () => undefined);
  }, []);
  const go = (e: React.MouseEvent<HTMLElement>, href: string) => {
    setNavOpen(false);
    followLink(e, href);
  };
  return (
    <>
      <Header aria-label={productName} className="v2v-header">
        <SkipToContent href="#main-content" />
        <HeaderMenuButton aria-label={navOpen ? 'Close the menu' : 'Open the menu'} isActive={navOpen} aria-expanded={navOpen} onClick={() => setNavOpen((o) => !o)} />
        <Brand onClick={(e) => go(e, '/moves')} />
        <HeaderGlobalBar>
          {version && <span className="v2v-version">{version}</span>}
          <span className="v2v-account">
            <UserAvatar size={20} aria-hidden="true" />
            <span className="v2v-user">{session.email ?? session.user}</span>
          </span>
          <HeaderGlobalAction aria-label="Sign out" tooltipAlignment="end" onClick={async () => {
            try {
              await api.signOut();
            } finally {
              resetWizard();
              signOut();
            }
          }}>
            <Logout size={20} />
          </HeaderGlobalAction>
        </HeaderGlobalBar>
        <SideNav aria-label="Pages" expanded={navOpen} onOverlayClick={() => setNavOpen(false)} className="v2v-sidenav">
          <p className="v2v-sidenav-title">{productName}</p>
          <SideNavItems>
            {nav.map((n) => (
              <SideNavLink
                key={n.href}
                href={n.href}
                renderIcon={n.icon}
                isActive={path === n.href || path.startsWith(n.href + '/')}
                aria-current={path === n.href || path.startsWith(n.href + '/') ? 'page' : undefined}
                onClick={(e: React.MouseEvent<HTMLElement>) => go(e, n.href)}
              >
                {n.label}
              </SideNavLink>
            ))}
            <SideNavLink href={apiReferenceHref} renderIcon={Api} target="_blank" rel="noopener noreferrer">
              API reference
            </SideNavLink>
          </SideNavItems>
        </SideNav>
      </Header>
      <Content id="main-content" className="v2v-content v2v-content--with-nav">
        <Page path={path} />
      </Content>
    </>
  );
}

/** The header and page of a person who is not signed in, for the pages that need no sign-in. */
function PublicShell({ path }: { path: string }) {
  return (
    <>
      <Header aria-label={productName} className="v2v-header">
        <Brand />
      </Header>
      <Content className="v2v-content">
        <Page path={path} />
      </Content>
    </>
  );
}

export default function App() {
  const path = usePath();
  const [session, setSession] = useState<Session | null>(null);
  const [checked, setChecked] = useState(false);
  const [problem, setProblem] = useState<unknown>(null);

  const [expired, setExpired] = useState(false);

  useEffect(
    () =>
      onSignedOut(() => {
        setSession(null);
        setExpired(true);
      }),
    [],
  );
  useEffect(() => {
    let live = true;
    api
      .whoAmI()
      .then((s) => live && setSession(s))
      .catch((e) => {
        if (live && !(e instanceof ApiError && e.status === 401)) setProblem(e);
      })
      .finally(() => live && setChecked(true));
    return () => {
      live = false;
    };
  }, []);

  if (!checked) return <Loading description="Checking your sign-in" withOverlay={false} />;
  if (problem) return <ErrorNotice error={problem} />;
  if (!session && publicRoutes.some((r) => r.test(path))) return <PublicShell path={path} />;
  if (!session) return <SignIn expired={expired} onSignedIn={(s) => {
    setExpired(false);
    setSession(s);
  }} />;
  return <Shell session={session} onSignedOut={() => setSession(null)} />;
}
