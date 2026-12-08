// Copied from veeam-vpc-restore@14e0e58 web/src/fieldHelp.ts; changed: worded for a move (the new server, the worker's own security groups, an address the subnet chooses); no worker image entry, because the page has no such field; a link only where v2vd serves the page, its help entry for a code, because v2vd serves no guide.
/**
 * The help shown beside the fields people get wrong, all in one place so it can be reviewed together.
 * Each entry is one or two plain sentences, with a link to v2vd's help page for a code where one explains more.
 */
export interface FieldHelpEntry {
  /** The field's name as the toggletip's button says it: "About <name>". */
  name: string;
  text: string;
  href?: string;
}

/**
 * What suspend means for a BitLocker guest, shown whenever it is chosen. The same facts as v2vd's warning
 * disk-key-bitlocker-suspend-warning, which also arrives with the plan check.
 */
export const bitlockerSuspendWarning =
  "The move types the recovery key at the VNC console for the first start, so it needs no person, and then Windows on the new server suspends BitLocker protection with no restart limit. The disk stays encrypted, but its key is stored unprotected on the disk itself: anyone who can read the volume's blocks, for example from a snapshot copied into an account that holds the volume's key, can read the data. A compliance report will show BitLocker as suspended. A VPC server has no TPM, so this is the only way for it to start with no person at the console; if BitLocker must stay fully on, choose keep and type the recovery key at every start after the first, or use bare metal with a TPM.";

export const fieldHelp = {
  bitlockerAfterMove: {
    name: 'BitLocker after the move',
    text: 'keep: the move types the recovery key for the first start only, and it must be typed at every later start of the new server. suspend: Windows suspends BitLocker protection after the first start so later starts need nobody, and the disk stays encrypted with its key stored unprotected on it.',
  },
  licence: {
    name: 'licence',
    text: "ibm: IBM's licence is charged when the boot volume comes from IBM's stock image of Windows, Red Hat or SUSE. keep: the guest keeps its own licence, which needs a BYOL image.",
  },
  acceptDoubleCharge: {
    name: 'duplicate licence charges',
    text: "Allows the keep licence on IBM's stock image of the guest's operating system, so IBM charges for a licence that the guest already holds. On the command line this is --accept-double-charge.",
    href: '/help/licence-keep-double-charge-refused',
  },
  stockImage: {
    name: 'stock image',
    text: "The new server's boot volume is made from this image, and its operating system decides the licence charge. It must be of the source's operating system family, and a Windows Server image for a Windows source.",
  },
  profile: {
    name: 'profile',
    text: "The profile sets the new server's CPU and memory, for example bx2-2x8. GPU profiles are not supported.",
  },
  securityGroup: {
    name: 'security groups',
    text: "These are the security groups of the new server; the worker gets the same ones unless you choose its own. With none chosen, the VPC's default security group applies.",
  },
  workerSecurityGroup: {
    name: 'worker security groups',
    text: 'The worker is the temporary server that copies the disks. Its groups must let v2vd reach it on SSH (port 22).',
  },
  fixedIP: {
    name: 'fixed IP address',
    text: 'A fixed address must be inside the subnet, must not be one of the five addresses VPC reserves in every subnet, and must not be held by a reserved IP. Without one, the subnet chooses.',
  },
  stopSource: {
    name: 'stopping the VM',
    text: 'A Hyper-V VM cannot be copied while it runs, so a running VM is refused unless you allow this. With it, v2vd shuts the VM down before it copies the disks, which is an outage, and starts it again if the move is cancelled or falls back.',
  },
  stopSourceOCPV: {
    name: 'stopping the VM',
    text: 'The move copies the VM\'s disks while it is stopped, so a running VM is refused unless you allow this. With it, v2vd stops the VM before it copies the disks, which is an outage, and starts it again if the move is cancelled or falls back.',
  },
  allowTurnOff: {
    name: 'turning the VM off',
    text: 'If the guest has not shut down in time, v2vd turns the VM off as if by its power switch, which can leave its disks needing a check. Leave it off to have the move stop instead, so that you can shut the VM down yourself.',
  },
  ovaLink: {
    name: 'OVA link',
    text: 'The https address the worker downloads the OVA file from, for example a pre-signed object storage link. v2vd uses the link once, never shows its query string again, and keeps it only in the saved plan.',
  },
  ovaChecksum: {
    name: 'OVA checksum',
    text: 'The SHA-256 of the OVA file, 64 hexadecimal characters. When you give it, the worker checks the downloaded file against it and stops the move if they differ.',
  },
} as const satisfies Record<string, FieldHelpEntry>;

export type FieldKey = keyof typeof fieldHelp;
