// Package nfc is the NFC reader: it reads a VMware VM's disk, as it was at a
// snapshot, over VMware's NFC protocol, so that a move can copy the disk while
// the VM keeps running.
//
// It does three things:
//
//   - VCenter logs in to vCenter on 443, says which file holds a disk as it
//     was at a snapshot (DiskAtSnapshot), and asks for a one-time NFC ticket
//     for each connection (Tickets).
//   - Open takes a ticket, connects to ESXi on 902 with TLS, and opens the
//     disk file read-only. It never asks for a writable open.
//   - Disk.ReadAt reads any byte range; Disk.CopyTo reads the whole disk in
//     order. A connection that fails is replaced once, with a new ticket.
//
// One Disk is one NFC connection and reads one request at a time. To read
// several disks, or one disk faster, open several; ESXi and vCenter limit how
// many, and counting against those limits is the caller's job.
//
// # Where each fact comes from
//
// Nothing here comes from VDDK or from Red Hat's Belay, and no code was copied
// from anywhere. The protocol was learnt from Cloudbase's public NFC notes,
// that are published at:
// https://github.com/cloudbase/OpenVixDiskLib/tree/df7c773d60805a73a12e76a71d42a60fbe8f665f/docs
//
//   - nfc_auth.md: the ticket call NfcGetVmFiles on moref "nfcService", with
//     only the VM in the request; the HostServiceTicket fields; tickets are
//     single-use; the authd sequence on 902 (plain 220 banner, TLS, SESSION
//     with no reply, "BANNER " with its trailing space, THUMBPRINT_SHA2
//     PlainText, PROXY); the ticket thumbprint is the SHA-1 of the ESXi
//     certificate; "nbdssl" proxies to vpxa-nfcssl and starts a second TLS
//     session on the same TCP connection.
//   - nfc_open.md: the 264-byte classic handshake (43, 33/36, 51, 54 and its
//     two raw strings, 55, 52); the 16-byte AIO header, magic 0xA100DA7A,
//     opId from 0 up by one, extras outside the size field; type 1 is the
//     error reply; OPEN_SESSION's buffer size and count, and that ESXi took
//     2 MiB but refused 16 MiB; OPEN_FILE's layout, read-only flags 0x1e,
//     and the handle and sector size in its reply; the close sequence.
//   - nfc_read.md: the 44-byte IO request, in bytes not sectors, with the
//     length written three times; reply fragments, each naming its place in
//     the request, possibly out of order; a request larger than the session
//     buffer is one request and several fragments.
//
// From other public sources:
//
//   - Taking the disk file from the snapshot's own device list, not the VM's,
//     and never building a path from a naming pattern: how KubeVirt CDI and
//     forklift do it.
//   - The 1 MiB default request: a probe read at that size.
//   - vCenter login, property reads and SOAP: govmomi (Apache-2.0).
//
// # Gaps in the public notes
//
// Where the notes are silent the reader makes the safe choice below. Each one
// is something only the live check against a real vCenter can settle.
//
//  1. The layout of an error reply (AIO type 1) is not given. The reader
//     treats any type 1 reply as a refusal and keeps its payload whole in
//     ServerError without reading meaning into it.
//  2. What authd says to a spent or expired ticket is not shown. Any PROXY
//     reply other than "200 …", or a hang-up straight after PROXY, is
//     ErrTicketRejected.
//  3. Which certificate the second TLS session (vpxa-nfcssl) presents is not
//     said. The reader holds it to the same SHA-1 the ticket names. If ESXi
//     presents another, Open fails with a certificate error; Config.PlainData
//     then reads without the second session, as VDDK's "nbd" mode does.
//  4. The offsets of the two lengths in classic message 54 are not given.
//     The reader puts them at 4 and 8, straight after the type.
//  5. Replies to SET_RES_POOL, CLOSE_FILE and CLOSE_SESSION are not shown.
//     The reader reads SET_RES_POOL's reply by the size its header gives, and
//     closes without waiting for replies.
//  6. Whether ESXi accepts a read that is not whole sectors, or one past the
//     end of the disk, is not shown. The reader never sends either: it widens
//     every read to whole sectors and stops at the size vSphere reports.
//  7. How NFC reports a disk's capacity is not documented. The size comes
//     from the snapshot's device list in vSphere.
//  8. ESXi does care what the client calls itself in message 54. Read live
//     on 2026-10-18: "vvm" was answered at message 52 with a bare type 4
//     (session complete), and "vddk" opened the disk. The reader sends
//     "vddk", as VDDK does.
//  9. VDDK's default buffer count is not given. The reader asks for four
//     64 KiB buffers; the notes saw a count of 4 accepted.
//  10. Whether ESXi resolves the snapshot's delta chain when the snapshot's
//     file is opened is shown only on VMFS (Cloudbase, open PR) and on NFS
//     (measured with another reader). vSAN is not shown by anyone.
//
// The ticket's host is often a DNS name that resolves only inside the VMware
// environment; the machine running the reader must
// resolve it, or Config.Dial must route it.
//
// # Tests
//
// nfctest is an in-process ESXi written from the same notes and not from this
// package. It records every message the notes do not allow, and a test that
// breaks the protocol fails when its server is cleaned up. The vCenter side
// is tested against govmomi's simulator, with an NfcService added from
// nfc_auth.md because the simulator has none.
package nfc
