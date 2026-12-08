// Package hook finds, checks and runs the engineer's own commands at set points of a move. A hook is an executable
// file in the hooks folder, <data dir>/hooks. A plan names a hook by its file name and never carries a command, so
// whoever may send a plan to v2vd cannot make it run anything that was not installed by the person who set v2vd up.
package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// Time limits of one hook run.
const (
	DefaultTimeout = 10 * time.Minute
	MaxTimeout     = 2 * time.Hour
)

// Input is what a hook reads on its standard input, as JSON.
type Input struct {
	MoveID     string `json:"moveId"`
	VM         string `json:"vm"`
	ServerName string `json:"serverName"`
	OldAddress string `json:"oldAddress"`
	NewAddress string `json:"newAddress"`
	Step       string `json:"step"`
	Point      string `json:"point"`
	Mode       string `json:"mode"`
	Warm       bool   `json:"warm"`
}

// Result is how one run went. A run that could not start has the time it was tried and ExitCode -1.
type Result struct {
	Start    time.Time
	End      time.Time
	ExitCode int
	TimedOut bool
}

func unsafe(name, why string) error { return help.Errorf("hook-unsafe", name, why) }

// ParseTimeout reads a plan's time limit: empty is the default, otherwise a duration longer than zero and at most
// MaxTimeout.
func ParseTimeout(s string) (time.Duration, error) {
	return parseTimeout(s, "")
}

func parseTimeout(s, point string) (time.Duration, error) {
	if s == "" {
		return DefaultTimeout, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 || d > MaxTimeout {
		return 0, help.Errorf("hook-timeout-invalid", s, point)
	}
	return d, nil
}

// ParsePointTimeout is ParseTimeout whose refusal names the hook point.
func ParsePointTimeout(s, point string) (time.Duration, error) { return parseTimeout(s, point) }

// checkFolder refuses a hooks folder that others could write to or that another user owns.
func checkFolder(dir string) (real string, err error) {
	real, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", help.Errorf("hook-not-installed", "", dir)
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.IsDir() {
		return "", help.Errorf("hook-not-installed", "", dir)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return "", unsafe("", "the hooks folder "+dir+" is writable by its group or by others; run chmod go-w on it")
	}
	if !ownedByUsOrRoot(fi) {
		return "", unsafe("", "the hooks folder "+dir+" belongs to another user")
	}
	return real, nil
}

func ownedByUsOrRoot(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return int(st.Uid) == os.Geteuid() || st.Uid == 0
}

// Resolve returns the absolute path of the installed hook called name. It refuses a name that is empty, holds a
// slash or "..", or is an absolute path; a symbolic link whose target leaves the hooks folder; a file that is not
// regular and executable; and a folder or file that the group or others can write.
func Resolve(hooksDir, name string) (string, error) {
	if name == "" {
		return "", unsafe(name, "the name is empty")
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || filepath.IsAbs(name) {
		return "", unsafe(name, "a hook is named by its file name in the hooks folder, with no path in it")
	}
	real, err := checkFolder(hooksDir)
	if err != nil {
		if help.CodeOf(err) == "hook-not-installed" {
			return "", help.Errorf("hook-not-installed", name, hooksDir)
		}
		return "", err
	}
	link := filepath.Join(real, name)
	if _, err := os.Lstat(link); err != nil {
		return "", help.Errorf("hook-not-installed", name, hooksDir)
	}
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "", help.Errorf("hook-not-installed", name, hooksDir)
	}
	if rel, err := filepath.Rel(real, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", unsafe(name, "it is a symbolic link to a file outside the hooks folder")
	}
	fi, err := os.Stat(target)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return "", help.Errorf("hook-not-installed", name, hooksDir)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return "", unsafe(name, "the file is writable by its group or by others; run chmod go-w on it")
	}
	return target, nil
}

// List returns the names of the installed hooks, sorted: the executable regular files of the hooks folder that
// Resolve accepts. A folder that does not exist has none. A folder that is unsafe is an error.
func List(hooksDir string) ([]string, error) {
	if _, err := os.Stat(hooksDir); errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if _, err := checkFolder(hooksDir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(hooksDir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		if _, err := Resolve(hooksDir, e.Name()); err == nil {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// lineWriter passes each complete line it is written to log, and the unfinished last line on close.
type lineWriter struct {
	mu  *sync.Mutex
	log func(string)
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.emit(strings.TrimSuffix(string(w.buf[:i]), "\r"))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *lineWriter) emit(l string) {
	w.mu.Lock()
	w.log(l)
	w.mu.Unlock()
}

func (w *lineWriter) flush() {
	if len(w.buf) > 0 {
		w.emit(string(w.buf))
		w.buf = nil
	}
}

func moveIDOf(input any) string {
	switch v := input.(type) {
	case Input:
		return v.MoveID
	case *Input:
		if v != nil {
			return v.MoveID
		}
	}
	return ""
}

// Run runs the hook at path (from Resolve) with input as JSON on its standard input. It starts the file directly,
// with no shell, in the hooks folder, with only PATH, HOME, LANG and V2V_MOVE_ID in its environment, so the tool's
// IBM Cloud, vCenter and VBR credentials never reach it. The hook leads its own process group, and at the time limit
// the whole group is killed. Each line the hook writes to standard output or standard error goes to logLine.
// A timeout of zero is DefaultTimeout; one over MaxTimeout is refused. The error is non-nil when the hook could not
// start, exited non-zero or timed out; the Result is filled in every case.
func Run(ctx context.Context, path string, input any, timeout time.Duration, logLine func(string)) (Result, error) {
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	if timeout < 0 || timeout > MaxTimeout {
		return Result{ExitCode: -1}, help.Errorf("hook-timeout-invalid", timeout.String(), "")
	}
	res := Result{Start: time.Now(), ExitCode: -1}
	body, err := json.Marshal(input)
	if err != nil {
		res.End = time.Now()
		return res, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, path)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"LANG=" + os.Getenv("LANG"),
		"V2V_MOVE_ID=" + moveIDOf(input),
	}
	cmd.Stdin = bytes.NewReader(body)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var mu sync.Mutex
	out := &lineWriter{mu: &mu, log: logLine}
	errw := &lineWriter{mu: &mu, log: logLine}
	cmd.Stdout, cmd.Stderr = out, errw
	err = cmd.Run()
	out.flush()
	errw.flush()
	res.End = time.Now()
	if runCtx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
		// the group leader may have gone already; make sure no child is left
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return res, fmt.Errorf("the hook did not finish within %s and was stopped", timeout)
	}
	if err == nil {
		res.ExitCode = 0
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, fmt.Errorf("the hook exited with code %d", res.ExitCode)
	}
	return res, fmt.Errorf("the hook could not run: %w", err)
}

// Dir is the hooks folder of a data directory.
func Dir(dataDir string) string { return filepath.Join(dataDir, "hooks") }
