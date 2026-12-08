package worker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/neil1taylor/vsphere-2-vpc/internal/plan"
)

func testKey(t *testing.T) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(b)
}

var bmServer = BMServer{IP: "10.250.202.10", Login: "root"}

// bmReply answers the bare metal scripts the way a worker would.
func bmReply(start string) func(string) (string, error) {
	return func(script string) (string, error) {
		switch {
		case strings.Contains(script, "# bm-start.sh"):
			return start, nil
		case strings.Contains(script, "# bm-attach.sh"):
			return "attached bmd0\nattached bmd1\n", nil
		}
		return "", nil
	}
}

const twoDrives = "drive=/dev/nvme0n1 480103981056\ndrive=/dev/nvme1n1 3840755982336\ndrive=/dev/nvme2n1 3840755982336\n"

func TestStartServerSendsTheKeyOnStandardInputOnly(t *testing.T) {
	key := testKey(t)
	s, r := newSession(bmReply(twoDrives))
	got, err := s.StartServer(context.Background(), bmServer, key, []byte("\x7fELF agent"), []plan.BareMetalDisk{{DiskKey: 2000, Drive: 0, DriveGB: 480}, {DiskKey: 2001, Drive: 2, DriveGB: 3840}})
	if err != nil {
		t.Fatal(err)
	}
	for i, sc := range r.scripts {
		if strings.Contains(sc, "PRIVATE KEY") {
			t.Fatalf("script %d carries the key in its text", i)
		}
	}
	if !strings.Contains(r.inputs[0], "PRIVATE KEY") || !strings.Contains(r.scripts[0], "# bm-key.sh") {
		t.Fatalf("the key did not go first, on standard input: %q", r.scripts[0][:80])
	}
	want := []BMDrive{{Path: "/dev/nvme0n1", SizeBytes: 480103981056}, {Path: "/dev/nvme1n1", SizeBytes: 3840755982336}, {Path: "/dev/nvme2n1", SizeBytes: 3840755982336}}
	if len(got.Drives) != 3 || got.Drives[0] != want[0] || got.Drives[2] != want[2] {
		t.Fatalf("drives %+v", got.Drives)
	}
	if got.ReleaseRetried {
		t.Fatal("retried with no retry line")
	}
	prep := r.last()
	if !strings.Contains(prep, "# bm-prepare.sh") || !strings.Contains(prep, "DRIVES='/dev/nvme0n1 /dev/nvme2n1'") {
		t.Fatalf("prepare must name only the drives the plan uses: %s", prep[:200])
	}
}

func TestStartServerReportsTheRetriedRelease(t *testing.T) {
	s, _ := newSession(bmReply("release-retried\n" + twoDrives))
	got, err := s.StartServer(context.Background(), bmServer, testKey(t), []byte("agent"), []plan.BareMetalDisk{{DiskKey: 1, Drive: 0}})
	if err != nil || !got.ReleaseRetried {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestStartServerRefuses(t *testing.T) {
	key := testKey(t)
	for name, c := range map[string]struct {
		srv   BMServer
		key   []byte
		disks []plan.BareMetalDisk
		start string
	}{
		"no address":              {BMServer{Login: "root"}, key, []plan.BareMetalDisk{{Drive: 0}}, twoDrives},
		"a host name":             {BMServer{IP: "server;rm", Login: "root"}, key, []plan.BareMetalDisk{{Drive: 0}}, twoDrives},
		"a strange login":         {BMServer{IP: "10.0.0.1", Login: "root -oProxyCommand=x"}, key, []plan.BareMetalDisk{{Drive: 0}}, twoDrives},
		"not a private key":       {bmServer, []byte("not a key"), []plan.BareMetalDisk{{Drive: 0}}, twoDrives},
		"no boot disk":            {bmServer, key, []plan.BareMetalDisk{{Drive: 1}}, twoDrives},
		"a drive not there":       {bmServer, key, []plan.BareMetalDisk{{Drive: 0}, {DiskKey: 2, Drive: 3}}, twoDrives},
		"no drive listed":         {bmServer, key, []plan.BareMetalDisk{{Drive: 0}}, "release done\n"},
		"two disks on drive":      {bmServer, key, []plan.BareMetalDisk{{Drive: 0}, {DiskKey: 1, Drive: 1}, {DiskKey: 2, Drive: 1}}, twoDrives},
		"a drive of another size": {bmServer, key, []plan.BareMetalDisk{{Drive: 0, DriveGB: 480}, {DiskKey: 1, Drive: 1, DriveGB: 960}}, twoDrives},
	} {
		s, r := newSession(bmReply(c.start))
		if _, err := s.StartServer(context.Background(), c.srv, c.key, []byte("agent"), c.disks); err == nil {
			t.Errorf("%s: accepted", name)
		}
		for _, sc := range r.scripts {
			if strings.Contains(sc, "# bm-prepare.sh") {
				t.Errorf("%s: the drives were prepared", name)
			}
		}
	}
}

func TestAttachDrivesNamesTheJoinedDevices(t *testing.T) {
	s, r := newSession(bmReply(""))
	srv := bmServer
	srv.Drives = []BMDrive{{Path: "/dev/nvme0n1"}, {Path: "/dev/nvme1n1"}}
	disks := []plan.Disk{{Key: 2000, Name: "Hard disk 1", Role: plan.RoleBoot, SizeBytes: 100 << 30}, {Key: 2001, Name: "Hard disk 2", SizeBytes: 200 << 30}}
	got, err := s.AttachDrives(context.Background(), srv, disks, []plan.BareMetalDisk{{DiskKey: 2000, Drive: 0}, {DiskKey: 2001, Drive: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if got["Hard disk 1"].Name != "bmd0" || got["Hard disk 2"].Name != "bmd1" {
		t.Fatalf("got %+v", got)
	}
	// the reader is given "/dev/" + the name, and the name passes the conversion step's device check
	for _, d := range got {
		if !deviceRE.MatchString(d.Name) {
			t.Fatalf("%q fails the device check", d.Name)
		}
	}
	if sc := r.last(); !strings.Contains(sc, "DRIVES='0=/dev/nvme0n1 1=/dev/nvme1n1'") {
		t.Fatalf("script %s", sc[:200])
	}
}

func TestAttachDrivesRefusesALoginThatIsNotRoot(t *testing.T) {
	s, r := newSession(bmReply(""))
	srv := BMServer{IP: "10.0.0.1", Login: "vpcuser", Drives: []BMDrive{{Path: "/dev/nvme0n1"}}}
	_, err := s.AttachDrives(context.Background(), srv, []plan.Disk{{Key: 1, Name: "a", Role: plan.RoleBoot}}, []plan.BareMetalDisk{{DiskKey: 1}})
	if err == nil || !strings.Contains(err.Error(), "vpcuser") || len(r.scripts) != 0 {
		t.Fatalf("err %v, scripts %d", err, len(r.scripts))
	}
}

func TestMatchDrivesRefuses(t *testing.T) {
	drives := []BMDrive{{Path: "/dev/nvme0n1"}, {Path: "/dev/nvme1n1"}}
	boot := plan.Disk{Key: 1, Name: "a", Role: plan.RoleBoot}
	data := plan.Disk{Key: 2, Name: "b"}
	for name, c := range map[string]struct {
		disks []plan.Disk
		bm    []plan.BareMetalDisk
	}{
		"a disk with no drive":      {[]plan.Disk{boot, data}, []plan.BareMetalDisk{{DiskKey: 1}}},
		"the boot disk not drive 0": {[]plan.Disk{boot, data}, []plan.BareMetalDisk{{DiskKey: 1, Drive: 1}, {DiskKey: 2, Drive: 0}}},
		"a data disk on drive 0":    {[]plan.Disk{boot, data}, []plan.BareMetalDisk{{DiskKey: 1}, {DiskKey: 2}}},
		"a drive the server lacks":  {[]plan.Disk{boot, data}, []plan.BareMetalDisk{{DiskKey: 1}, {DiskKey: 2, Drive: 2}}},
		"an entry for no disk":      {[]plan.Disk{boot}, []plan.BareMetalDisk{{DiskKey: 1}, {DiskKey: 9, Drive: 7}}},
		"a negative drive":          {[]plan.Disk{boot, data}, []plan.BareMetalDisk{{DiskKey: 1}, {DiskKey: 2, Drive: -1}}},
	} {
		if _, err := matchDrives(drives, c.disks, c.bm); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A plan file is input: AttachDrives must refuse a drive entry the server or the plan does not have, never index past
// the server's drives.
func TestAttachDrivesRefusesADriveEntryOutsideTheServer(t *testing.T) {
	s := &Session{}
	srv := BMServer{IP: "10.0.0.5", Login: "root", Drives: []BMDrive{{Path: "/dev/nvme0n1"}}}
	boot := plan.Disk{Key: 1, Name: "a", Role: plan.RoleBoot}
	for name, bm := range map[string][]plan.BareMetalDisk{
		"an entry for no disk": {{DiskKey: 1}, {DiskKey: 9, Drive: 7}},
		"a negative drive":     {{DiskKey: 1}, {DiskKey: 9, Drive: -1}},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: panicked: %v", name, r)
				}
			}()
			if _, err := s.AttachDrives(context.Background(), srv, []plan.Disk{boot}, bm); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}()
	}
}

func TestWriteHeadDetachAndStopRunTheirScripts(t *testing.T) {
	s, r := newSession(bmReply(""))
	ctx := context.Background()
	if err := s.WriteHead(ctx, bmServer); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.last(), "# bm-head.sh") || !strings.Contains(r.last(), "SERVER='10.250.202.10'") {
		t.Fatal("WriteHead ran something else")
	}
	if err := s.DetachDrives(ctx); err != nil || !strings.Contains(r.last(), "# bm-detach.sh") {
		t.Fatalf("detach: %v", err)
	}
	if err := s.StopAgent(ctx, bmServer); err != nil || !strings.Contains(r.last(), "# bm-agent-stop.sh") {
		t.Fatalf("stop: %v", err)
	}
}

func TestCheckDrives(t *testing.T) {
	for out, want := range map[string]string{
		"ok\n":                         "",
		"server-unreachable timed out": "does not answer SSH",
		"agent-stopped\n":              "copy agent",
		"tunnel-down 1 ssh: connection refused\n": "drive 1",
		"nbd-down 0\n": "drive 0",
	} {
		s, _ := newSession(func(string) (string, error) { return out, nil })
		err := s.CheckDrives(context.Background(), bmServer)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", out, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: got %v, want %q", out, err, want)
		}
	}
	s, _ := newSession(func(string) (string, error) { return "server-unreachable x", nil })
	if err := s.CheckDrives(context.Background(), bmServer); !errors.Is(err, ErrServerUnreachable) {
		t.Fatalf("got %v", err)
	}
}

// D141 to D145: a server whose image cannot free its drive by the pivot starts the tool's environment by kexec, with
// a fresh marker; the first login is the image's user, and every later script logs in as root.
func TestStartServerStartsTheEnvironmentByKexec(t *testing.T) {
	s, r := newSession(bmReply(twoDrives))
	srv := BMServer{IP: "10.250.201.10", Login: "vpcuser", Kexec: true}
	if _, err := s.StartServer(context.Background(), srv, testKey(t), []byte("agent"), []plan.BareMetalDisk{{DiskKey: 1, Drive: 0}}); err != nil {
		t.Fatal(err)
	}
	var start, prep string
	for _, sc := range r.scripts {
		switch {
		case strings.Contains(sc, "# bm-start.sh"):
			start = sc
		case strings.Contains(sc, "# bm-prepare.sh"):
			prep = sc
		}
	}
	if !strings.Contains(start, "KEXEC='1'\n") || !strings.Contains(start, "LOGIN='vpcuser'\n") || !regexp.MustCompile(`\nMARKER='[0-9a-f]{32}'\n`).MatchString(start) {
		t.Fatalf("start script header: %s", start[:300])
	}
	if !strings.Contains(prep, "LOGIN='root'\n") {
		t.Fatalf("prepare does not log in as root: %s", prep[:300])
	}
}

func TestStartServerPivotKeepsTheUbuntuStart(t *testing.T) {
	s, r := newSession(bmReply(twoDrives))
	if _, err := s.StartServer(context.Background(), bmServer, testKey(t), []byte("agent"), []plan.BareMetalDisk{{DiskKey: 1, Drive: 0}}); err != nil {
		t.Fatal(err)
	}
	for _, sc := range r.scripts {
		if strings.Contains(sc, "# bm-start.sh") && (strings.Contains(sc, "\nKEXEC=") || strings.Contains(sc, "\nMARKER=")) {
			t.Fatalf("the pivot start carries kexec settings: %s", sc[:300])
		}
	}
	// the pivot keeps the image's own login, so it needs root (S-354: RHEL's is vpcuser)
	if _, err := s.StartServer(context.Background(), BMServer{IP: "10.250.201.10", Login: "vpcuser"}, testKey(t), []byte("agent"), []plan.BareMetalDisk{{DiskKey: 1, Drive: 0}}); err == nil {
		t.Fatal("a pivot with a login that is not root was accepted")
	}
}

// D146: an environment that never answered is ErrEnvNotUp, which the engine recovers from by a reinitialize.
func TestStartServerSaysWhenTheEnvironmentDidNotComeUp(t *testing.T) {
	s, _ := newSession(func(script string) (string, error) {
		if strings.Contains(script, "# bm-start.sh") {
			return "", errors.New("exit 4: bm-start: env-not-up: the tool's environment did not answer")
		}
		return "", nil
	})
	srv := BMServer{IP: "10.250.201.10", Login: "vpcuser", Kexec: true}
	_, err := s.StartServer(context.Background(), srv, testKey(t), []byte("agent"), []plan.BareMetalDisk{{DiskKey: 1, Drive: 0}})
	if !errors.Is(err, ErrEnvNotUp) {
		t.Fatalf("got %v", err)
	}
}

func TestDiscardPastGivesTheServerEachDriveWithItsSourceSize(t *testing.T) {
	s, r := newSession(bmReply(""))
	srv := bmServer
	srv.Drives = []BMDrive{{Path: "/dev/nvme0n1", SizeBytes: 480e9}, {Path: "/dev/nvme1n1", SizeBytes: 7680e9}}
	disks := []plan.Disk{{Key: 2000, Name: "a", SizeBytes: 10 << 30}, {Key: 2001, Name: "b", SizeBytes: 2 << 30}}
	bm := []plan.BareMetalDisk{{DiskKey: 2000, Drive: 0}, {DiskKey: 2001, Drive: 1}}
	if err := s.DiscardPast(context.Background(), srv, disks, bm); err != nil {
		t.Fatal(err)
	}
	last := r.last()
	if !strings.Contains(last, "# bm-discard.sh") || !strings.Contains(last, "SPECS='/dev/nvme0n1=10737418240 /dev/nvme1n1=2147483648'") {
		t.Fatalf("ran %q", last)
	}
	srv.Drives = srv.Drives[:1]
	if err := s.DiscardPast(context.Background(), srv, disks, bm); err == nil {
		t.Fatal("accepted a disk on a drive the server does not have")
	}
	if err := s.DiscardPast(context.Background(), srv, disks[:1], []plan.BareMetalDisk{{DiskKey: 9, Drive: 0}}); err == nil {
		t.Fatal("accepted a drive entry for a disk the plan does not have")
	}
}

// The drive of a disk is found by the disk's name; an entry saved with a key only is read by key (#461).
func TestMatchDrivesGoesByNameAndReadsAKeyOnlyEntry(t *testing.T) {
	drives := []BMDrive{{Path: "/dev/nvme0n1", SizeBytes: 5}, {Path: "/dev/nvme1n1", SizeBytes: 6}}
	disks := []plan.Disk{{Name: "a", Role: plan.RoleBoot}, {Name: "b"}}
	got, err := matchDrives(drives, disks, []plan.BareMetalDisk{{Disk: "a", Drive: 0}, {Disk: "b", Drive: 1}})
	if err != nil || got["a"].Name != "bmd0" || got["b"].Name != "bmd1" {
		t.Fatalf("by name: %v %+v", err, got)
	}
	keyed := []plan.Disk{{Key: 1, Name: "a", Role: plan.RoleBoot}, {Key: 2, Name: "b"}}
	got, err = matchDrives(drives, keyed, []plan.BareMetalDisk{{DiskKey: 1, Drive: 0}, {DiskKey: 2, Drive: 1}})
	if err != nil || got["b"].Name != "bmd1" {
		t.Fatalf("by key: %v %+v", err, got)
	}
	if _, err := matchDrives(drives, disks, []plan.BareMetalDisk{{Disk: "a", Drive: 0}, {Disk: "c", Drive: 1}}); err == nil {
		t.Error("an entry for a disk the plan does not have was accepted")
	}
}
