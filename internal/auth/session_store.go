package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// The sessions file and its key sit in the records folder (v2vd's data directory), so a restart of v2vd keeps every
// sign-in. The file is sealed with AES-256-GCM under a key made at the first start and kept in a 0600 file beside it.
// A file that cannot be read (a lost key, a damaged file) gives no sessions: people sign in again.
const (
	sessionsFile    = "sessions.enc"
	sessionsKeyFile = "sessions.key"
)

// storedSession is a Session as it is written to the file. It holds the SHA-256 of the cookie, never the cookie, so a
// copy of the data folder (which holds the key too) gives no session that can be used.
type storedSession struct {
	CookieHash string    `json:"cookieHash"`
	CSRF       string    `json:"csrf"`
	IAMID      string    `json:"iamId"`
	Email      string    `json:"email,omitempty"`
	AccountID  string    `json:"accountId,omitempty"`
	Expires    time.Time `json:"expires"`
}

// sessionKey reads the key, or makes and writes it when there is none.
func sessionKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, sessionsKeyFile)
	key, err := os.ReadFile(path)
	if err == nil && len(key) == 32 {
		return key, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(path, key); err != nil {
		return nil, err
	}
	return key, nil
}

func sealer(dir string) (cipher.AEAD, error) {
	key, err := sessionKey(dir)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// cookieHash is the key a session is kept under, in memory and in the file.
func cookieHash(cookie string) string {
	sum := sha256.Sum256([]byte(cookie))
	return hex.EncodeToString(sum[:])
}

// loadSessions reads the sessions that have not run out by now, by cookie hash; their Cookie is empty. Any failure
// gives none.
func loadSessions(dir string, now time.Time) map[string]Session {
	out := map[string]Session{}
	aead, err := sealer(dir)
	if err != nil {
		return out
	}
	b, err := os.ReadFile(filepath.Join(dir, sessionsFile))
	if err != nil || len(b) < aead.NonceSize() {
		return out
	}
	plain, err := aead.Open(nil, b[:aead.NonceSize()], b[aead.NonceSize():], nil)
	if err != nil {
		return out
	}
	var list []storedSession
	if json.Unmarshal(plain, &list) != nil {
		return out
	}
	for _, st := range list {
		if st.CookieHash == "" || !now.Before(st.Expires) {
			continue
		}
		out[st.CookieHash] = Session{CSRF: st.CSRF, Identity: Identity{IAMID: st.IAMID, Email: st.Email, AccountID: st.AccountID}, Expires: st.Expires}
	}
	return out
}

// saveSessions writes every session, keyed by cookie hash, sealed, in place of the file.
func saveSessions(dir string, sessions map[string]Session) error {
	aead, err := sealer(dir)
	if err != nil {
		return err
	}
	list := make([]storedSession, 0, len(sessions))
	for hash, s := range sessions {
		list = append(list, storedSession{CookieHash: hash, CSRF: s.CSRF, IAMID: s.Identity.IAMID, Email: s.Identity.Email, AccountID: s.Identity.AccountID, Expires: s.Expires})
	}
	plain, err := json.Marshal(list)
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, sessionsFile), aead.Seal(nonce, nonce, plain, nil))
}

// writeFileAtomic writes a 0600 file next to path and renames it over path, so a crash leaves the old file or the new.
func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	// the rename is kept through a power cut only once the folder is synced
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
