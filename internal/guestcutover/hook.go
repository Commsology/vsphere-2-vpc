package guestcutover

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// maxHookOutput is how much of a hook's error output goes into the error text.
const maxHookOutput = 2048

// RunHook runs the plan's pre-cutover hook: a program already on the source, named by its absolute path and run without a
// shell or arguments. It returns nil when the program exits 0. The program is killed when ctx ends.
func RunHook(ctx context.Context, program string) error {
	if !filepath.IsAbs(program) {
		return fmt.Errorf("the hook %q must be named by an absolute path", program)
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, program)
	cmd.Stdout, cmd.Stderr = &limited{w: &out}, &limited{w: &out}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%w (the hook was stopped: %v)", err, ctx.Err())
		}
		if s := strings.TrimSpace(out.String()); s != "" {
			return fmt.Errorf("%w: %s", err, s)
		}
		return err
	}
	return nil
}

type limited struct{ w *bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := maxHookOutput - l.w.Len(); room > 0 {
		l.w.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
