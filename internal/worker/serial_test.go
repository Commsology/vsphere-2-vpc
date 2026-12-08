package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestnet"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
)

// fakeBootTools makes a folder of stand-ins for the boot loader tools inside the guest. Each one appends its name and
// arguments to the log file. grubby keeps its kernel arguments in a state file, as one line per boot entry.
func fakeBootTools(t *testing.T, names ...string) (dir, log, state string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(t.TempDir(), "calls")
	state = filepath.Join(t.TempDir(), "grubby-args")
	for _, n := range names {
		body := "#!/bin/sh\necho \"" + n + " $*\" >> \"$FAKE_LOG\"\n"
		if n == "grubby" {
			// reading the entries is not a change, so only an update is logged
			body = "#!/bin/sh\ncase \"$1\" in --info=ALL) ;; *) echo \"grubby $*\" >> \"$FAKE_LOG\" ;; esac\n"
			body += `case "$1" in
--info=ALL) while IFS= read -r l; do echo "args=\"$l\""; done < "$FAKE_GRUBBY_STATE" ;;
--update-kernel=ALL) a=${2#--args=}
  # real grubby removes the arguments that have the same name before it adds the new ones
  awk -v a="$a" 'BEGIN{n=split(a,A," ");for(i=1;i<=n;i++){split(A[i],kv,"=");k[kv[1]]=1}}{o="";m=split($0,T," ");for(j=1;j<=m;j++){split(T[j],kv,"=");if(!(kv[1] in k))o=o (o==""?"":" ") T[j]}print o " " a}' "$FAKE_GRUBBY_STATE" > "$FAKE_GRUBBY_STATE.new" && mv "$FAKE_GRUBBY_STATE.new" "$FAKE_GRUBBY_STATE" ;;
esac
`
		}
		if err := writeStub(filepath.Join(dir, n), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, log, state
}

// runSerialFix runs guest-fix.sh against root with only the given boot tools on the path, and returns its output.
func runSerialFix(t *testing.T, root, tools, log, state string) string {
	t.Helper()
	script, err := scripts.ReadFile("scripts/guest-fix.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", string(script))
	cmd.Env = append(os.Environ(), "ROOT="+root, "PATH="+tools+":/usr/bin:/bin", "FAKE_LOG="+log, "FAKE_GRUBBY_STATE="+state)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "VVR_SERIAL_CONSOLE") {
		t.Errorf("the result goes to the file only, because virt-customize hides a command's output: %q", out)
	}
	return strings.TrimSpace(readOr(filepath.Join(root, serialResult)))
}

// effectiveCmdline is the kernel line grub would build: the defaults file, then the grub.d snippets, each sourced in turn.
func effectiveCmdline(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("sh", "-c", `. "$1/etc/default/grub"; for f in "$1"/etc/default/grub.d/*.cfg; do [ -e "$f" ] && . "$f"; done; printf '%s %s' "${GRUB_CMDLINE_LINUX-}" "${GRUB_CMDLINE_LINUX_DEFAULT-}"`, "_", root).CombinedOutput()
	if err != nil {
		t.Fatalf("defaults file does not source: %v\n%s", err, out)
	}
	return string(out)
}

func readOr(p string) string { b, _ := os.ReadFile(p); return string(b) }

const serialResult = "var/lib/v2v/serial-console.result"
const getty = "usr/lib/systemd/system/serial-getty@.service"
const gettyLink = "etc/systemd/system/getty.target.wants/serial-getty@ttyS0.service"

func ubuntuGuest(t *testing.T, cmdline string) string {
	root := t.TempDir()
	writeFile(t, root, "etc/default/grub", "GRUB_DEFAULT=0\nGRUB_CMDLINE_LINUX_DEFAULT=\"quiet splash\"\nGRUB_CMDLINE_LINUX=\""+cmdline+"\"\n")
	writeFile(t, root, getty, "[Unit]\n")
	return root
}

func TestSerialConsoleOnAnUbuntuLikeGuest(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	tools, log, state := fakeBootTools(t, "update-grub")
	out := runSerialFix(t, root, tools, log, state)
	if !strings.Contains(out, "VVR_SERIAL_CONSOLE=enabled") {
		t.Errorf("output %q", out)
	}
	if e := effectiveCmdline(t, root); !strings.Contains(e, "console=tty0 console=ttyS0,115200") || !strings.Contains(e, "quiet splash") {
		t.Errorf("kernel line %q", e)
	}
	if strings.TrimSpace(readOr(log)) != "update-grub" {
		t.Errorf("calls: %q", readOr(log))
	}
	if l, err := os.Readlink(filepath.Join(root, gettyLink)); err != nil || l != "/"+getty {
		t.Errorf("getty link = %q, %v", l, err)
	}
}

func TestSerialConsoleKeepsAnExistingConsoleArgument(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "console=tty1 nomodeset")
	tools, log, state := fakeBootTools(t, "update-grub")
	runSerialFix(t, root, tools, log, state)
	if e := effectiveCmdline(t, root); !strings.Contains(e, "console=tty1 nomodeset console=ttyS0,115200") || strings.Contains(e, "console=tty0") {
		t.Errorf("kernel line %q", e)
	}
}

func rockyGuest(t *testing.T) string {
	root := t.TempDir()
	writeFile(t, root, "etc/default/grub", "GRUB_CMDLINE_LINUX=\"crashkernel=auto rhgb quiet\"\n")
	writeFile(t, root, getty, "[Unit]\n")
	return root
}

func TestSerialConsoleOnARockyLikeGuest(t *testing.T) {
	t.Parallel()
	root := rockyGuest(t)
	tools, log, state := fakeBootTools(t, "grubby", "grub2-mkconfig")
	os.WriteFile(state, []byte("ro crashkernel=auto rhgb quiet\nro crashkernel=auto rhgb quiet\n"), 0o644)
	out := runSerialFix(t, root, tools, log, state)
	if !strings.Contains(out, "VVR_SERIAL_CONSOLE=enabled") {
		t.Errorf("output %q", out)
	}
	if !strings.Contains(readOr(log), "grubby --update-kernel=ALL --args=console=tty0 console=ttyS0,115200") {
		t.Errorf("calls: %q", readOr(log))
	}
	if strings.Contains(readOr(log), "grub2-mkconfig") {
		t.Errorf("grubby edits the boot entries; the config must not be regenerated: %q", readOr(log))
	}
	if g := readOr(filepath.Join(root, "etc/default/grub")); !strings.Contains(g, "console=ttyS0,115200") {
		t.Errorf("new kernels would not inherit it:\n%s", g)
	}
	if _, err := os.Readlink(filepath.Join(root, gettyLink)); err != nil {
		t.Error("serial-getty@ttyS0 not enabled")
	}
}

func TestSerialConsoleOnARockyGuestWithAConsoleKeepsIt(t *testing.T) {
	t.Parallel()
	root := rockyGuest(t)
	tools, log, state := fakeBootTools(t, "grubby")
	os.WriteFile(state, []byte("ro console=tty0 quiet\n"), 0o644)
	runSerialFix(t, root, tools, log, state)
	if got := strings.TrimSpace(readOr(state)); got != "ro quiet console=tty0 console=ttyS0,115200" {
		t.Errorf("boot entry args %q: real grubby drops the console= it is not given again", got)
	}
}

func TestSerialConsoleTwiceChangesNothingTheSecondTime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		root  func(*testing.T) string
		tools []string
	}{
		"ubuntu": {func(t *testing.T) string { return ubuntuGuest(t, "") }, []string{"update-grub"}},
		"rocky":  {rockyGuest, []string{"grubby"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run(name, func(t *testing.T) {
				root := tc.root(t)
				tools, log, state := fakeBootTools(t, tc.tools...)
				os.WriteFile(state, []byte("ro quiet\n"), 0o644)
				runSerialFix(t, root, tools, log, state)
				grub1, calls1, args1 := readOr(filepath.Join(root, "etc/default/grub")), readOr(log), readOr(state)
				out := runSerialFix(t, root, tools, log, state)
				if !strings.Contains(out, "VVR_SERIAL_CONSOLE=already") {
					t.Errorf("second output %q", out)
				}
				if readOr(filepath.Join(root, "etc/default/grub")) != grub1 || readOr(log) != calls1 || readOr(state) != args1 {
					t.Error("the second run changed something")
				}
			})
		})
	}
}

func TestSerialConsoleAlreadyOnTheKernelLineStillGetsTheGetty(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "etc/default/grub", "GRUB_CMDLINE_LINUX=\"\"\n")
	writeFile(t, root, "etc/default/grub.d/50-cloudimg-settings.cfg", "GRUB_CMDLINE_LINUX_DEFAULT=\"console=tty1 console=ttyS0\"\n")
	writeFile(t, root, getty, "[Unit]\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	out := runSerialFix(t, root, tools, log, state)
	if !strings.Contains(out, "VVR_SERIAL_CONSOLE=enabled") || readOr(log) != "" {
		t.Errorf("output %q calls %q", out, readOr(log))
	}
	if strings.Contains(readOr(filepath.Join(root, "etc/default/grub")), "ttyS0") {
		t.Error("the kernel line already has it; it must not be added again")
	}
	if _, err := os.Readlink(filepath.Join(root, gettyLink)); err != nil {
		t.Error("serial-getty@ttyS0 not enabled")
	}
}

func TestSerialConsoleSkipsAGuestWithoutSystemd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "etc/default/grub", "GRUB_CMDLINE_LINUX=\"\"\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	out := runSerialFix(t, root, tools, log, state)
	if !strings.Contains(out, "VVR_SERIAL_CONSOLE=skipped:") || strings.Contains(readOr(filepath.Join(root, "etc/default/grub")), "ttyS0") {
		t.Errorf("output %q", out)
	}
}

func TestSerialConsoleUndoesTheGrubEditWhenNoToolCanApplyIt(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "quiet")
	before := readOr(filepath.Join(root, "etc/default/grub"))
	tools, log, state := fakeBootTools(t)
	out := runSerialFix(t, root, tools, log, state)
	if !strings.Contains(out, "VVR_SERIAL_CONSOLE=failed:") {
		t.Errorf("output %q", out)
	}
	if readOr(filepath.Join(root, "etc/default/grub")) != before || fileExists(root, gettyLink) {
		t.Error("a failed attempt must leave the guest as it was")
	}
}

func TestFixGuestReportsTheSerialConsole(t *testing.T) {
	t.Parallel()
	for out, want := range map[string]struct {
		code string
		n    int
	}{
		"VVR_SERIAL_CONSOLE=enabled\n":        {"note-serial-console-enabled", 1},
		"VVR_SERIAL_CONSOLE=already\n":        {"", 0},
		"VVR_SERIAL_CONSOLE=skipped:no x\n":   {"serial-console-not-enabled", 1},
		"VVR_SERIAL_CONSOLE=failed:no tool\n": {"serial-console-not-enabled", 1},
		"":                                    {"serial-console-not-enabled", 1},
		"VVR_SERIAL_CONSOLE=odd\n":            {"serial-console-not-enabled", 1},
	} {
		s, _ := newSession(func(string) (string, error) { return out, nil })
		msgs, err := s.FixGuest(context.Background(), "vdb", GuestFix{})
		if err != nil || len(msgs) != want.n || (want.n == 1 && msgs[0].Code != want.code) {
			t.Errorf("%q: msgs %v err %v", out, msgs, err)
		}
	}
	if e, ok := help.Lookup("note-serial-console-enabled"); !ok || e.Kind != help.Note {
		t.Error("the note is not in the help table")
	}
	if e, ok := help.Lookup("serial-console-not-enabled"); !ok || e.Kind != help.Warning {
		t.Error("the warning is not in the help table")
	}
}

func TestSerialConsoleKeepsEveryExistingConsoleOnGrubbyEntriesInOrder(t *testing.T) {
	t.Parallel()
	root := rockyGuest(t)
	tools, log, state := fakeBootTools(t, "grubby")
	os.WriteFile(state, []byte("ro console=tty1 quiet console=hvc0\nro console=tty1 console=hvc0\n"), 0o644)
	runSerialFix(t, root, tools, log, state)
	for _, l := range strings.Split(strings.TrimSpace(readOr(state)), "\n") {
		if !strings.HasSuffix(l, "console=tty1 console=hvc0 console=ttyS0,115200") || strings.Count(l, "console=") != 3 {
			t.Errorf("entry %q", l)
		}
	}
}

func TestSerialConsoleHandlesTrailingCommentsAndUnquotedValues(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{
		"comment":    `GRUB_CMDLINE_LINUX="quiet"   # from the installer`,
		"unquoted":   `GRUB_CMDLINE_LINUX=quiet`,
		"single":     `GRUB_CMDLINE_LINUX='quiet "x"'`,
		"export":     `export GRUB_CMDLINE_LINUX="quiet"`,
		"indented":   `  GRUB_CMDLINE_LINUX="quiet"  `,
		"no newline": `GRUB_CMDLINE_LINUX="quiet"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				content := line + "\n"
				if name == "no newline" {
					content = line
				}
				writeFile(t, root, "etc/default/grub", content)
				writeFile(t, root, getty, "[Unit]\n")
				tools, log, state := fakeBootTools(t, "update-grub")
				res := runSerialFix(t, root, tools, log, state)
				if res != "VVR_SERIAL_CONSOLE=enabled" {
					t.Fatalf("result %q", res)
				}
				if e := effectiveCmdline(t, root); !strings.Contains(e, "quiet") || !strings.Contains(e, "console=tty0 console=ttyS0,115200") {
					t.Errorf("kernel line %q", e)
				}
			})
		})
	}
}

func TestSerialConsoleRollsBackWhenAGrubDSnippetOverridesTheEdit(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "quiet")
	writeFile(t, root, "etc/default/grub.d/90-override.cfg", "GRUB_CMDLINE_LINUX=\"fixed\"\n")
	before := readOr(filepath.Join(root, "etc/default/grub"))
	tools, log, state := fakeBootTools(t, "update-grub")
	res := runSerialFix(t, root, tools, log, state)
	if !strings.HasPrefix(res, "VVR_SERIAL_CONSOLE=skipped:") || !strings.Contains(res, "GRUB_CMDLINE_LINUX") {
		t.Errorf("result %q", res)
	}
	if readOr(filepath.Join(root, "etc/default/grub")) != before || readOr(log) != "" || fileExists(root, gettyLink) {
		t.Error("nothing may change when the kernel line cannot be edited")
	}
}

func TestSerialConsoleNeverEditsTheDefaultsFileWhenTheBackupFails(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "net.ifnames=0 quiet")
	before := readOr(filepath.Join(root, "etc/default/grub"))
	tools, log, state := fakeBootTools(t, "update-grub", "cp")
	writeStub(filepath.Join(tools, "cp"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	res := runSerialFix(t, root, tools, log, state)
	if !strings.HasPrefix(res, "VVR_SERIAL_CONSOLE=failed:") || !strings.Contains(res, "back up") {
		t.Errorf("result %q", res)
	}
	if readOr(filepath.Join(root, "etc/default/grub")) != before || readOr(log) != "" {
		t.Error("the defaults file must be untouched and the boot menu not rebuilt")
	}
}

func TestSerialConsoleRestoresTheDefaultsFileWhenUpdateGrubFails(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "quiet")
	before := readOr(filepath.Join(root, "etc/default/grub"))
	tools, log, state := fakeBootTools(t, "update-grub")
	writeStub(filepath.Join(tools, "update-grub"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	res := runSerialFix(t, root, tools, log, state)
	if !strings.HasPrefix(res, "VVR_SERIAL_CONSOLE=failed:") {
		t.Errorf("result %q", res)
	}
	if readOr(filepath.Join(root, "etc/default/grub")) != before || fileExists(root, gettyLink) {
		t.Error("a failed update must leave the guest as it was")
	}
}

func TestSerialConsolePutsSerialLastWhenTheConsoleIsInTheDefaultLine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "etc/default/grub", "GRUB_CMDLINE_LINUX=\"\"\nGRUB_CMDLINE_LINUX_DEFAULT=\"console=tty1 quiet\"\n")
	writeFile(t, root, getty, "[Unit]\n")
	tools, log, state := fakeBootTools(t, "update-grub")
	runSerialFix(t, root, tools, log, state)
	if e := effectiveCmdline(t, root); !strings.HasSuffix(strings.TrimSpace(e), "console=tty1 quiet console=ttyS0,115200") {
		t.Errorf("kernel line %q: ttyS0 must come last", e)
	}
}

func TestSerialConsoleSkipsAMaskedGetty(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	os.MkdirAll(filepath.Join(root, "etc/systemd/system"), 0o755)
	os.Symlink("/dev/null", filepath.Join(root, "etc/systemd/system/serial-getty@ttyS0.service"))
	tools, log, state := fakeBootTools(t, "update-grub")
	if res := runSerialFix(t, root, tools, log, state); !strings.HasPrefix(res, "VVR_SERIAL_CONSOLE=skipped:") {
		t.Errorf("result %q", res)
	}
}

func TestSerialConsoleIgnoresGrubbyThatManagesNoEntries(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	tools, log, state := fakeBootTools(t, "grubby", "update-grub")
	os.WriteFile(state, nil, 0o644)
	if res := runSerialFix(t, root, tools, log, state); res != "VVR_SERIAL_CONSOLE=enabled" || !strings.Contains(readOr(log), "update-grub") {
		t.Errorf("result %q calls %q", res, readOr(log))
	}
}

func TestSerialConsoleSkipsWhenGrub2MkconfigHasNoConfigFileToWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "etc/default/grub", "GRUB_CMDLINE_LINUX=\"quiet\"\n")
	writeFile(t, root, getty, "[Unit]\n")
	tools, log, state := fakeBootTools(t, "grub2-mkconfig")
	before := readOr(filepath.Join(root, "etc/default/grub"))
	if res := runSerialFix(t, root, tools, log, state); !strings.HasPrefix(res, "VVR_SERIAL_CONSOLE=skipped:") || readOr(filepath.Join(root, "etc/default/grub")) != before {
		t.Errorf("result %q", res)
	}
	writeFile(t, root, "boot/grub2/grub.cfg", "x")
	if res := runSerialFix(t, root, tools, log, state); res != "VVR_SERIAL_CONSOLE=enabled" || !strings.Contains(readOr(log), "grub2-mkconfig -o /boot/grub2/grub.cfg") {
		t.Errorf("result %q calls %q", res, readOr(log))
	}
}

// fix-guest.sh gets the result back through virt-cat, because virt-customize does not print what a command prints.
func TestFixGuestScriptReadsTheSerialResultBackFromTheGuest(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", GuestFix{}); err != nil {
		t.Fatal(err)
	}
	bin, _ := fakeVirtCustomize(t) // prints nothing, like the real one
	catArgs := filepath.Join(bin, "cat-args")
	writeStub(filepath.Join(bin, "virt-cat"), []byte("#!/bin/sh\ncase \"$*\" in *serial-console.result) echo \"$@\" > '"+catArgs+"'; printf 'VVR_SERIAL_CONSOLE=enabled\\n' ;; *) exit 1 ;; esac\n"), 0o755)
	cmd := exec.Command("bash", "-c", r.last())
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "VVR_SERIAL_CONSOLE=enabled" {
		t.Fatalf("out %q err %v", out, err)
	}
	if got := strings.TrimSpace(readOr(catArgs)); got != "-a /dev/vdb /var/lib/v2v/serial-console.result" {
		t.Errorf("virt-cat args %q", got)
	}
	s2, _ := newSession(func(string) (string, error) { return string(out), nil })
	msgs, _ := s2.FixGuest(context.Background(), "vdb", GuestFix{})
	if len(msgs) != 1 || msgs[0].Code != "note-serial-console-enabled" {
		t.Errorf("msgs %v", msgs)
	}
}

func TestFixGuestScriptReportsAResultItCannotReadBack(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	s.FixGuest(context.Background(), "vdb", GuestFix{})
	bin, _ := fakeVirtCustomize(t)
	writeStub(filepath.Join(bin, "virt-cat"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	cmd := exec.Command("bash", "-c", r.last())
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	out, err := cmd.Output()
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(out)), "VVR_SERIAL_CONSOLE=failed:") {
		t.Fatalf("out %q err %v", out, err)
	}
}

// runFixGuestWithResult runs the fix-guest script with a fake virt-customize that logs each call on one line, and a
// virt-cat that gives back result. It returns the logged calls.
func runFixGuestWithResult(t *testing.T, fix GuestFix, result string) []string {
	t.Helper()
	s, r := newSession(func(string) (string, error) { return "", nil })
	if _, err := s.FixGuest(context.Background(), "vdb", fix); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	writeStub(filepath.Join(bin, "virt-customize"), []byte("#!/bin/sh\necho \"$*\" >> '"+calls+"'\n"), 0o755)
	writeStub(filepath.Join(bin, "virt-cat"), []byte("#!/bin/sh\nprintf '%s\\n' '"+result+"'\n"), 0o755)
	cmd := exec.Command("bash", "-c", r.last())
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return strings.Split(strings.TrimSpace(readOr(calls)), "\n")
}

func TestSerialStepThatChangedSomethingRelabelsTheGuest(t *testing.T) {
	t.Parallel()
	calls := runFixGuestWithResult(t, GuestFix{}, "VVR_SERIAL_CONSOLE=enabled")
	if len(calls) != 2 || calls[1] != "-a /dev/vdb --selinux-relabel" || strings.Contains(calls[0], "--selinux-relabel") {
		t.Errorf("calls %q", calls)
	}
}

func TestGuestWhereNothingChangedGetsNoRelabel(t *testing.T) {
	t.Parallel()
	for _, res := range []string{"VVR_SERIAL_CONSOLE=already", "VVR_SERIAL_CONSOLE=skipped:x", "VVR_SERIAL_CONSOLE=failed:x"} {
		if calls := runFixGuestWithResult(t, GuestFix{}, res); len(calls) != 1 || strings.Contains(calls[0], "--selinux-relabel") {
			t.Errorf("%s: calls %q", res, calls)
		}
	}
}

func TestNoSecondRelabelWhenNetworkFilesAlreadyRelabelled(t *testing.T) {
	t.Parallel()
	net := guestnet.Result{Remove: []string{"/etc/udev/rules.d/70-x.rules"}}
	calls := runFixGuestWithResult(t, GuestFix{Net: net}, "VVR_SERIAL_CONSOLE=enabled")
	if len(calls) != 1 || !strings.Contains(calls[0], "--selinux-relabel") {
		t.Errorf("calls %q", calls)
	}
}

func TestSerialConsoleSaysTheKernelArgumentWasAddedWhenTheGettyFails(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	tools, log, state := fakeBootTools(t, "update-grub", "ln")
	writeStub(filepath.Join(tools, "ln"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	res := runSerialFix(t, root, tools, log, state)
	if !strings.HasPrefix(res, "VVR_SERIAL_CONSOLE=failed:") || !strings.Contains(res, "kernel argument was added") || !strings.Contains(res, "login was not enabled") {
		t.Errorf("result %q", res)
	}
}

func TestSerialConsoleLeavesNoStaleResultWhenItCannotWriteOne(t *testing.T) {
	t.Parallel()
	root := ubuntuGuest(t, "")
	writeFile(t, root, serialResult, "VVR_SERIAL_CONSOLE=enabled\n")
	tools, log, state := fakeBootTools(t, "update-grub", "mkdir")
	writeStub(filepath.Join(tools, "mkdir"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if res := runSerialFix(t, root, tools, log, state); res != "" {
		t.Errorf("a stale result was left: %q", res)
	}
}

func TestFixGuestScriptWarnsAndSucceedsWhenTheRelabelFails(t *testing.T) {
	t.Parallel()
	s, r := newSession(func(string) (string, error) { return "", nil })
	s.FixGuest(context.Background(), "vdb", GuestFix{})
	bin := t.TempDir()
	writeStub(filepath.Join(bin, "virt-customize"), []byte("#!/bin/sh\ncase \"$*\" in *--selinux-relabel*) exit 1 ;; esac\n"), 0o755)
	writeStub(filepath.Join(bin, "virt-cat"), []byte("#!/bin/sh\necho VVR_SERIAL_CONSOLE=enabled\n"), 0o755)
	cmd := exec.Command("bash", "-c", r.last())
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "V2V_NET_DIR="+t.TempDir()+"/net")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("a failed relabel must not fail the script: %v", err)
	}
	s2, _ := newSession(func(string) (string, error) { return string(out), nil })
	msgs, _ := s2.FixGuest(context.Background(), "vdb", GuestFix{})
	if len(msgs) != 2 || msgs[0].Code != "note-serial-console-enabled" || msgs[1].Code != "serial-console-relabel-failed" {
		t.Errorf("out %q msgs %v", out, msgs)
	}
	if e, ok := help.Lookup("serial-console-relabel-failed"); !ok || e.Kind != help.Warning {
		t.Error("the warning is not in the help table")
	}
}
