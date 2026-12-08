import { Breadcrumb, BreadcrumbItem } from '@carbon/react';
import type { ReactNode } from 'react';
import { followLink } from '../router';

interface Props {
  title: ReactNode;
  /** The pages above this one, each a link, as the console shows them over the title. */
  crumbs?: { href: string; label: string }[];
  /** What the console puts after the title on the same line, such as the status. */
  beside?: ReactNode;
  /** What the console puts at the right of the title line, such as the Actions menu. */
  end?: ReactNode;
}

/** The top of a page as the IBM Cloud console lays it out: breadcrumb, a light 28 px title, and its companions. */
export default function PageHeader({ title, crumbs, beside, end }: Props) {
  return (
    <>
      {crumbs && crumbs.length > 0 && (
        <Breadcrumb noTrailingSlash={false} className="v2v-breadcrumb">
          {crumbs.map((c) => (
            <BreadcrumbItem key={c.href} href={c.href} onClick={(e: React.MouseEvent<HTMLElement>) => followLink(e, c.href)}>
              {c.label}
            </BreadcrumbItem>
          ))}
        </Breadcrumb>
      )}
      <div className="v2v-page-header">
        <div className="v2v-page-title-row">
          <h1 className="v2v-page-title">{title}</h1>
          {beside}
        </div>
        {end && <div className="v2v-page-header-end">{end}</div>}
      </div>
    </>
  );
}
