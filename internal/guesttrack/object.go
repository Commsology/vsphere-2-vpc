package guesttrack

import _ "embed"

// Object is the compiled tracker, built at our build time by `make guesttrack-object` from bpf/trk.bpf.c and committed,
// so building the agent needs no C compiler. A test checks that it matches the source.
//
//go:embed trk.o
var Object []byte
