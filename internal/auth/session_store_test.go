package auth

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newStoredSessions is newSessions with a records folder, and a restart that builds a second store on the same folder,
// as a new v2vd would.
func newStoredSessions(t *testing.T, dir string) (s *Sessions, iam *fakeIAM, c *clock, restart func() *Sessions) {
	t.Helper()
	s, iam, _, c = newSessions(t, "IBMid-1")
	cfg := s.cfg
	cfg.Dir = dir
	s = NewSessions(cfg)
	return s, iam, c, func() *Sessions { return NewSessions(cfg) }
}

// B-8 gap 4: a v2vd restart signed everyone out.
func TestSessionsSurviveARestart(t *testing.T) {
	s, _, _, restart := newStoredSessions(t, t.TempDir())
	sess, err := s.SignIn(context.Background(), secretKey)
	if err != nil {
		t.Fatal(err)
	}
	got, err := restart().Lookup(context.Background(), sess.Cookie)
	if err != nil {
		t.Fatalf("the session did not survive the restart: %v", err)
	}
	if got.CSRF != sess.CSRF || got.Identity != sess.Identity || !got.Expires.Equal(sess.Expires) {
		t.Errorf("restored %+v, want %+v", got, sess)
	}
}

func TestARestoredSessionStillEndsAtEightHours(t *testing.T) {
	s, iam, c, restart := newStoredSessions(t, t.TempDir())
	iam.tokenLife = 24 * time.Hour
	sess, _ := s.SignIn(context.Background(), secretKey)
	c.add(8*time.Hour - time.Second)
	if _, err := restart().Lookup(context.Background(), sess.Cookie); err != nil {
		t.Fatalf("still valid just before 8 hours: %v", err)
	}
	c.add(2 * time.Second)
	again := restart()
	if again.Count() != 0 {
		t.Error("an expired session must be dropped when the file is read")
	}
	_, err := again.Lookup(context.Background(), sess.Cookie)
	wantRefusal(t, err, 401, "not signed in")
}

func TestSignOutIsKeptAcrossARestart(t *testing.T) {
	s, _, _, restart := newStoredSessions(t, t.TempDir())
	sess, _ := s.SignIn(context.Background(), secretKey)
	s.SignOut(sess.Cookie)
	_, err := restart().Lookup(context.Background(), sess.Cookie)
	wantRefusal(t, err, 401, "not signed in")
}

func TestTheSessionFileIsEncryptedAndOnlyV2vdReadsIt(t *testing.T) {
	dir := t.TempDir()
	s, _, _, _ := newStoredSessions(t, dir)
	sess, _ := s.SignIn(context.Background(), secretKey)
	for _, name := range []string{sessionsFile, sessionsKeyFile} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v, want 0600", name, fi.Mode().Perm())
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, sessionsFile))
	for _, secret := range []string{sess.Cookie, sess.CSRF, "IBMid-1", "neil@example.com", secretKey} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the session file holds %q in the clear", secret)
		}
	}
	key, _ := os.ReadFile(filepath.Join(dir, sessionsKeyFile))
	if len(key) != 32 {
		t.Errorf("key is %d bytes, want 32", len(key))
	}
}

func TestAnUnreadableSessionFileStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	s, _, _, restart := newStoredSessions(t, dir)
	sess, _ := s.SignIn(context.Background(), secretKey)
	// a new key, as if the key file were lost: the old file cannot be read
	if err := os.Remove(filepath.Join(dir, sessionsKeyFile)); err != nil {
		t.Fatal(err)
	}
	again := restart()
	if again.Count() != 0 {
		t.Fatal("a file that cannot be read must give no sessions")
	}
	if _, err := again.Lookup(context.Background(), sess.Cookie); err == nil {
		t.Fatal("the old session must be gone")
	}
	if err := os.WriteFile(filepath.Join(dir, sessionsFile), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	third := restart()
	if _, err := third.SignIn(context.Background(), secretKey); err != nil {
		t.Fatalf("sign-in must work after a bad file: %v", err)
	}
}

// A sign-out whose save fails must not leave the signed-out session in the file, where a restart would bring it back:
// the file is deleted instead, so everyone signs in again.
func TestASignOutThatCannotBeSavedDeletesTheFile(t *testing.T) {
	dir := t.TempDir()
	s, _, _, restart := newStoredSessions(t, dir)
	var logged []string
	s.cfg.Log = func(line string) { logged = append(logged, line) }
	sess, _ := s.SignIn(context.Background(), secretKey)
	keyPath := filepath.Join(dir, sessionsKeyFile)
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	// a key that cannot be read makes the save fail
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(keyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	s.SignOut(sess.Cookie)
	if _, err := os.Stat(filepath.Join(dir, sessionsFile)); !os.IsNotExist(err) {
		t.Fatalf("the sessions file must be gone after a failed save of a sign-out: %v", err)
	}
	if len(logged) == 0 {
		t.Error("the failed save must be logged")
	}
	os.Remove(keyPath)
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = restart().Lookup(context.Background(), sess.Cookie)
	wantRefusal(t, err, 401, "not signed in")
}

// The file is replaced by a rename, so a write cut short leaves only a temporary file, which is never read.
func TestTheSessionFileIsReplacedWhole(t *testing.T) {
	dir := t.TempDir()
	s, _, _, restart := newStoredSessions(t, dir)
	sess, _ := s.SignIn(context.Background(), secretKey)
	if err := os.WriteFile(filepath.Join(dir, "."+sessionsFile+".cut-short"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := restart().Lookup(context.Background(), sess.Cookie); err != nil {
		t.Fatalf("a leftover temporary file must not affect the sessions: %v", err)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "."+sessionsFile+".") && e.Name() != "."+sessionsFile+".cut-short" {
			t.Errorf("a save left %s behind", e.Name())
		}
	}
}

// Review I-1: a copy of the data folder holds the key and the file, so the opened file must hold no usable cookie.
func TestTheOpenedSessionFileHoldsNoCookie(t *testing.T) {
	dir := t.TempDir()
	s, _, _, restart := newStoredSessions(t, dir)
	sess, _ := s.SignIn(context.Background(), secretKey)
	aead, err := sealer(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, sessionsFile))
	plain, err := aead.Open(nil, b[:aead.NonceSize()], b[aead.NonceSize():], nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), sess.Cookie) {
		t.Fatal("the opened file holds the cookie itself")
	}
	got, err := restart().Lookup(context.Background(), sess.Cookie)
	if err != nil || got.Cookie != sess.Cookie {
		t.Fatalf("a restored session must still be found by its cookie: %+v %v", got, err)
	}
}
