package moves

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/nfc"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
)

// noAnswer is a login that got no answer within limit while the caller was still waiting (source-login-no-answer).
func noAnswer(limit time.Duration) error { return help.Errorf("source-login-no-answer", limit) }

// loginWithin runs login bounded by limit. A login that ends because limit passed, while ctx is still live, is
// source-login-no-answer.
func loginWithin[T any](ctx context.Context, limit time.Duration, login func(context.Context) (T, error)) (T, error) {
	lctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	v, err := login(lctx)
	if err != nil && ctx.Err() == nil && errors.Is(lctx.Err(), context.DeadlineExceeded) {
		return v, noAnswer(limit)
	}
	return v, err
}

// loginLimit is the bound on a vCenter login of d.
func (d Deps) loginLimit() time.Duration {
	if d.VCenterLoginTimeout > 0 {
		return d.VCenterLoginTimeout
	}
	return defaultVCenterLoginTimeout
}

// connectVCenter logs in to the vCenter of cfg, bounded by the login limit.
func (d Deps) connectVCenter(ctx context.Context, cfg nfc.VCenterConfig) (VMSource, error) {
	return loginWithin(ctx, d.loginLimit(), func(lctx context.Context) (VMSource, error) { return d.NewSource(lctx, cfg) })
}

// unreachable is err, or source-unreachable naming d's source when err comes from that source not answering: a login
// that got no answer within its limit, or a failure after which the source fails the reachability check (Reach). A
// refusal, a fault in the settings, an error with a code of its own and a call the caller left keep their own reason.
// The check runs only after a failure, so a call that works costs nothing more.
func (d Deps) unreachable(ctx context.Context, err error) error {
	if err == nil || d.source.Name == "" || ctx.Err() != nil {
		return err
	}
	if help.CodeOf(err) == "source-login-no-answer" {
		return help.Errorf("source-unreachable", d.source.Name, err)
	}
	var r help.Refusals
	if errors.As(err, &r) {
		return err
	}
	if code := help.CodeOf(err); code != "" && !strings.HasSuffix(code, "-request-failed") {
		return err
	}
	if d.Reach == nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, sources.CheckTimeout)
	defer cancel()
	if rerr := d.Reach(cctx, d.source); rerr != nil {
		return help.Errorf("source-unreachable", d.source.Name, rerr)
	}
	return err
}
