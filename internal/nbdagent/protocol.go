package nbdagent

// Constants of the NBD protocol, newstyle negotiation with fixed options
// (https://github.com/NetworkBlockDevice/nbd/blob/master/doc/proto.md). Only what the agent speaks is listed.
const (
	optMagic   uint64 = 0x49484156454F5054 // "IHAVEOPT"
	replyMagic uint64 = 0x3e889045565a9
	reqMagic   uint32 = 0x25609513
	respMagic  uint32 = 0x67446698

	handshakeFixedNewstyle = 1 << 0
	handshakeNoZeroes      = 1 << 1

	clientFixedNewstyle = 1 << 0
	clientNoZeroes      = 1 << 1

	optExportName = 1
	optAbort      = 2
	optList       = 3
	optInfo       = 6
	optGo         = 7

	repAck        = 1
	repServer     = 2
	repInfo       = 3
	repErrUnsup   = 1<<31 | 1
	repErrInvalid = 1<<31 | 3
	repErrUnknown = 1<<31 | 6

	infoExport = 0

	flagHasFlags     = 1 << 0
	flagReadOnly     = 1 << 1
	flagSendFlush    = 1 << 2
	flagSendFUA      = 1 << 3
	flagCanMultiConn = 1 << 8

	cmdRead  = 0
	cmdWrite = 1
	cmdDisc  = 2
	cmdFlush = 3

	cmdFlagFUA = 1 << 0

	errPerm  = 1
	errIO    = 5
	errInval = 22

	// maxOption caps one option's data. A real client sends an export name and a few information requests.
	maxOption = 4096
	// maxRequest caps one read or write. qemu-nbd and nbd-client stay at or below 32 MiB; a larger request is
	// treated as a broken client and the connection is closed, as the protocol allows.
	maxRequest = 32 << 20
	// maxInFlight is how many requests of one connection the agent runs at once; qemu's NBD client keeps up to 16
	// outstanding. With the 32 MiB cap on a request, one connection holds at most 512 MiB of request data.
	maxInFlight = 16
	// guardSize is the part of a boot drive at the start that holds the partition table. No write reaches it
	// until Unlock (spec 3.5, D122).
	guardSize = 1 << 20
)
