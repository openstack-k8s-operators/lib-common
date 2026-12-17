/*
Copyright 2020 Red Hat

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package service provides utilities for managing Kubernetes Service resources
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/openstack-k8s-operators/lib-common/modules/common/clusterdns"
	"github.com/openstack-k8s-operators/lib-common/modules/common/helper"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"
	ctrl "sigs.k8s.io/controller-runtime"
)

var (
	// ErrUnknownServicePort is returned when a ports override references a Name
	// that does not match any base Service port.
	ErrUnknownServicePort = errors.New("ports override references unknown service port name")
	// ErrDuplicateServicePort is returned when the merged port list contains a
	// duplicate (Port, Protocol) pair.
	ErrDuplicateServicePort = errors.New("duplicate service port after applying ports override")
	// ErrEndpointPortUnknown is returned when no EndpointURL is given and the
	// Service's endpoint port is ambiguous (a multi-port Service with no port
	// named like the Service object).
	ErrEndpointPortUnknown = errors.New("cannot determine service endpoint port")
	// ErrEndpointURLPortRange is returned when an EndpointURL's explicit port is
	// outside 1-65535.
	ErrEndpointURLPortRange = errors.New("endpoint URL port out of range 1-65535")
	// ErrEndpointURLNoHost is returned when an EndpointURL has no host component.
	ErrEndpointURLNoHost = errors.New("endpoint URL has no host")
	// ErrEndpointURLIP is returned when an EndpointURL host is an IP address.
	ErrEndpointURLIP = errors.New("endpoint URL host is an IP address; expected a hostname")
	// ErrDefaultNameIP is returned when the default virtual-host name is an IP address.
	ErrDefaultNameIP = errors.New("default name is an IP address; expected a hostname")
)

// NewService returns an initialized Service.
func NewService(
	service *corev1.Service,
	timeout time.Duration,
	override *OverrideSpec,
) (*Service, error) {
	svc := &Service{
		service:         service,
		serviceHostname: fmt.Sprintf("%s.%s.svc", service.Name, service.GetNamespace()),
		timeout:         timeout,
	}

	// patch service with possible overrides of Labels, Annotations and Spec
	if override != nil {
		if override.EmbeddedLabelsAnnotations != nil {
			if override.Labels != nil {
				svc.service.Labels = util.MergeStringMaps(override.Labels, service.Labels)
			}
			if override.Annotations != nil {
				svc.service.Annotations = util.MergeStringMaps(override.Annotations, service.Annotations)
			}
		}
		if override.Spec != nil {
			originalSpec, err := json.Marshal(service.Spec)
			if err != nil {
				return svc, fmt.Errorf("error marshalling Service Spec: %w", err)
			}

			// Ports are handled separately (merged by name below) instead of via
			// the strategic merge patch: ServicePort's strategic merge key is
			// "port", which makes it impossible to change a port's Port value -
			// the patch would append a new entry rather than update the existing
			// one. Strip Ports from the patch so the strategic merge only touches
			// the other fields.
			specWithoutPorts := *override.Spec
			overridePorts := specWithoutPorts.Ports
			specWithoutPorts.Ports = nil

			patch, err := json.Marshal(&specWithoutPorts)
			if err != nil {
				return svc, fmt.Errorf("error marshalling Service Spec override: %w", err)
			}

			patchedJSON, err := strategicpatch.StrategicMergePatch(originalSpec, patch, corev1.ServiceSpec{})
			if err != nil {
				return svc, fmt.Errorf("error patching Service Spec: %w", err)
			}

			patchedSpec := corev1.ServiceSpec{}
			err = json.Unmarshal(patchedJSON, &patchedSpec)
			if err != nil {
				return svc, fmt.Errorf("error unmarshalling patched Service Spec: %w", err)
			}

			patchedSpec.Ports, err = mergeServicePortsByName(patchedSpec.Ports, overridePorts)
			if err != nil {
				return svc, fmt.Errorf("error applying Service ports override: %w", err)
			}
			svc.service.Spec = patchedSpec
		}
	}

	return svc, nil
}

// mergeServicePortsByName applies Port overrides to base ports, matched by Name.
// Each override changes only the Port of the base port with the same Name; every
// other field is preserved. An override whose Name does not match any base port
// is an error. The merged result is validated so that invalid combinations
// surface here rather than as a hard-to-trace API server rejection at
// create/update time.
func mergeServicePortsByName(base []corev1.ServicePort, overrides []OverrideServicePort) ([]corev1.ServicePort, error) {
	if len(overrides) == 0 {
		return base, nil
	}

	merged := make([]corev1.ServicePort, len(base))
	copy(merged, base)

	for _, ov := range overrides {
		idx := -1
		for i := range merged {
			if merged[i].Name == ov.Name {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, fmt.Errorf("%w: %q", ErrUnknownServicePort, ov.Name)
		}
		merged[idx] = overrideServicePort(merged[idx], ov)
	}

	if err := validateServicePorts(merged); err != nil {
		return nil, err
	}

	return merged, nil
}

// validateServicePorts checks that a merged port list is valid for a Service: no
// two ports may share the same (Port, Protocol) pair, which the API server would
// otherwise reject at create/update time. An empty Protocol is treated as TCP,
// matching Kubernetes defaulting.
func validateServicePorts(ports []corev1.ServicePort) error {
	type portKey struct {
		port     int32
		protocol corev1.Protocol
	}
	seen := make(map[portKey]struct{}, len(ports))
	for _, p := range ports {
		proto := p.Protocol
		if proto == "" {
			proto = corev1.ProtocolTCP
		}
		key := portKey{port: p.Port, protocol: proto}
		if _, ok := seen[key]; ok {
			return fmt.Errorf("%w: %d/%s", ErrDuplicateServicePort, p.Port, proto)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// overrideServicePort returns base with its Port replaced by the override Port.
// When base relies on Kubernetes defaulting TargetPort to Port (TargetPort
// unset) and the Port changes, TargetPort is pinned to the original base Port so
// that changing the exposed port does not silently move backend routing to the
// new Port.
func overrideServicePort(base corev1.ServicePort, ov OverrideServicePort) corev1.ServicePort {
	out := base
	if ov.Port != out.Port && out.TargetPort == (intstr.IntOrString{}) {
		out.TargetPort = intstr.FromInt32(out.Port)
	}
	out.Port = ov.Port
	return out
}

// GetClusterIPs - returns the cluster IPs of the created service
func (s *Service) GetClusterIPs() []string {
	return s.clusterIPs
}

// GetIPFamilies - returns the IP families of the created service
func (s *Service) GetIPFamilies() []corev1.IPFamily {
	return s.ipFamilies
}

// GetExternalIPs - returns a list of external IPs of the created service
func (s *Service) GetExternalIPs() []string {
	return s.externalIPs
}

// GetServiceHostname - returns the service hostname
func (s *Service) GetServiceHostname() string {
	return s.serviceHostname
}

// GetServiceHostnamePort - returns the service hostname with port if the
// Service's endpoint port can be determined, otherwise returns
// GetServiceHostname(). The endpoint port is the port named like the Service
// object; failing that, the Service's only port, so a port name that differs
// from the object name (e.g. an object named "placement-internal" with a port
// named "internal") still resolves. A multi-port Service with no port named
// like the object has no unambiguous endpoint port and gets none.
func (s *Service) GetServiceHostnamePort() (string, string) {
	servicePort := GetServicesPortDetails(s.service, s.service.Name)
	if servicePort == nil && len(s.service.Spec.Ports) == 1 {
		servicePort = &s.service.Spec.Ports[0]
	}
	if servicePort != nil {
		return s.GetServiceHostname(),
			strconv.FormatInt(int64(servicePort.Port), 10)
	}

	return s.GetServiceHostname(), ""
}

// GetLabels - returns labels of the service
func (s *Service) GetLabels() map[string]string {
	return s.service.Labels
}

// GetAnnotations - returns annotations of the service
func (s *Service) GetAnnotations() map[string]string {
	return s.service.Annotations
}

// GetSpec - returns the spec of the service
func (s *Service) GetSpec() *corev1.ServiceSpec {
	spec := s.service.Spec
	return &spec
}

// GetServiceType - returns type of the service spec
func (s *Service) GetServiceType() corev1.ServiceType {
	return s.service.Spec.Type
}

// AddAnnotation - Adds annotation and merges it with the current set
func (s *Service) AddAnnotation(anno map[string]string) {
	s.service.Annotations = util.MergeStringMaps(s.service.Annotations, anno)
	for key := range anno {
		delete(s.annotationsToRemove, key)
	}
}

// RemoveAnnotation removes a managed annotation from the desired and existing Service.
func (s *Service) RemoveAnnotation(key string) {
	delete(s.service.Annotations, key)
	if s.annotationsToRemove == nil {
		s.annotationsToRemove = make(map[string]struct{})
	}
	s.annotationsToRemove[key] = struct{}{}
}

// AddAnnotation - Adds annotation and merges it with the current set
func (s *RoutedOverrideSpec) AddAnnotation(anno map[string]string) {
	if s.EmbeddedLabelsAnnotations == nil {
		s.EmbeddedLabelsAnnotations = &EmbeddedLabelsAnnotations{}
	}
	s.Annotations = util.MergeMaps(s.Annotations, anno)
}

// AddLabel - Adds label and merges it with the current set
func (s *RoutedOverrideSpec) AddLabel(label map[string]string) {
	if s.EmbeddedLabelsAnnotations == nil {
		s.EmbeddedLabelsAnnotations = &EmbeddedLabelsAnnotations{}
	}

	s.Labels = util.MergeMaps(s.Labels, label)
}

// AddAnnotation - Adds annotation and merges it with the current set
func (s *OverrideSpec) AddAnnotation(anno map[string]string) {
	if s.EmbeddedLabelsAnnotations == nil {
		s.EmbeddedLabelsAnnotations = &EmbeddedLabelsAnnotations{}
	}
	s.Annotations = util.MergeMaps(s.Annotations, anno)
}

// AddLabel - Adds label and merges it with the current set
func (s *OverrideSpec) AddLabel(label map[string]string) {
	if s.EmbeddedLabelsAnnotations == nil {
		s.EmbeddedLabelsAnnotations = &EmbeddedLabelsAnnotations{}
	}
	s.Labels = util.MergeMaps(s.Labels, label)
}

// GetAPIEndpoint - returns the API endpoint URL for the service to register in keystone.
func (s *Service) GetAPIEndpoint(endpointURL *string, protocol *Protocol, path string) (string, error) {
	var apiEndpoint *url.URL
	var err error
	if endpointURL != nil && *endpointURL != "" {
		apiEndpoint, err = url.Parse(*endpointURL)
		if err != nil {
			return "", err
		}
	} else {
		hostname, port := s.GetServiceHostnamePort()
		// A Service without ports (e.g. ExternalName) has no port to
		// advertise: use the protocol's default port. Only a multi-port
		// Service with no matching port is ambiguous.
		if port == "" && len(s.service.Spec.Ports) > 1 {
			return "", fmt.Errorf("service %q: %w", s.service.Name, ErrEndpointPortUnknown)
		}

		var endptURL string
		if port == "" ||
			(protocol != nil &&
				((*protocol == ProtocolHTTP && port == "80") ||
					(*protocol == ProtocolHTTPS && port == "443"))) {
			endptURL = fmt.Sprintf("%s%s", EndptProtocol(protocol), hostname)
		} else {
			endptURL = fmt.Sprintf("%s%s:%s", EndptProtocol(protocol), hostname, port)
		}

		// Do not include the path in parsing check because %(project_id)s
		// is invalid without being encoded, but they should not be encoded in the actual endpoint
		apiEndpoint, err = url.Parse(endptURL)
		if err != nil {
			return "", err
		}
	}

	return apiEndpoint.String() + path, nil
}

// GetVHostServerName returns the httpd virtual-host ServerName and any
// ServerAliases for an endpoint. The in-cluster FQDN of defaultName
// (defaultName + "." + clusterdns.GetDNSClusterDomain()) is always included
// in the aliases, since it is also always present as a cert SAN and must
// resolve for SNI/CNAME purposes. When the override carries an EndpointURL,
// and the Service is of type LoadBalancer, its host becomes the ServerName and defaultName plus the FQDN are returned
// as aliases, together with extraAliases; when EndpointURL is unset,
// defaultName is the ServerName and the FQDN plus extraAliases are returned
// as aliases. In both cases the result is de-duplicated and any alias equal
// to the ServerName is dropped.
func GetVHostServerName(
	override RoutedOverrideSpec,
	defaultName string,
	extraAliases ...string,
) (string, []string, error) {
	if _, err := netip.ParseAddr(strings.TrimSuffix(defaultName, ".")); err == nil {
		return "", nil, fmt.Errorf("default name %q: %w", defaultName, ErrDefaultNameIP)
	}

	fqdn := defaultName + "." + clusterdns.GetDNSClusterDomain()

	serverName := defaultName
	var candidates []string
	if override.EndpointURL != nil && *override.EndpointURL != "" {
		u, err := url.Parse(*override.EndpointURL)
		if err != nil {
			return "", nil, err
		}
		host := u.Hostname()
		if host == "" {
			return "", nil, fmt.Errorf("endpointURL %q: %w", *override.EndpointURL, ErrEndpointURLNoHost)
		}
		if _, err := netip.ParseAddr(strings.TrimSuffix(host, ".")); err == nil {
			return "", nil, fmt.Errorf("endpointURL %q: %w", *override.EndpointURL, ErrEndpointURLIP)
		}
		// Only a LoadBalancer is reached directly with the endpointURL host as
		// SNI. Behind a Route the router sends no SNI, so naming the public
		// vhost after the route host makes httpd reject requests with 421
		// (AH02032) instead of serving the default vhost.
		if override.Spec != nil && override.Spec.Type == corev1.ServiceTypeLoadBalancer {
			serverName = host
			candidates = append(candidates, defaultName, fqdn)
		} else {
			candidates = append(candidates, fqdn)
		}
	} else {
		candidates = append(candidates, fqdn)
	}
	candidates = append(candidates, extraAliases...)

	var aliases []string
	seen := map[string]struct{}{serverName: {}}
	for _, alias := range candidates {
		if _, ok := seen[alias]; ok {
			continue
		}
		seen[alias] = struct{}{}
		aliases = append(aliases, alias)
	}

	return serverName, aliases, nil
}

// GetEndpointURLPort returns the port implied by endpointURL: its explicit
// :port if present, else the scheme's standard port (443 for https, 80 for
// http) - so a bare "https://host" endpointURL is enough on its own, with no
// separate ports[] override needed. Returns (port, true, nil) when a port
// could be determined either way; (0, false, nil) when endpointURL is nil,
// empty, or uses a scheme with no implied port; and (0, false, err) when
// endpointURL is set but unparseable or its explicit port is outside 1-65535.
func GetEndpointURLPort(endpointURL *string) (int32, bool, error) {
	if endpointURL == nil || *endpointURL == "" {
		return 0, false, nil
	}

	u, err := url.Parse(*endpointURL)
	if err != nil {
		return 0, false, err
	}

	portStr := u.Port()
	if portStr == "" {
		switch Protocol(u.Scheme) {
		case ProtocolHTTPS:
			return 443, true, nil
		case ProtocolHTTP:
			return 80, true, nil
		default:
			return 0, false, nil
		}
	}

	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return 0, false, fmt.Errorf("%w: %q", ErrEndpointURLPortRange, portStr)
	}
	if port == 0 {
		return 0, false, fmt.Errorf("%w: %q", ErrEndpointURLPortRange, portStr)
	}

	return int32(port), true, nil
}

// ToOverrideServiceSpec - convert corev1.ServiceSpec to OverrideServiceSpec
func (s *Service) ToOverrideServiceSpec() (*OverrideServiceSpec, error) {
	overrideServiceSpec := &OverrideServiceSpec{}

	serviceSpec := s.GetSpec()
	if serviceSpec != nil {
		serviceSpecBytes, err := json.Marshal(serviceSpec)
		if err != nil {
			return nil, fmt.Errorf("error marshalling Service Spec: %w", err)
		}

		err = json.Unmarshal(serviceSpecBytes, overrideServiceSpec)
		if err != nil {
			return nil, fmt.Errorf("error unmarshalling service OverrideSpec: %w", err)
		}

		// Ports are an override-only input (merged by name in NewService) and are
		// not reflected back when converting a live Service spec, to preserve the
		// existing behaviour of callers that round-trip through this method.
		overrideServiceSpec.Ports = nil
	}

	return overrideServiceSpec, nil
}

// GenericService func
func GenericService(svcInfo *GenericServiceDetails) *corev1.Service {
	ports := svcInfo.Ports
	if len(svcInfo.Ports) == 0 {
		ports = []corev1.ServicePort{
			{
				Name: svcInfo.Port.Name,
				Port: svcInfo.Port.Port,
				// corev1.ProtocolTCP/ corev1.ProtocolUDP/ corev1.ProtocolSCTP
				// - https://pkg.go.dev/k8s.io/api@v0.23.6/core/v1#Protocol
				Protocol: svcInfo.Port.Protocol,
			},
		}

	}
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      svcInfo.Name,
			Namespace: svcInfo.Namespace,
			Labels:    svcInfo.Labels,
		},
		Spec: corev1.ServiceSpec{
			Selector:                 svcInfo.Selector,
			Ports:                    ports,
			ClusterIP:                svcInfo.ClusterIP,
			Type:                     corev1.ServiceTypeClusterIP,
			PublishNotReadyAddresses: svcInfo.PublishNotReadyAddresses,
		},
	}
}

// MetalLBService func
// NOTE: (mschuppert) deprecated, can be removed when external endpoint creation moved to openstack-operator
func MetalLBService(svcInfo *MetalLBServiceDetails) *corev1.Service {
	ports := svcInfo.Ports
	if len(svcInfo.Ports) == 0 {
		ports = []corev1.ServicePort{
			{
				Name: svcInfo.Port.Name,
				Port: svcInfo.Port.Port,
				// corev1.ProtocolTCP/ corev1.ProtocolUDP/ corev1.ProtocolSCTP
				// - https://pkg.go.dev/k8s.io/api@v0.23.6/core/v1#Protocol
				Protocol: svcInfo.Port.Protocol,
			},
		}

	}

	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        svcInfo.Name,
			Namespace:   svcInfo.Namespace,
			Annotations: svcInfo.Annotations,
			Labels:      svcInfo.Labels,
		},
		Spec: corev1.ServiceSpec{
			Selector: svcInfo.Selector,
			Ports:    ports,
			Type:     corev1.ServiceTypeLoadBalancer,
		},
	}
}

// CreateOrPatch - creates or patches a service, reconciles after Xs if object won't exist.
func (s *Service) CreateOrPatch(
	ctx context.Context,
	h *helper.Helper,
) (ctrl.Result, error) {
	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      s.service.Name,
			Namespace: s.service.Namespace,
		},
	}

	op, err := controllerutil.CreateOrPatch(ctx, h.GetClient(), service, func() error {
		service.Labels = util.MergeStringMaps(s.service.Labels, service.Labels)
		service.Annotations = util.MergeStringMaps(s.service.Annotations, service.Annotations)
		for key := range s.annotationsToRemove {
			delete(service.Annotations, key)
		}

		// On creation the object is empty, so apply the complete
		// desired spec: every field the caller requested (e.g.
		// SessionAffinity, ExternalName, IPFamilyPolicy,
		// InternalTrafficPolicy) must reach the API server, and
		// fields left unset get their server defaults.
		//
		// On update the existing spec is kept as the base so that
		// server-defaulted fields are preserved, avoiding unnecessary
		// reconcile loops. Explicitly supplied desired values are
		// applied on top. For fields with a fixed Kubernetes default,
		// an omitted value is normalized to that default (mirroring
		// the API server defaulting) so a removed override is cleared
		// instead of retained, while reconciling a freshly defaulted
		// Service still produces no diff. Fields with no server
		// default (LoadBalancerClass, LoadBalancerSourceRanges) are
		// copied unconditionally: unset in the desired spec is a
		// meaningful value there. The exception is IPFamilyPolicy,
		// whose default depends on the cluster's service CIDR
		// configuration, so the live (server-defaulted) value is
		// always preserved.
		if service.CreationTimestamp.IsZero() {
			service.Spec = *s.service.Spec.DeepCopy()
		} else {
			service.Spec.Selector = s.service.Spec.Selector
			if s.service.Spec.Type != "" {
				service.Spec.Type = s.service.Spec.Type
			}
			if s.service.Spec.ClusterIP != "" {
				service.Spec.ClusterIP = s.service.Spec.ClusterIP
			}
			service.Spec.PublishNotReadyAddresses = s.service.Spec.PublishNotReadyAddresses
			if s.service.Spec.ExternalName != "" {
				service.Spec.ExternalName = s.service.Spec.ExternalName
			}
			if s.service.Spec.SessionAffinity != "" {
				service.Spec.SessionAffinity = s.service.Spec.SessionAffinity
			} else {
				// the API server defaults sessionAffinity to None
				// for every Service type
				service.Spec.SessionAffinity = corev1.ServiceAffinityNone
			}
			if s.service.Spec.SessionAffinityConfig != nil {
				service.Spec.SessionAffinityConfig = s.service.Spec.SessionAffinityConfig
			}
			if s.service.Spec.IPFamilyPolicy != nil {
				service.Spec.IPFamilyPolicy = s.service.Spec.IPFamilyPolicy
			}
			if s.service.Spec.InternalTrafficPolicy != nil {
				service.Spec.InternalTrafficPolicy = s.service.Spec.InternalTrafficPolicy
			} else if service.Spec.Type != corev1.ServiceTypeExternalName {
				// the API server defaults internalTrafficPolicy to
				// Cluster for every type except ExternalName
				service.Spec.InternalTrafficPolicy = ptr.To(corev1.ServiceInternalTrafficPolicyCluster)
			}
			if s.service.Spec.ExternalTrafficPolicy != "" {
				service.Spec.ExternalTrafficPolicy = s.service.Spec.ExternalTrafficPolicy
			} else if service.Spec.Type == corev1.ServiceTypeNodePort ||
				service.Spec.Type == corev1.ServiceTypeLoadBalancer {
				// the API server defaults externalTrafficPolicy to
				// Cluster for NodePort and LoadBalancer only
				service.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyCluster
			}
			// no server default: unset means "no class" / "no
			// restriction", so the desired spec controls these
			// unconditionally and removed overrides are cleared
			service.Spec.LoadBalancerClass = s.service.Spec.LoadBalancerClass
			if len(s.service.Spec.LoadBalancerSourceRanges) == 0 {
				// normalize empty to nil, matching how the API
				// server serializes an absent list, so an empty
				// desired list does not churn a nil live value
				service.Spec.LoadBalancerSourceRanges = nil
			} else {
				service.Spec.LoadBalancerSourceRanges = s.service.Spec.LoadBalancerSourceRanges
			}
			if s.service.Spec.AllocateLoadBalancerNodePorts != nil {
				service.Spec.AllocateLoadBalancerNodePorts = s.service.Spec.AllocateLoadBalancerNodePorts
			} else if service.Spec.Type == corev1.ServiceTypeLoadBalancer {
				// the API server defaults it to true for LoadBalancer
				service.Spec.AllocateLoadBalancerNodePorts = ptr.To(true)
			}

			// Merge ports by name to preserve server-defaulted fields
			// (e.g. TargetPort, Protocol) and avoid unnecessary
			// reconcile loops. Falls back to full replacement if port
			// sets don't match by name.
			MergeServicePorts(&service.Spec.Ports, s.service.Spec.Ports)
		}

		err := controllerutil.SetControllerReference(h.GetBeforeObject(), service, h.GetScheme())
		if err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			h.GetLogger().Info(fmt.Sprintf("Service %s not found, reconcile in %s", service.Name, s.timeout))
			return ctrl.Result{RequeueAfter: s.timeout}, nil
		}
		return ctrl.Result{}, err
	}
	if op != controllerutil.OperationResultNone {
		h.GetLogger().Info(fmt.Sprintf("Service %s - %s", service.Name, op))
	}

	// update the service instance with the ip/host information
	s.clusterIPs = service.Spec.ClusterIPs
	s.ipFamilies = service.Spec.IPFamilies

	if service.Spec.Type == corev1.ServiceTypeLoadBalancer {
		if len(service.Status.LoadBalancer.Ingress) > 0 {
			for _, ingr := range service.Status.LoadBalancer.Ingress {
				s.externalIPs = append(s.externalIPs, ingr.IP)
			}
		} else {
			return ctrl.Result{}, fmt.Errorf("%w: %s LoadBalancer IP still pending", util.ErrResourceIsNotReady, s.service.Name)
		}
	}

	return ctrl.Result{}, nil
}

// Delete - delete a service.
func (s *Service) Delete(
	ctx context.Context,
	h *helper.Helper,
) error {

	err := h.GetClient().Delete(ctx, s.service)
	if err != nil && !k8s_errors.IsNotFound(err) {
		err = fmt.Errorf("error deleting service %s: %w", s.service.Name, err)
		return err
	}

	return nil
}

// DeleteServicesWithLabel - Delete all services in namespace of the obj matching label selector
func DeleteServicesWithLabel(
	ctx context.Context,
	h *helper.Helper,
	obj metav1.Object,
	labelSelectorMap map[string]string,
) error {
	// Service have not implemented DeleteAllOf
	// https://github.com/operator-framework/operator-sdk/issues/3101
	// https://github.com/kubernetes/kubernetes/issues/68468#issuecomment-419981870
	// delete services
	serviceList := &corev1.ServiceList{}
	listOpts := []client.ListOption{
		client.InNamespace(obj.GetNamespace()),
		client.MatchingLabels(labelSelectorMap),
	}

	if err := h.GetClient().List(ctx, serviceList, listOpts...); err != nil {
		err = fmt.Errorf("error listing services for %s: %w", obj.GetName(), err)
		return err
	}

	// delete all pods
	for _, pod := range serviceList.Items {
		err := h.GetClient().Delete(ctx, &pod)
		if err != nil && !k8s_errors.IsNotFound(err) {
			err = fmt.Errorf("error deleting service %s: %w", pod.Name, err)
			return err
		}
	}

	return nil
}

// GetServicesListWithLabel - Get all services in namespace of the obj matching label selector
func GetServicesListWithLabel(
	ctx context.Context,
	h *helper.Helper,
	namespace string,
	labelSelectorMap map[string]string,
) (*corev1.ServiceList, error) {

	labelSelectorString := labels.Set(labelSelectorMap).String()

	// use kclient to not use a cached client to be able to list services in namespace which are not cached
	// otherwise we hit "Error listing services for labels: map[ ... ] - unable to get: default because of unknown namespace for the cache"
	serviceList, err := h.GetKClient().CoreV1().Services(namespace).List(ctx, metav1.ListOptions{LabelSelector: labelSelectorString})
	if err != nil {
		err = fmt.Errorf("error listing services for labels: %v - %w", labelSelectorMap, err)
		return nil, err
	}

	return serviceList, nil
}

// GetServiceWithName - Get service with name in namespace
func GetServiceWithName(
	ctx context.Context,
	h *helper.Helper,
	name string,
	namespace string,
) (*corev1.Service, error) {

	service := &corev1.Service{}

	err := h.GetClient().Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, service)
	if err != nil {
		err = fmt.Errorf("error getting service %s/%s - %w", name, namespace, err)

		return nil, err
	}

	return service, nil
}

// GetServicesPortDetails - Return ServicePort with name from a Service
func GetServicesPortDetails(
	service *corev1.Service,
	portName string,
) *corev1.ServicePort {

	for _, servicePort := range service.Spec.Ports {
		if servicePort.Name == portName {
			return &servicePort
		}
	}

	return nil
}

// EndptProtocol returns the protocol for the endpoint if proto is nil http is considered
func EndptProtocol(proto *Protocol) string {
	if proto == nil {
		return string(ProtocolHTTP) + "://"
	}
	if *proto == ProtocolNone {
		return ""
	}

	return string(*proto) + "://"
}
