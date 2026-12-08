package guestlink

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Settings are the per-move settings appended to the agent binary (spec 8.2, D262). They hold the agent's own key,
// so they are never printed and the file is written owner-only.
type Settings struct {
	MoveID            string `json:"moveId"`
	WorkerAddr        string `json:"workerAddr"`
	WorkerFingerprint string `json:"workerFingerprint"`
	ClientCertPEM     string `json:"clientCert"`
	ClientKeyPEM      string `json:"clientKey"`
	Streams           int    `json:"streams"`
}

// String is safe to log: it names the move and the worker and nothing secret.
func (s Settings) String() string {
	return fmt.Sprintf("move %s, worker %s", s.MoveID, s.WorkerAddr)
}

var magic = []byte("V2VGUEST")

// Append returns the binary followed by the settings as JSON, the JSON's length (8 bytes) and a magic trailer.
func Append(binary_ []byte, s Settings) []byte {
	j, _ := json.Marshal(s)
	out := make([]byte, 0, len(binary_)+len(j)+16)
	out = append(out, binary_...)
	out = append(out, j...)
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(j)))
	out = append(out, n[:]...)
	return append(out, magic...)
}

// Extract splits a per-move file into its settings and the plain binary.
func Extract(file []byte) (Settings, []byte, error) {
	var s Settings
	if len(file) < 16 || !bytes.Equal(file[len(file)-8:], magic) {
		return s, nil, errors.New("this file carries no move settings")
	}
	n := binary.BigEndian.Uint64(file[len(file)-16 : len(file)-8])
	end := uint64(len(file) - 16)
	if n > end {
		return s, nil, errors.New("the move settings are damaged")
	}
	if err := json.Unmarshal(file[end-n:end], &s); err != nil {
		return s, nil, errors.New("the move settings are damaged")
	}
	return s, file[:end-n], nil
}

// WriteFile writes data owner-only and executable, replacing any file at path.
func WriteFile(path string, data []byte) error {
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
