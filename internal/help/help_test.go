// Copied from veeam-vpc-restore@14e0e58 internal/help/help_test.go; changed: ../vbr is scanned for messages made outside the table; removed the three errors-page tests, which need the guide page this repo does not have; ../../cmd/v2vd is scanned for messages made outside the table; the comment on the tidy-up list says v2vd.

package help

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var codeRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func TestEveryEntryHasAUniqueWellFormedCodeAKindAndAMessage(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Entries() {
		if !codeRE.MatchString(e.Code) {
			t.Errorf("code %q is not lower-case words joined by hyphens", e.Code)
		}
		if seen[e.Code] {
			t.Errorf("code %q is in the table twice", e.Code)
		}
		seen[e.Code] = true
		switch e.Kind {
		case Refusal, Warning, Note, Failure, Error, Command:
		default:
			t.Errorf("code %q has kind %q", e.Code, e.Kind)
		}
		if e.Template == "" {
			t.Errorf("code %q has no message", e.Code)
		}
	}
	if len(seen) == 0 {
		t.Fatal("the table is empty")
	}
}

func TestLinkIsRelativeToTheAddressOfVvrd(t *testing.T) {
	if got := Link("ip-outside-subnet"); got != "/docs/reference/errors/#ip-outside-subnet" {
		t.Fatalf("Link = %q", got)
	}
}

func TestErrorfFillsTheTableMessageAndCarriesTheCode(t *testing.T) {
	err := Errorf("ip-outside-subnet", "10.9.9.9", "web", "10.0.0.0/24")
	want := "the fixed address 10.9.9.9 is outside subnet web, whose range is 10.0.0.0/24; choose an address inside it"
	if err.Error() != want {
		t.Fatalf("message = %q", err.Error())
	}
	if CodeOf(err) != "ip-outside-subnet" {
		t.Fatalf("code = %q", CodeOf(err))
	}
	wrapped := fmt.Errorf("the plan was refused: %w", err)
	if CodeOf(wrapped) != "ip-outside-subnet" {
		t.Fatalf("code through a wrap = %q", CodeOf(wrapped))
	}
	if CodeOf(errors.New("plain")) != "" {
		t.Fatal("a plain error has no code")
	}
}

func TestErrorfKeepsTheWrappedErrorOfAPercentWTemplate(t *testing.T) {
	inner := errors.New("boom")
	err := Errorf("plan-file-unreadable", inner)
	if !errors.Is(err, inner) {
		t.Fatal("the inner error is lost")
	}
}

func TestAnUnknownCodeIsRefusedAtOnce(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("an unknown code must panic")
		}
	}()
	New("no-such-code")
}

func TestNewMessageHasTheTextAndTheLink(t *testing.T) {
	m := New("plan-no-zone")
	if m.Code != "plan-no-zone" || m.Message != "the plan names no zone" || m.Help != "/docs/reference/errors/#plan-no-zone" {
		t.Fatalf("%+v", m)
	}
}

func TestFromErrorKeepsTheTextAndTheCode(t *testing.T) {
	m := FromError(fmt.Errorf("the plan was refused: %w", Errorf("plan-no-zone")))
	if m.Code != "plan-no-zone" || m.Message != "the plan was refused: the plan names no zone" || m.Help != Link("plan-no-zone") {
		t.Fatalf("%+v", m)
	}
}

func TestWrapGivesAnErrorTheCodeAndKeepsItsText(t *testing.T) {
	inner := errors.New("restore r1 failed")
	err := Wrap("virt-v2v-failed", inner)
	if err.Error() != "restore r1 failed" || CodeOf(err) != "virt-v2v-failed" || !errors.Is(err, inner) {
		t.Fatalf("%v %q", err, CodeOf(err))
	}
}

func TestRefusalsJoinTheirTextAndReportTheFirstCode(t *testing.T) {
	r := Refusals{New("plan-no-zone"), New("plan-no-vpc")}
	if r.Error() != "the plan names no zone; the plan names no VPC" {
		t.Fatalf("%q", r.Error())
	}
	if CodeOf(fmt.Errorf("x: %w", r)) != "plan-no-zone" {
		t.Fatal("first code expected")
	}
}

// Every message a person sees is made from the table, so every message has a code. This test finds the ones that are not:
// a call of errors.New or fmt.Errorf with a literal message in the code that makes refusals, warnings, failures and
// API, login and command errors. A literal that only wraps an error which already has a code is listed here.
func TestNoPersonFacingMessageIsMadeOutsideTheTable(t *testing.T) {
	allowedWraps := map[string]bool{
		"the plan was refused: %w": true, // wraps a refusal that has its own code
		"the restore was stopped before anything was written to the new volumes: the guest is %s. %w": true, // wraps a licence refusal
		"%w (restore %s)":                  true, // wraps the sentinel of restore-target-in-use with the restore that holds the name
		"there is no restore with that id": true, // a runner sentinel; the API shows restore-not-found
		"the restore has already finished": true, // a runner sentinel; the API shows restore-already-finished
		"restore %s: %w":                   true, // the list of tidy-up problems v2vd logs at start
	}
	dirs := []string{"../plan", "../engine", "../api", "../auth", "../runner", "../client", "../tlsutil", "../cli", "../moves", "../batch", "../vbr", "../hyperv", "../ocpv", "../classic", "../guestnet", "../../cmd/v2vd", "../sources", "../vpc/ipcheck.go", "../vpc/imagecheck.go"}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		files := []string{dir}
		if !strings.HasSuffix(dir, ".go") {
			files, _ = filepath.Glob(filepath.Join(dir, "*.go"))
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, _ := sel.X.(*ast.Ident)
				if pkg == nil || !((pkg.Name == "errors" && sel.Sel.Name == "New") || (pkg.Name == "fmt" && sel.Sel.Name == "Errorf")) {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, _ := strconv.Unquote(lit.Value)
				if !allowedWraps[text] {
					t.Errorf("%s: message %q is made outside the table; give it a code in internal/help", fset.Position(call.Pos()), text)
				}
				return true
			})
		}
	}
}

// Every code the program names in a call of help.Errorf, help.New, help.Wrap or help.Text must be in the table: an
// unknown code panics at the moment the message is made, which may be deep in a move.
func TestEveryCodeTheProgramNamesIsInTheTable(t *testing.T) {
	fset := token.NewFileSet()
	var files []string
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && filepath.Base(path) == "help" {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) < 20 {
		t.Fatalf("found only %d files", len(files))
	}
	calls := map[string]bool{"Errorf": true, "New": true, "Wrap": true, "Text": true}
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !calls[sel.Sel.Name] {
				return true
			}
			if pkg, _ := sel.X.(*ast.Ident); pkg == nil || pkg.Name != "help" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			code, _ := strconv.Unquote(lit.Value)
			if _, ok := Lookup(code); !ok {
				t.Errorf("%s: help.%s names code %q, which is not in the table", fset.Position(call.Pos()), sel.Sel.Name, code)
			}
			return true
		})
	}
}

func TestEveryAuthCodeIsInTheTableAndIsAnError(t *testing.T) {
	for _, code := range []string{"auth-header-missing", "auth-header-malformed", "token-not-iam", "token-not-rs256", "token-signature-invalid", "token-no-expiry", "token-expired",
		"token-wrong-account", "token-key-unknown", "token-no-account", "iam-keys-unreachable", "not-in-access-group", "access-group-check-failed",
		"access-group-token-failed", "access-group-unreachable", "access-group-missing", "access-group-check-http"} {
		e, ok := Lookup(code)
		if !ok || e.Kind != Error {
			t.Errorf("%s: in table %v, entry %+v", code, ok, e)
		}
	}
}

// Nothing saves the serial console output, so no message may say it is saved (#122).
func TestTargetNotAnsweringDoesNotClaimTheConsoleIsSaved(t *testing.T) {
	e, ok := Lookup("target-not-answering")
	if !ok || strings.Contains(strings.ToLower(e.Template), "saved") || strings.Contains(strings.ToLower(e.Template), "console") {
		t.Fatalf("%+v", e)
	}
}

// The warm refusal is shown when a plan is made as well as when a move starts, so it names no flag of one command.
func TestWarmNeedsVSphereFitsPlanTimeAndStartTime(t *testing.T) {
	text := Text("move-warm-needs-vsphere")
	if strings.Contains(text, "--warm") || strings.Contains(text, "Start this plan") {
		t.Fatalf("%q", text)
	}
}

// A listing is not a plan, so the message takes its subject from the caller.
func TestSourceNotConfiguredTakesItsSubjectFromTheCaller(t *testing.T) {
	text := Text("source-not-configured", "listing Veeam backups", "VBR", "VBR_URL")
	if !strings.HasPrefix(text, "listing Veeam backups") || strings.Contains(text, "this is a") {
		t.Fatalf("%q", text)
	}
}
