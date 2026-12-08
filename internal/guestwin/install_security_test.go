package guestwin

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/neil1taylor/vsphere-2-vpc/internal/guestinstall"
)

func TestAnExistingFolderWithALedgerIsRefusedUnlessItsOwnerAndAccessAreTheExpectedOnes(t *testing.T) {
	r := newInstallRig()
	if _, err := Install(r.o); err != nil {
		t.Fatal(err)
	}
	r.fs.untrusted = errors.New("owned by a user")
	if _, err := Install(r.o); err == nil || !strings.Contains(err.Error(), "owned by a user") {
		t.Fatalf("err = %v: a ledger anyone can write proves nothing", err)
	}
	if r.fs.mkdirs != 1 {
		t.Fatal("a refused install changed something")
	}
}

func TestAnExistingTrustedFolderWithALedgerIsReusedNotCreatedAgain(t *testing.T) {
	r := newInstallRig()
	_, _ = Install(r.o)
	if _, err := Install(r.o); err != nil {
		t.Fatal(err)
	}
	if r.fs.mkdirs != 1 {
		t.Fatalf("the folder was created %d times", r.fs.mkdirs)
	}
}

func TestUninstallRefusesALedgerThatNamesAnythingTheAgentDoesNotMake(t *testing.T) {
	for name, obj := range map[string]guestinstall.Object{
		"file outside":        {Kind: "file", Path: `C:\Windows\System32\cmd.exe`},
		"dir outside":         {Kind: "dir", Path: `C:\`},
		"dotdot":              {Kind: "file", Path: DataDir + `\..\..\Windows\x.dll`},
		"other service":       {Kind: KindService, Path: "WinDefend"},
		"other session":       {Kind: KindSession, Path: "NT Kernel Logger"},
		"journal not a drive": {Kind: KindJournal, Path: `C:\Windows`},
	} {
		r := newInstallRig()
		_, _ = Install(r.o)
		if err := record(r.o, obj); err != nil {
			t.Fatal(err)
		}
		before := r.everything()
		if _, err := Uninstall(r.o); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if !slices.Equal(before, r.everything()) || r.sess.stops != 0 {
			t.Errorf("%s: a refused uninstall removed something", name)
		}
	}
}

func TestOnlyAProtectedDaclOwnedBySystemOrAdministratorsIsTheExpectedOne(t *testing.T) {
	const dacl = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	for sddl, ok := range map[string]bool{
		"O:BA" + dacl:                  true,
		"O:SY" + dacl:                  true,
		"O:BU" + dacl:                  false, // owned by Users
		"O:S-1-5-21-1-2-3-1001" + dacl: false,
		"O:BAD:AI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)":                  false, // not protected
		"O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;BU)": false, // Users added
		"O:BAD:PAI(A;OICI;FA;;;BA)":                                 false, // SYSTEM missing
		dacl:                                                        false, // no owner
	} {
		if err := CheckProtectedSDDL(sddl); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok = %v", sddl, err, ok)
		}
	}
}

func TestRemovalAfterExitTakesOnlyPathsUnderTheDataFolder(t *testing.T) {
	if !UnderDir(DataDir, DataDir) || !UnderDir(DataDir, DataDir+`\v2v-guest.exe`) {
		t.Fatal("the folder and its files are under it")
	}
	for _, p := range []string{`C:\Windows\x`, DataDir + `-evil\x`, DataDir + `\..\x`, ``, `C:\ProgramData`} {
		if UnderDir(DataDir, p) {
			t.Errorf("%q is not under the data folder", p)
		}
	}
}

func TestUninstallChecksTheFolderBeforeItReadsTheLedgerOrRemovesAnything(t *testing.T) {
	r := newInstallRig()
	_, _ = Install(r.o)
	before := r.everything()
	r.fs.untrusted = errors.New("a file inside is a link")
	if _, err := Uninstall(r.o); err == nil || !strings.Contains(err.Error(), "a file inside is a link") {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(before, r.everything()) || r.sess.stops != 0 || len(r.svc.created) == 0 {
		t.Fatal("a refused uninstall removed something")
	}
}

func TestAnEntryInTheFolderMustBeOwnedBySystemOrAdministratorsAndGrantOnlyThem(t *testing.T) {
	for sddl, ok := range map[string]bool{
		"O:SYD:AI(A;ID;FA;;;SY)(A;ID;FA;;;BA)":                     true,
		"O:BAD:PAI(A;;FA;;;SY)(A;;FA;;;BA)":                        true,
		"O:BAD:AI(A;ID;FA;;;SY)(A;ID;FA;;;BA)(A;ID;0x1200a9;;;BU)": false, // Users may read
		"O:BAD:(A;;FA;;;WD)":                                       false, // Everyone
		"O:BUD:AI(A;ID;FA;;;SY)(A;ID;FA;;;BA)":                     false, // owned by Users
		"O:BA":                                                     false, // no access list: everyone has access
		"O:BAD:AI(A;ID;FA;;;SY)(A;ID;FA;;;AU)":                     false,
	} {
		if err := CheckEntrySDDL(sddl); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok = %v", sddl, err, ok)
		}
	}
}

func TestUninstallWithNoFolderDoesNotCheckAnything(t *testing.T) {
	r := newInstallRig()
	r.fs.untrusted = errors.New("must not be asked")
	if removed, err := Uninstall(r.o); err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
}
