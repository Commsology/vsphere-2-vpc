// Copied from veeam-vpc-restore@14e0e58 internal/api/read.go (the VPC listings only); changed: the lister comes from Deps.VPC and says
// RegionSubnets; GET /vpc/subnets without vpc lists the whole region; security groups are listed by VPC; no VBR server list
// and no filter on the helper's own keys; every answer passes the secret filter; the vSphere VM list is added.

package api

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classic"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/vpc"
)

// VPCLister is the read-only VPC calls the page's lists use, for one region. *vpc.SDKClient is one.
type VPCLister interface {
	Zones(ctx context.Context) ([]vpc.Zone, error)
	RegionSubnets(ctx context.Context) ([]vpc.Subnet, error)
	Subnets(ctx context.Context, vpcName string) ([]vpc.Subnet, error)
	SecurityGroups(ctx context.Context, vpcName string) ([]vpc.SecurityGroup, error)
	Profiles(ctx context.Context) ([]vpc.Profile, error)
	Keys(ctx context.Context) ([]vpc.Key, error)
	Images(ctx context.Context) ([]vpc.Image, error)
}

var _ VPCLister = (*vpc.SDKClient)(nil)

var regionRE = regexp.MustCompile(`^[a-z]{2,}-[a-z0-9]+$`)

// lister returns the VPC calls for the region in the query, or answers 400 or 502 itself.
func (s *Server) lister(w http.ResponseWriter, r *http.Request) (VPCLister, bool) {
	region := r.URL.Query().Get("region")
	if !regionRE.MatchString(region) {
		s.writeError(w, http.StatusBadRequest, "region-invalid", "add ?region=eu-de to the call")
		return nil, false
	}
	if s.d.VPC == nil {
		s.writeError(w, http.StatusServiceUnavailable, "vpc-lister-missing", "tell v2vd's administrator")
		return nil, false
	}
	l, err := s.d.VPC(region)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, "region-lookup-failed", "check the region name and v2vd's IBM Cloud API key", err.Error())
		return nil, false
	}
	return l, true
}

func (s *Server) vpcParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	v := r.URL.Query().Get("vpc")
	if v == "" {
		s.writeError(w, http.StatusBadRequest, "vpc-name-missing", "add &vpc=<VPC name> to the call")
		return "", false
	}
	return v, true
}

func (s *Server) vpcFailed(w http.ResponseWriter, err error) {
	s.writeError(w, http.StatusBadGateway, "vpc-request-failed", "check the names in the call and v2vd's IBM Cloud access, then try again", err.Error())
}

// vpcList answers a region's list: it finds the lister, calls read and answers the list as JSON.
func vpcList[T any](s *Server, w http.ResponseWriter, r *http.Request, read func(ctx context.Context, l VPCLister) ([]T, error)) {
	l, ok := s.lister(w, r)
	if !ok {
		return
	}
	out, err := read(r.Context(), l)
	if err != nil {
		s.vpcFailed(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(out))
}

func (s *Server) vpcZones(w http.ResponseWriter, r *http.Request) {
	vpcList(s, w, r, func(ctx context.Context, l VPCLister) ([]vpc.Zone, error) { return l.Zones(ctx) })
}

func (s *Server) vpcProfiles(w http.ResponseWriter, r *http.Request) {
	vpcList(s, w, r, func(ctx context.Context, l VPCLister) ([]vpc.Profile, error) { return l.Profiles(ctx) })
}

func (s *Server) vpcKeys(w http.ResponseWriter, r *http.Request) {
	vpcList(s, w, r, func(ctx context.Context, l VPCLister) ([]vpc.Key, error) {
		keys, err := l.Keys(ctx)
		return withoutMoveKeys(keys), err
	})
}

// moveKeyRE is the name of the temporary SSH key a move makes for its worker: v2vd's name prefix, the move's eight-digit
// hex id and -key. The engine deletes it when the move ends, and it is not one to put on a new server.
var moveKeyRE = regexp.MustCompile(`^v2v-[0-9a-f]{8}-key$`)

func withoutMoveKeys(keys []vpc.Key) []vpc.Key {
	var out []vpc.Key
	for _, k := range keys {
		if !moveKeyRE.MatchString(k.Name) {
			out = append(out, k)
		}
	}
	return out
}

func (s *Server) vpcImages(w http.ResponseWriter, r *http.Request) {
	vpcList(s, w, r, func(ctx context.Context, l VPCLister) ([]vpc.Image, error) { return l.Images(ctx) })
}

// vpcSubnets lists the subnets of the VPC in the query, or of every VPC in the region when there is none.
func (s *Server) vpcSubnets(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("vpc")
	vpcList(s, w, r, func(ctx context.Context, l VPCLister) ([]vpc.Subnet, error) {
		if name == "" {
			return l.RegionSubnets(ctx)
		}
		return l.Subnets(ctx, name)
	})
}

func (s *Server) vpcSecurityGroups(w http.ResponseWriter, r *http.Request) {
	l, ok := s.lister(w, r)
	if !ok {
		return
	}
	name, ok := s.vpcParam(w, r)
	if !ok {
		return
	}
	out, err := l.SecurityGroups(r.Context(), name)
	if err != nil {
		s.vpcFailed(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(out))
}

// vcenterFailed answers a failed vSphere listing. A coded error keeps its code: vCenter settings that are missing are the
// administrator's to fix, so they are 409. Any other error is vcenter-request-failed.
func (s *Server) vcenterFailed(w http.ResponseWriter, err error) {
	if s.sourceRefused(w, err) {
		return
	}
	switch help.CodeOf(err) {
	case "":
		s.writeError(w, http.StatusBadGateway, "vcenter-request-failed", "check that vCenter is running and that the vCenter login in v2vd's environment still works, then try again", err.Error())
	case "source-not-configured", "cli-credential-missing":
		s.writeCoded(w, http.StatusConflict, err, "set the vCenter settings in v2vd's environment and restart v2vd")
	default:
		s.writeCoded(w, http.StatusBadGateway, err, "check that vCenter is running and that the vCenter login in v2vd's environment still works, then try again")
	}
}

// vsphereVMs lists the virtual machines under a vCenter folder (the whole inventory when there is none).
func (s *Server) vsphereVMs(w http.ResponseWriter, r *http.Request) {
	vms, err := s.d.Moves.VMs(r.Context(), r.URL.Query().Get("source"), r.URL.Query().Get("folder"))
	if err != nil {
		s.vcenterFailed(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(vms))
}

// hypervFailed answers a failed Hyper-V listing. Hyper-V settings that are missing are the administrator's to fix, so they
// are 409. A coded error from the host keeps its code, and any other error is hyperv-request-failed.
func (s *Server) hypervFailed(w http.ResponseWriter, err error) {
	if s.sourceRefused(w, err) {
		return
	}
	const next = "check that the Hyper-V host answers on WinRM and that the Hyper-V login in v2vd's environment still works, then try again"
	switch help.CodeOf(err) {
	case "":
		s.writeError(w, http.StatusBadGateway, "hyperv-request-failed", next, err.Error())
	case "source-not-configured", "hyperv-settings-incomplete", "hyperv-tls-both-settings", "hyperv-cert-pin-conflict", "hyperv-cert-pin-invalid", "hyperv-ca-file-unusable", "hyperv-url-invalid", "hyperv-share-invalid":
		s.writeCoded(w, http.StatusConflict, err, "set the Hyper-V settings in v2vd's environment and restart v2vd")
	default:
		s.writeCoded(w, http.StatusBadGateway, err, next)
	}
}

// hypervVMs lists the virtual machines of the Hyper-V host.
func (s *Server) hypervVMs(w http.ResponseWriter, r *http.Request) {
	vms, err := s.d.Moves.HyperVVMs(r.Context(), r.URL.Query().Get("source"))
	if err != nil {
		s.hypervFailed(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(vms))
}

// classicFailed answers a failed Classic lookup. A name or id that is not one, or a server the key does not see, is the
// caller's to fix; settings that are missing are the administrator's to fix and so are 409; a coded error from the Classic
// API keeps its code, and any other error is classic-request-failed.
func (s *Server) classicFailed(w http.ResponseWriter, err error) {
	if s.sourceRefused(w, err) {
		return
	}
	const next = "check that the Classic API answers and that the key in v2vd's environment is current, then try again"
	switch help.CodeOf(err) {
	case "":
		s.writeError(w, http.StatusBadGateway, "classic-request-failed", next, "API", err.Error())
	case "classic-name-invalid", "classic-server-ambiguous":
		s.writeCoded(w, http.StatusBadRequest, err, "give the numeric Classic id, or a host name that names one server")
	case "classic-not-found", "classic-permission-missing":
		s.writeCoded(w, http.StatusNotFound, err, "check the id or name, and that the key's user may see the server")
	case "source-not-configured", "classic-settings-incomplete", "classic-url-invalid":
		s.writeCoded(w, http.StatusConflict, err, "set CLASSIC_API_KEY in v2vd's environment and restart v2vd")
	default:
		s.writeCoded(w, http.StatusBadGateway, err, next)
	}
}

// classicServer finds one Classic server by its id or host name and answers what the describe call reports.
func (s *Server) classicServer(kind classic.Kind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ref := strings.TrimSpace(r.URL.Query().Get("ref"))
		if ref == "" {
			s.writeError(w, http.StatusBadRequest, "classic-name-invalid", "add ?ref=<Classic id or host name> to the call", ref)
			return
		}
		v, err := s.d.Moves.ClassicServer(r.Context(), r.URL.Query().Get("source"), kind, ref)
		if err != nil {
			s.classicFailed(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, v)
	}
}

// ocpvFailed answers a failed OpenShift Virtualization listing. A namespace that is not a name is the caller's to fix, settings that
// are missing are the administrator's to fix and so are 409, a coded error from the cluster keeps its code, and any other
// error is ocpv-request-failed.
func (s *Server) ocpvFailed(w http.ResponseWriter, err error) {
	if s.sourceRefused(w, err) {
		return
	}
	const next = "check that the cluster's API answers and that the OpenShift Virtualization token in v2vd's environment is still valid, then try again"
	switch help.CodeOf(err) {
	case "":
		s.writeError(w, http.StatusBadGateway, "ocpv-request-failed", next, "API", err.Error())
	case "ocpv-name-invalid":
		s.writeCoded(w, http.StatusBadRequest, err, "add ?namespace=<namespace> to the call, with a namespace name")
	case "ocpv-namespace-not-found":
		s.writeCoded(w, http.StatusNotFound, err, "check the namespace name and that the token's service account may list VMs in it")
	case "source-not-configured", "ocpv-settings-incomplete", "ocpv-tls-both-settings", "ocpv-ca-file-unusable", "ocpv-url-invalid":
		s.writeCoded(w, http.StatusConflict, err, "set the OpenShift Virtualization settings in v2vd's environment and restart v2vd")
	default:
		s.writeCoded(w, http.StatusBadGateway, err, next)
	}
}

// ocpvVMs lists the virtual machines of one namespace of the OpenShift cluster.
func (s *Server) ocpvVMs(w http.ResponseWriter, r *http.Request) {
	vms, err := s.d.Moves.OCPVVMs(r.Context(), r.URL.Query().Get("source"), r.URL.Query().Get("namespace"))
	if err != nil {
		s.ocpvFailed(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, nonNil(vms))
}
