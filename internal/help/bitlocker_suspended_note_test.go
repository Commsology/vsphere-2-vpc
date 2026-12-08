package help

import (
	"strings"
	"testing"
)

// B-21 step 6 (#299): a source suspended with manage-bde's default restart count was moved, and the new server started
// four times with Protection Off and "1 reboots left" each time, with no recovery screen seen over WinRM. The note must
// not say what happens when the default count "runs out", which the lab did not see. It names the one thing shown, which
// is that -RebootCount 0 keeps protection suspended, and what to do if the recovery screen does show.
func TestTheSuspendedArrivalNoteDoesNotPromiseWhatTheDefaultRestartCountDoes(t *testing.T) {
	msg := New("note-bitlocker-arrived-suspended").Message
	for _, bad := range []string{"runs out", "at every start"} {
		if strings.Contains(msg, bad) {
			t.Errorf("the note claims a result the lab did not show (%q): %s", bad, msg)
		}
	}
	for _, want := range []string{"-RebootCount 0", "default restart count", "1 reboots left", "VNC console", "bitlockerAfterMove suspend"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the note lacks %q: %s", want, msg)
		}
	}
}
