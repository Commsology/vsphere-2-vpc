package main

import (
	"fmt"
	"strings"
	"sync"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/sources"
	"github.com/neil1taylor/vsphere-2-vpc/internal/store"
)

// reloader applies a reload (SIGHUP, systemctl reload v2vd) to the sources in force, without a restart (spec 3.4a). It
// reads the env file named by V2V_ENV_FILE again for the source variables only, and the sources file, and builds the
// new set with every rule of a start. On any fault the set in force stays. A source removed while moves run on it is
// kept as removing until its last move ends.
type reloader struct {
	// mu makes each reload and each sweep one step from reading the set in force to swapping it, so neither undoes the other.
	mu      sync.Mutex
	held    *sources.Holder
	base    func(string) string
	read    func(string) ([]byte, error)
	records func() ([]store.Record, error)
	log     func(string)
	envFile string
	// atStart is the env file as it was when v2vd started, the settings in force; nil when there is none or it could not be read.
	atStart map[string]string
}

// newReloader reads the env file once, so a reload can tell which settings changed since the start. base is the
// environment v2vd started with.
func newReloader(held *sources.Holder, base func(string) string, read func(string) ([]byte, error), records func() ([]store.Record, error), log func(string)) *reloader {
	r := &reloader{held: held, base: base, read: read, records: records, log: log, envFile: strings.TrimSpace(base(sources.EnvFileVar))}
	if r.envFile != "" {
		if m, err := r.readEnv(); err == nil {
			r.atStart = m
		} else {
			r.say(err)
		}
	}
	return r
}

func (r *reloader) say(err error) {
	if code := help.CodeOf(err); code != "" {
		r.log(fmt.Sprintf("%v (%s)", err, code))
		return
	}
	r.log(err.Error())
}

func (r *reloader) readEnv() (map[string]string, error) {
	b, err := r.read(r.envFile)
	if err != nil {
		return nil, help.Errorf("env-file-unreadable", r.envFile, err)
	}
	return sources.ParseEnvFile(b)
}

// reload builds the new set and puts it in force, or logs why not and keeps the old one.
func (r *reloader) reload() {
	r.mu.Lock()
	defer r.mu.Unlock()
	getenv := r.base
	if r.envFile != "" {
		file, err := r.readEnv()
		if err != nil {
			r.say(help.Errorf("sources-reload-refused", err))
			return
		}
		before := r.atStart
		if before == nil {
			before = map[string]string{}
			for k := range file {
				before[k] = r.base(k)
			}
		}
		for _, name := range sources.NeedsRestart(before, file) {
			r.log(fmt.Sprintf("warning: %s (setting-needs-restart)", help.Text("setting-needs-restart", name)))
		}
		getenv = sources.ReloadEnv(file, r.base)
	}
	next, err := sources.Load(getenv, r.read)
	if err != nil {
		r.say(help.Errorf("sources-reload-refused", err))
		return
	}
	inUse, err := r.inUse()
	if err != nil {
		r.say(help.Errorf("sources-reload-refused", err))
		return
	}
	old := r.held.Current()
	var added, changed, removed []string
	if old != nil {
		added, changed, removed = sources.Changes(old, next)
	}
	in := sources.Carry(old, next, inUse).KeepSecrets(old)
	r.held.Swap(in)
	r.log(help.Text("sources-reloaded", names(added), names(changed), names(removed)))
	if old != nil {
		for _, src := range in.All() {
			if src.State == sources.Removing && wasActive(old, src.Name) {
				r.log(help.Text("source-kept-removing", src.Name))
			}
		}
		for _, src := range old.All() {
			if _, ok := in.Get(src.Name); ok {
				continue
			}
			if src.State == sources.Removing {
				r.log(help.Text("source-dropped", src.Name))
			}
			r.logStale(src)
		}
	}
	logSourcesTo(in, r.log)
}

// sweep drops each source being removed that has no running move left. It is called when a move ends.
func (r *reloader) sweep() {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.held.Current()
	if cur == nil || !anyRemoving(cur) {
		return
	}
	inUse, err := r.inUse()
	if err != nil {
		r.say(err)
		return
	}
	next, dropped := cur.Sweep(inUse)
	if len(dropped) == 0 {
		return
	}
	r.held.Swap(next)
	for _, n := range dropped {
		r.log(help.Text("source-dropped", n))
		if src, ok := cur.Get(n); ok {
			r.logStale(src)
		}
	}
}

// logStale names the login lines a source that has left the set in force leaves in the env file. v2vd runs as the v2vd
// user and cannot write that file, which root owns, so it names the command that removes them. A legacy source's
// variables belong to no sources file, so they are never called stale.
func (r *reloader) logStale(src sources.Source) {
	if src.Legacy {
		return
	}
	prefix := strings.TrimSuffix(sources.LoginVar(src.Name, sources.UsernamePart), "USERNAME") + "*"
	r.log(help.Text("source-login-stale", src.Name, prefix))
}

// inUse says whether a source has a move that has not ended. A record made before sources were named is of its kind's
// legacy source.
func (r *reloader) inUse() (func(string) bool, error) {
	recs, err := r.records()
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, rec := range recs {
		if rec.Outcome.Status != store.StatusRunning {
			continue
		}
		if rec.Source != nil {
			used[rec.Source.Name] = true
		} else if k, ok := sources.KindOfPlan(rec.Plan.SourceKind()); ok {
			used[string(k)] = true
		}
	}
	return func(name string) bool { return used[name] }, nil
}

func wasActive(set *sources.Set, name string) bool {
	src, ok := set.Get(name)
	return ok && src.State != sources.Removing
}

func anyRemoving(set *sources.Set) bool {
	for _, src := range set.All() {
		if src.State == sources.Removing {
			return true
		}
	}
	return false
}

func names(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}
