// Copied from veeam-vpc-restore@14e0e58 web/src/components/FieldHelp.tsx; changed: the link shows only for an entry that has one; class names v2v-.
import { Information } from '@carbon/icons-react';
import { Link, Toggletip, ToggletipButton, ToggletipContent } from '@carbon/react';
import type { ReactNode } from 'react';
import { fieldHelp, type FieldHelpEntry, type FieldKey } from '../fieldHelp';

/** A toggletip with one or two sentences about a field, and a link to the help page that explains more where there is one. */
export default function FieldHelp({ field }: { field: FieldKey }) {
  const h: FieldHelpEntry = fieldHelp[field];
  return (
    <Toggletip align="bottom-end">
      <ToggletipButton label={`About ${h.name}`}>
        <Information />
      </ToggletipButton>
      <ToggletipContent>
        <p>{h.text}</p>
        {h.href && (
          <p className="v2v-field-help-link">
            <Link href={h.href} target="_blank" rel="noopener noreferrer" inline>
              Learn more
            </Link>
          </p>
        )}
      </ToggletipContent>
    </Toggletip>
  );
}

/** A field with its help beside the label. The help sits outside the label, so the field's name stays as it is. */
export function HelpedField({ field, children }: { field: FieldKey; children: ReactNode }) {
  return (
    <div className="v2v-field">
      {children}
      <span className="v2v-field-help">
        <FieldHelp field={field} />
      </span>
    </div>
  );
}
