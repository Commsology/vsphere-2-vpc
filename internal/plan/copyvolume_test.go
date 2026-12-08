// Copied from veeam-vpc-restore@14e0e58 internal/plan/copyvolume_test.go; changed: import path, without the Validate-based bandwidth test.

package plan

import "testing"

func TestCopyVolumeChoosesTheCopyProfile(t *testing.T) {
	cases := []struct {
		name  string
		final string
		gb    int
		want  CopyVolume
	}{
		{"general-purpose goes to 10iops-tier", "general-purpose", 100, CopyVolume{Profile: "10iops-tier", Lower: true}},
		{"5iops-tier goes to 10iops-tier", "5iops-tier", 100, CopyVolume{Profile: "10iops-tier", Lower: true}},
		{"gp at the 10iops-tier limit", "general-purpose", 4800, CopyVolume{Profile: "10iops-tier", Lower: true}},
		{"gp above 4800 GB stays", "general-purpose", 4801, CopyVolume{Profile: "general-purpose"}},
		{"10iops-tier stays", "10iops-tier", 100, CopyVolume{Profile: "10iops-tier"}},
		{"custom stays", "custom", 100, CopyVolume{Profile: "custom"}},
		{"sdp 20 GB", "sdp", 20, CopyVolume{Profile: "sdp", IOPS: 3000, BandwidthMbps: 1000, Lower: true}},
		{"sdp 50 GB", "sdp", 50, CopyVolume{Profile: "sdp", IOPS: 5000, BandwidthMbps: 4096, Lower: true}},
		{"sdp 80 GB", "sdp", 80, CopyVolume{Profile: "sdp", IOPS: 20000, BandwidthMbps: 6144, Lower: true}},
		{"sdp 100 GB", "sdp", 100, CopyVolume{Profile: "sdp", IOPS: 30000, BandwidthMbps: 8192, Lower: true}},
		{"sdp 120 GB", "sdp", 120, CopyVolume{Profile: "sdp", IOPS: 45000, BandwidthMbps: 8192, Lower: true}},
		{"sdp 140 GB is capped at 48000 for a second-generation worker", "sdp", 140, CopyVolume{Profile: "sdp", IOPS: 48000, BandwidthMbps: 8192, Lower: true}},
		{"sdp 200 GB", "sdp", 200, CopyVolume{Profile: "sdp", IOPS: 48000, BandwidthMbps: 8192, Lower: true}},
	}
	for _, c := range cases {
		if got := CopyVolumeFor(c.final, c.gb); got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
}

func TestFinalSDPDefaults(t *testing.T) {
	if iops, bw := SDPDefaults(); iops != 3000 || bw != 1000 {
		t.Fatalf("defaults %d %d", iops, bw)
	}
}

func TestWorkerVolumeBandwidth(t *testing.T) {
	cases := []struct {
		total, override int
		want            int
		wantErr         bool
	}{
		{8000, 0, 6000, false},
		{16000, 0, 7500, false},
		{4000, 0, 2000, false},
		{2400, 0, 1200, false},
		{8000, 5000, 5000, false},
		{8000, 7500, 7500, false},
		{8000, 400, 0, true},
		{8000, 7600, 0, true},
		{8000, 7600, 0, true},
		{4000, 3600, 0, true}, // would leave under 500 for the network
	}
	for _, c := range cases {
		got, err := WorkerVolumeBandwidth(c.total, c.override)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("total %d override %d: got %d err %v", c.total, c.override, got, err)
		}
	}
}
