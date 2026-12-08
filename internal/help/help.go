// Copied from veeam-vpc-restore@14e0e58 internal/help/help.go; changed: the comments say v2vd and v2v, not vvrd and vvr.

// Package help holds every message the helper shows a person: plan refusals, warnings and notes, restore
// failures, API and login errors, and command line errors. Each has a stable code, kept with its text in one
// table, and an entry under that code in the guide's errors reference. A message is made from the table, so a
// message cannot exist without a code.
package help

import (
	"errors"
	"fmt"
	"strings"
)

// Kind says what a message means to the person who reads it.
type Kind string

// The kinds of message.
const (
	Refusal Kind = "Refusal" // the plan fails a check, so the restore does not start
	Warning Kind = "Warning" // the restore goes ahead and the record keeps the warning
	Note    Kind = "Note"    // a plain statement recorded with a plan or a restore
	Failure Kind = "Failure" // a step failed, or the restore ended without succeeding
	Error   Kind = "Error"   // the API refused a call or could not answer it
	Command Kind = "Command" // printed by the v2v command
)

// Entry is one message: its code, its kind and its text as a format for fmt.Sprintf.
type Entry struct {
	Code     string
	Kind     Kind
	Template string
}

// Entries returns the table.
func Entries() []Entry { return append([]Entry(nil), table...) }

// Lookup returns the entry of a code.
func Lookup(code string) (Entry, bool) {
	for _, e := range table {
		if e.Code == code {
			return e, true
		}
	}
	return Entry{}, false
}

// Link is the path of a code's entry in the errors reference, relative to the address of v2vd, which serves the
// guide at /docs/.
func Link(code string) string { return "/docs/reference/errors/#" + code }

func template(code string) string {
	e, ok := Lookup(code)
	if !ok {
		panic("help: no message has the code " + code)
	}
	return e.Template
}

// Text is the message of a code with its values filled in.
func Text(code string, args ...any) string {
	return fmt.Sprintf(template(code), args...)
}

// Message is a refusal, warning or note with its code and the path of its help entry.
type Message struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Help    string `json:"help"`
}

// New makes the message of a code with its values filled in.
func New(code string, args ...any) Message {
	return Message{Code: code, Message: Text(code, args...), Help: Link(code)}
}

// FromError makes a message of an error that has a code, with the error's own text.
func FromError(err error) Message {
	code := CodeOf(err)
	return Message{Code: code, Message: err.Error(), Help: Link(code)}
}

// Err is an error that carries the code of its message. It wraps any error its text names with %w.
type Err struct {
	code string
	err  error
}

func (e *Err) Error() string { return e.err.Error() }
func (e *Err) Unwrap() error { return e.err }

// HelpCode is the code of the message.
func (e *Err) HelpCode() string { return e.code }

// Errorf makes the error of a code with its values filled in.
func Errorf(code string, args ...any) error {
	return &Err{code: code, err: fmt.Errorf(template(code), args...)}
}

// Wrap gives an error the code of the entry that explains it, and keeps its text.
func Wrap(code string, err error) error {
	template(code)
	return &Err{code: code, err: err}
}

// CodeOf returns the code of the first coded error in err's chain, or "" when none has one.
func CodeOf(err error) string {
	var c interface{ HelpCode() string }
	if errors.As(err, &c) {
		return c.HelpCode()
	}
	return ""
}

// Refusals is every reason a plan is refused. It is an error whose text joins the reasons, and whose code is the first one's.
type Refusals []Message

func (r Refusals) Error() string {
	parts := make([]string, len(r))
	for i, m := range r {
		parts[i] = m.Message
	}
	return strings.Join(parts, "; ")
}

// HelpCode is the code of the first reason.
func (r Refusals) HelpCode() string {
	if len(r) == 0 {
		return ""
	}
	return r[0].Code
}
