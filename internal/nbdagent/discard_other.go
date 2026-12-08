//go:build !linux

package nbdagent

import "errors"

// discardRange has no implementation off Linux; the agent runs on a Linux server.
func discardRange(string, int64, int64) error { return errors.New("discard needs Linux") }
