package guestlink

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveFileCarriesItsSettingsAfterTheBinary(t *testing.T) {
	bin := []byte("\x7fELF pretend binary")
	s := Settings{MoveID: "m-1", WorkerAddr: "10.1.2.3:9443", WorkerFingerprint: "AA:BB", ClientCertPEM: "c", ClientKeyPEM: "k", Streams: 2}
	file := Append(bin, s)
	got, base, err := Extract(file)
	if err != nil {
		t.Fatal(err)
	}
	if got != s {
		t.Fatalf("got %+v", got)
	}
	if string(base) != string(bin) {
		t.Fatalf("binary changed: %q", base)
	}
}

func TestExtractRefusesAFileWithNoSettings(t *testing.T) {
	if _, _, err := Extract([]byte("just a binary")); err == nil {
		t.Fatal("want an error")
	}
}

func TestWriteMoveFileIsOwnerOnlyAndExecutable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent")
	if err := WriteFile(p, Append([]byte("x"), Settings{MoveID: "m"})); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
}

func TestSettingsStringNeverShowsTheKey(t *testing.T) {
	s := Settings{ClientKeyPEM: "SECRETKEY"}
	if out := s.String(); strings.Contains(out, "SECRETKEY") {
		t.Fatal(out)
	}
}
