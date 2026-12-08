package guestwin

import (
	"strings"
	"testing"
)

func TestWindowsServer2016AndLaterAreAccepted(t *testing.T) {
	for name, v := range map[string][3]uint32{"2016": {10, 0, 14393}, "2019": {10, 0, 17763}, "2022": {10, 0, 20348}, "2025": {10, 0, 26100}} {
		if err := CheckVersion(v[0], v[1], v[2]); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOlderWindowsIsRefusedWithAClearMessage(t *testing.T) {
	for name, v := range map[string][3]uint32{"2012 R2": {6, 3, 9600}, "2012": {6, 2, 9200}, "2008 R2": {6, 1, 7601}, "10 build before 2016": {10, 0, 10240}} {
		err := CheckVersion(v[0], v[1], v[2])
		if err == nil || !strings.Contains(err.Error(), "Windows Server 2016") || !strings.Contains(err.Error(), "2012 R2") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAFutureMajorVersionIsAccepted(t *testing.T) {
	if err := CheckVersion(11, 0, 100); err != nil {
		t.Fatal(err)
	}
}
