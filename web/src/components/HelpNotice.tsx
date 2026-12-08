// Copied from veeam-vpc-restore@14e0e58 web/src/components/HelpNotice.tsx; changed: the class prefix is v2v-, and the link text is the same.
import { InlineNotification } from '@carbon/react';
import HelpLink from './HelpLink';

interface Props {
  kind: 'error' | 'warning' | 'info';
  title: string;
  subtitle: string;
  /** The path of the message's entry in the errors reference; no link is shown without it. */
  help?: string;
}

/**
 * An inline notification with the help link beside it. Carbon's inline notification allows no link inside it,
 * so the link sits directly under it, in the same block.
 */
export default function HelpNotice({ kind, title, subtitle, help }: Props) {
  return (
    <div className="v2v-help-notice">
      <InlineNotification kind={kind} lowContrast hideCloseButton title={title} subtitle={subtitle} />
      {help && (
        <p className="v2v-help-link">
          <HelpLink href={help} label={kind === 'info' ? 'Learn more' : undefined} />
        </p>
      )}
    </div>
  );
}
