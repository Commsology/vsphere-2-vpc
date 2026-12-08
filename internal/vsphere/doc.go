// Package vsphere makes the vCenter calls a move needs from a VMware source,
// other than reading disk bytes, which is the nfc package's job.
//
//   - Versions reports vCenter's version and every ESXi host's, for
//     pre-flight.
//   - ListVMs lists the VMs under a folder with what a move plan needs:
//     power state, guest OS, disks (size, file, datastore and its type,
//     backing, mode), NICs (MAC, network), whether VMware CBT is on, and
//     every snapshot. A disk a move cannot copy carries a Blocker:
//     physical-mode RDM, independent, shared for multi-writer use, or a file
//     another listed VM also uses.
//   - EnableChangeTracking switches VMware CBT on only when the VM has no
//     snapshot, then takes and removes one of the move's own snapshots on a
//     running VM, because the setting takes effect only at the next stun and
//     unstun. It counts VMware CBT as on only when the flag is set and every
//     disk it can track carries a change ID, and it checks that again after
//     the snapshot.
//   - TakeSnapshot and RemoveSnapshot create and remove the move's own
//     snapshots. The move changes only three things on a source: the
//     VMware CBT setting, its own snapshots, and power. A snapshot counts as
//     the move's only if its name and its description carry the same move
//     ID. An empty or malformed move ID is refused everywhere, because every
//     snapshot VVM did not take has no move ID. Removing a snapshot never
//     removes the snapshots below it.
//   - GetVM reads one VM as ListVMs does, with its instance UUID and the
//     addresses VMware Tools reports for each card. PowerState, StopGuest and
//     PowerOn are the third thing VVM changes on a source (power): StopGuest
//     asks VMware Tools for a clean shutdown and powers the VM off if Tools is
//     not running or the guest does not stop in time; PowerOn leaves a running
//     VM alone.
//   - ChangedAreas says which areas of a disk to copy from a snapshot: the
//     areas in use for the first copy, and the areas changed since the last
//     copy's snapshot after that. Areas come back exactly as vSphere reported
//     them, in order and never merged. An answer with a gap, an overlap or an
//     area outside the disk is refused rather than repaired. When the whole
//     disk is read, Cause says why: NFS, every area in use, a VMware CBT
//     reset, a resize, a new disk, or no change ID at the last copy.
//
// # Where each fact comes from
//
//   - The calls and their order, and that "*" on NFS answers with one area
//     covering the whole disk: a probe run against vCenter
//     8.0.3 on 2026-09-25.
//   - Switching VMware CBT on only without snapshots, and a whole copy after
//     a resize or a reset: from Broadcom's documented
//     cases of VMware CBT returning wrong areas with no error.
//   - That the setting takes effect at the next stun and unstun (power on,
//     resume, snapshot create or remove, migrate), and that it needs virtual
//     hardware version 7: VMware's public VMware CBT documentation.
//   - A change ID's shape, "<tracking ID>/<sequence>": VMware's public
//     documentation of QueryChangedDiskAreas. The tracking ID changes when
//     VMware CBT is reset.
//   - That a multi-writer disk cannot be snapshotted: VMware's public
//     documentation of the multi-writer flag.
//
// # What only a real vCenter can settle
//
// The tests run against govmomi's simulator, which has no VMware CBT. The
// tests add a double for it, written from the facts above, so these are
// assumptions the live check must prove:
//
//  1. A snapshot's disks carry change IDs of the shape above, the sequence
//     grows with each snapshot, and the tracking ID changes after a storage
//     vMotion.
//  2. QueryChangedDiskAreas answers each page from exactly the offset asked,
//     so that a page starting later is a gap and is refused.
//  3. After VMware CBT is switched on and one snapshot is taken and removed,
//     the running VM's own disks, and the next snapshot's, carry change IDs.
package vsphere
