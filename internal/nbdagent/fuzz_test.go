package nbdagent

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"testing"
)

type rw struct {
	io.Reader
	io.Writer
}

// handshakeBytes is a valid client handshake choosing export "d0" with GO.
func handshakeBytes() []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(3))
	name := []byte("d0")
	data := append(binary.BigEndian.AppendUint32(nil, uint32(len(name))), name...)
	data = append(data, 0, 0)
	b.WriteString("IHAVEOPT")
	binary.Write(&b, binary.BigEndian, []uint32{7, uint32(len(data))})
	b.Write(data)
	return b.Bytes()
}

func reqBytes(typ uint16, off uint64, length uint32, payload []byte) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(0x25609513))
	binary.Write(&b, binary.BigEndian, uint16(0))
	binary.Write(&b, binary.BigEndian, typ)
	binary.Write(&b, binary.BigEndian, uint64(1))
	binary.Write(&b, binary.BigEndian, off)
	binary.Write(&b, binary.BigEndian, length)
	b.Write(payload)
	return b.Bytes()
}

// FuzzServeConn feeds arbitrary client bytes to the protocol parser. It must neither panic, nor change the size of
// the drive, nor write below the guard of a boot drive.
func FuzzServeConn(f *testing.F) {
	f.Add(handshakeBytes())
	f.Add(append(handshakeBytes(), reqBytes(0, 0, 512, nil)...))
	f.Add(append(handshakeBytes(), reqBytes(1, 0, 4, []byte{1, 2, 3, 4})...))
	f.Add(append(handshakeBytes(), reqBytes(1, 1<<20, 4, []byte{1, 2, 3, 4})...))
	f.Add(append(handshakeBytes(), reqBytes(0, ^uint64(0), 0xFFFFFFFF, nil)...))
	f.Add(append(handshakeBytes(), reqBytes(3, 0, 0, nil)...))
	f.Add([]byte("garbage"))
	f.Fuzz(func(t *testing.T, in []byte) {
		p := makeDrive(t, 2*mib, 0)
		a, err := newAgent([]Drive{{Path: p, Socket: sock(t), Name: "d0", Boot: true}}, noCheck)
		if err != nil {
			t.Fatal(err)
		}
		a.serveConn(rw{bytes.NewReader(in), io.Discard}, a.drives[0])
		fi, _ := os.Stat(p)
		if fi.Size() != 2*mib {
			t.Fatalf("drive size changed to %d", fi.Size())
		}
		b, _ := os.ReadFile(p)
		if !bytes.Equal(b[:mib], make([]byte, mib)) {
			t.Fatal("the guarded MiB changed")
		}
	})
}

// TestMalformedStreams is the table of hand-made bad input the fuzz seeds stand for; each must end the connection
// without a panic and without touching the drive.
func TestMalformedStreams(t *testing.T) {
	h := handshakeBytes()
	cases := map[string][]byte{
		"empty":                 nil,
		"short client flags":    {0, 0},
		"unknown client flags":  {0xFF, 0xFF, 0xFF, 0xFF},
		"bad option magic":      append([]byte{0, 0, 0, 3}, bytes.Repeat([]byte{'X'}, 16)...),
		"option length huge":    append(append([]byte{0, 0, 0, 3}, []byte("IHAVEOPT")...), 0, 0, 0, 7, 0xFF, 0xFF, 0xFF, 0xFF),
		"option truncated":      h[:len(h)-3],
		"name length over data": append(append(append([]byte{0, 0, 0, 3}, []byte("IHAVEOPT")...), 0, 0, 0, 7, 0, 0, 0, 6), 0, 0, 0xFF, 0xFF, 0, 0),
		"bad request magic":     append(append([]byte{}, h...), bytes.Repeat([]byte{1}, 28)...),
		"truncated request":     append(append([]byte{}, h...), reqBytes(0, 0, 4, nil)[:20]...),
		"truncated write body":  append(append([]byte{}, h...), reqBytes(1, 0, 100, make([]byte, 10))...),
		"giant write length":    append(append([]byte{}, h...), reqBytes(1, 0, 0xFFFFFFFF, nil)...),
		"write into guard":      append(append([]byte{}, h...), reqBytes(1, 0, 4, []byte{1, 2, 3, 4})...),
		"write offset wraps":    append(append([]byte{}, h...), reqBytes(1, ^uint64(0), 4, []byte{1, 2, 3, 4})...),
		"read offset wraps":     append(append([]byte{}, h...), reqBytes(0, ^uint64(0)-1, 4, nil)...),
		"zero length read":      append(append([]byte{}, h...), reqBytes(0, 0, 0, nil)...),
		"command flags unknown": append(append([]byte{}, h...), func() []byte { b := reqBytes(0, 0, 4, nil); b[4] = 0xFF; return b }()...),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			p := makeDrive(t, 2*mib, 0)
			a, err := newAgent([]Drive{{Path: p, Socket: sock(t), Name: "d0", Boot: true}}, noCheck)
			if err != nil {
				t.Fatal(err)
			}
			a.serveConn(rw{bytes.NewReader(in), io.Discard}, a.drives[0])
			if b, _ := os.ReadFile(p); !bytes.Equal(b, make([]byte, 2*mib)) {
				t.Fatal("the drive changed")
			}
		})
	}
}
