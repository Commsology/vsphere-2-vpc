package vsphere_test

import "testing"

func TestVersionsReportsVCenterAndEveryHost(t *testing.T) {
	s := newSim(t)
	v, err := s.src.Versions(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	about := s.client.ServiceContent.About
	if v.VCenter.Version != about.Version || v.VCenter.Build != about.Build || v.VCenter.APIVersion != about.ApiVersion {
		t.Errorf("vCenter = %+v, want version %s build %s api %s", v.VCenter, about.Version, about.Build, about.ApiVersion)
	}
	if v.VCenter.Name == "" {
		t.Error("vCenter product name is empty")
	}
	hosts := s.model.Map().All("HostSystem")
	if len(v.Hosts) != len(hosts) || len(hosts) < 2 {
		t.Fatalf("got %d hosts, vcsim has %d (want every host, at least 2)", len(v.Hosts), len(hosts))
	}
	for _, h := range v.Hosts {
		if h.Moref == "" || h.Name == "" || h.Version == "" || h.Build == "" {
			t.Errorf("host incomplete: %+v", h)
		}
	}
	for i := 1; i < len(v.Hosts); i++ {
		if v.Hosts[i-1].Name > v.Hosts[i].Name {
			t.Errorf("hosts not sorted by name: %s before %s", v.Hosts[i-1].Name, v.Hosts[i].Name)
		}
	}
}
