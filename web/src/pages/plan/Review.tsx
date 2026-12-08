// Copied from veeam-vpc-restore@14e0e58 web/src/pages/restore/Review.tsx; changed: v2vd's wording and file name.
import { Button, CodeSnippet } from '@carbon/react';
import { Download } from '@carbon/icons-react';
import { downloadText } from '../../download';
import { planYaml } from '../../planYaml';
import Summary from './Summary';
import type { StepProps } from './flow';

export default function Review({ flow }: StepProps) {
  const plan = flow.plan!;
  const yaml = planYaml(plan);
  return (
    <>
      <Summary flow={flow} />
      <p>
        This is the plan v2vd will run. Download it as the YAML file that the <code>v2v</code> command line uses, to keep it or replay it later.
      </p>
      <div data-testid="plan-yaml">
        <CodeSnippet type="multi" feedback="Copied" wrapText>
          {yaml}
        </CodeSnippet>
      </div>
      <Button kind="tertiary" renderIcon={Download} onClick={() => downloadText(`${plan.vm.name}-plan.yaml`, yaml, 'application/yaml')}>
        Download plan
      </Button>
    </>
  );
}
