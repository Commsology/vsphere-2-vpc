package moves

import (
	"bytes"
	"embed"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// embedded holds internal/moves/embed. The directory always contains the committed PLACEHOLDER file, so the package
// compiles and its tests pass before the worker binary is built. `make build` cross-compiles cmd/v2v-reader to
// embed/v2v-reader (git ignores it), and only then builds cmd/v2v.
//
//go:embed embed
var embedded embed.FS

// embeddedReader returns the v2v-reader binary built into this program, or nil when `make build` did not make one.
func embeddedReader() []byte {
	b, err := embedded.ReadFile("embed/v2v-reader")
	if err != nil {
		return nil
	}
	return b
}

// checkReader refuses a reader that is missing, empty or not a Linux executable. The worker runs Ubuntu, so the
// binary must be an ELF file; a stray text file in its place would be uploaded and fail on the worker, after the
// volumes were made.
func checkReader(b []byte) error {
	switch {
	case len(b) == 0:
		return help.Errorf("reader-not-embedded", "it is the placeholder")
	case !bytes.HasPrefix(b, []byte("\x7fELF")):
		return help.Errorf("reader-not-embedded", "it is not a Linux executable")
	}
	return nil
}

// embeddedAgent returns the v2v-agent binary built into this program, or nil when `make build` did not make one. The
// worker uploads it to a bare metal server (spec 3.1).
func embeddedAgent() []byte {
	b, err := embedded.ReadFile("embed/v2v-agent")
	if err != nil {
		return nil
	}
	return b
}

// checkAgent refuses an agent that is missing, empty or not a Linux executable, as checkReader does for the reader.
func checkAgent(b []byte) error {
	switch {
	case len(b) == 0:
		return help.Errorf("agent-not-embedded", "it is the placeholder")
	case !bytes.HasPrefix(b, []byte("\x7fELF")):
		return help.Errorf("agent-not-embedded", "it is not a Linux executable")
	}
	return nil
}

// embeddedGuest returns the v2v-guest binary for Linux built into this program, or nil when `make build` did not make one. An
// agent move appends its settings to a copy and pushes it to the source; with none, the engine refuses an agent move.
func embeddedGuest() []byte {
	b, err := embedded.ReadFile("embed/v2v-guest-linux")
	if err != nil {
		return nil
	}
	return b
}
