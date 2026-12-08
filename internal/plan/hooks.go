package plan

import (
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/hook"
)

// Hooks names the installed hooks (files in the hooks folder) a move runs at four points. A point left out runs
// nothing.
type Hooks struct {
	// BeforeFirstCopy runs before the first disk is read (a Veeam move: before the restore starts).
	BeforeFirstCopy *HookRef `yaml:"beforeFirstCopy,omitempty" json:"beforeFirstCopy,omitempty"`
	// BeforeStop runs in a warm move just before the source is stopped, and in a Hyper-V move that lets the tool stop the VM.
	BeforeStop *HookRef `yaml:"beforeStop,omitempty" json:"beforeStop,omitempty"`
	// AfterAnswer runs after the new server answers.
	AfterAnswer *HookRef `yaml:"afterAnswer,omitempty" json:"afterAnswer,omitempty"`
	// AfterFallBack runs after a fall-back, when the source runs again.
	AfterFallBack *HookRef `yaml:"afterFallBack,omitempty" json:"afterFallBack,omitempty"`
}

// HookRef names one hook and its time limit.
type HookRef struct {
	// Name is the hook's file name in the hooks folder.
	Name string `yaml:"name" json:"name"`
	// Timeout is a duration such as "10m". Empty means 10 minutes; the most is 2 hours.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// CheckHooks refuses a hook the move could not run: one that is not installed in hooksDir or is unsafe, a time limit
// that does not read or is over two hours, and a beforeStop hook on a plan that is not warm and does not stop a Hyper-V
// VM. It returns every reason.
func (p Plan) CheckHooks(hooksDir string) []error {
	if p.Hooks == nil {
		return nil
	}
	var errs []error
	for _, pt := range []struct {
		point string
		ref   *HookRef
	}{
		{"beforeFirstCopy", p.Hooks.BeforeFirstCopy},
		{"beforeStop", p.Hooks.BeforeStop},
		{"afterAnswer", p.Hooks.AfterAnswer},
		{"afterFallBack", p.Hooks.AfterFallBack},
	} {
		if pt.ref == nil {
			continue
		}
		if pt.point == "beforeStop" && p.Mode != ModeWarm && !p.stopsHyperVSource() {
			errs = append(errs, help.Errorf("hook-point-cold"))
		}
		if _, err := hook.ParsePointTimeout(pt.ref.Timeout, pt.point); err != nil {
			errs = append(errs, err)
		}
		if _, err := hook.Resolve(hooksDir, pt.ref.Name); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}
