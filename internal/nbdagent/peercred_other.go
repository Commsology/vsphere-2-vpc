//go:build !linux

package nbdagent

import (
	"errors"
	"net"
)

// peerUID has no implementation off Linux, so the agent serves no one there; the agent runs on a Linux server.
func peerUID(net.Conn) (uint32, error) { return 0, errors.New("peer credentials need Linux") }
