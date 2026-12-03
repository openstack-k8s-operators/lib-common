/*
Copyright 2026 Red Hat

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

package networkpolicy

import (
	"testing"
	"time"

	. "github.com/onsi/gomega" // nolint:revive
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
)

const testTimeout = 5 * time.Second

// portWithoutProtocol returns a NetworkPolicyPort with a port number but no
// protocol, so tests can exercise the defaulting performed by the package.
func portWithoutProtocol(port int32) networkingv1.NetworkPolicyPort {
	return networkingv1.NetworkPolicyPort{Port: ptr.To(intstr.FromInt32(port))}
}

func TestNormalizePorts(t *testing.T) {
	t.Run("nil or empty ports is a no-op", func(t *testing.T) {
		g := NewWithT(t)

		var nilPorts []networkingv1.NetworkPolicyPort
		normalizePorts(nilPorts)
		g.Expect(nilPorts).To(BeNil())

		emptyPorts := []networkingv1.NetworkPolicyPort{}
		normalizePorts(emptyPorts)
		g.Expect(emptyPorts).To(BeEmpty())
	})

	t.Run("nil protocol defaults to TCP while explicit protocols are preserved", func(t *testing.T) {
		g := NewWithT(t)

		ports := []networkingv1.NetworkPolicyPort{
			portWithoutProtocol(9292),
			{Protocol: ptr.To(corev1.ProtocolUDP), Port: ptr.To(intstr.FromInt32(53))},
			portWithoutProtocol(443),
		}

		normalizePorts(ports)

		g.Expect(ports[0].Protocol).ToNot(BeNil())
		g.Expect(*ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
		g.Expect(ports[1].Protocol).ToNot(BeNil())
		g.Expect(*ports[1].Protocol).To(Equal(corev1.ProtocolUDP))
		g.Expect(ports[2].Protocol).ToNot(BeNil())
		g.Expect(*ports[2].Protocol).To(Equal(corev1.ProtocolTCP))

		// The port numbers must not be disturbed by normalization.
		g.Expect(ports[0].Port).ToNot(BeNil())
		g.Expect(*ports[0].Port).To(Equal(intstr.FromInt32(9292)))
		g.Expect(ports[1].Port).ToNot(BeNil())
		g.Expect(*ports[1].Port).To(Equal(intstr.FromInt32(53)))
		g.Expect(ports[2].Port).ToNot(BeNil())
		g.Expect(*ports[2].Port).To(Equal(intstr.FromInt32(443)))
	})
}

func TestNormalizePolicyTypes(t *testing.T) {
	tests := []struct {
		name string
		spec networkingv1.NetworkPolicySpec
		want []networkingv1.PolicyType
	}{
		{
			name: "explicit non-empty PolicyTypes is left untouched",
			spec: networkingv1.NetworkPolicySpec{
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
				Ingress:     []networkingv1.NetworkPolicyIngressRule{{}},
			},
			want: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
		},
		{
			name: "nil PolicyTypes with no rules defaults to Ingress",
			spec: networkingv1.NetworkPolicySpec{},
			want: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
		},
		{
			name: "empty PolicyTypes with no rules defaults to Ingress",
			spec: networkingv1.NetworkPolicySpec{
				PolicyTypes: []networkingv1.PolicyType{},
			},
			want: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
		},
		{
			name: "nil PolicyTypes with only Ingress rules defaults to Ingress",
			spec: networkingv1.NetworkPolicySpec{
				Ingress: []networkingv1.NetworkPolicyIngressRule{{}},
			},
			want: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
		},
		{
			name: "empty PolicyTypes with only Ingress rules defaults to Ingress",
			spec: networkingv1.NetworkPolicySpec{
				PolicyTypes: []networkingv1.PolicyType{},
				Ingress:     []networkingv1.NetworkPolicyIngressRule{{}},
			},
			want: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
		},
		{
			name: "nil PolicyTypes with Egress rules defaults to Ingress and Egress",
			spec: networkingv1.NetworkPolicySpec{
				Egress: []networkingv1.NetworkPolicyEgressRule{{}},
			},
			want: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
		},
		{
			name: "empty PolicyTypes with Egress rules defaults to Ingress and Egress in order",
			spec: networkingv1.NetworkPolicySpec{
				PolicyTypes: []networkingv1.PolicyType{},
				Ingress:     []networkingv1.NetworkPolicyIngressRule{{}},
				Egress:      []networkingv1.NetworkPolicyEgressRule{{}},
			},
			want: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)

			spec := tt.spec
			normalizePolicyTypes(&spec)

			g.Expect(spec.PolicyTypes).To(Equal(tt.want))
		})
	}
}

func TestNormalizeSpec(t *testing.T) {
	g := NewWithT(t)

	spec := networkingv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{
			MatchLabels: map[string]string{"app": "demo"},
		},
		Ingress: []networkingv1.NetworkPolicyIngressRule{
			{
				Ports: []networkingv1.NetworkPolicyPort{
					portWithoutProtocol(80),
					{Protocol: ptr.To(corev1.ProtocolUDP), Port: ptr.To(intstr.FromInt32(53))},
				},
			},
			{
				Ports: []networkingv1.NetworkPolicyPort{
					portWithoutProtocol(443),
				},
			},
			{},
		},
		Egress: []networkingv1.NetworkPolicyEgressRule{
			{
				Ports: []networkingv1.NetworkPolicyPort{
					portWithoutProtocol(5000),
					{Protocol: ptr.To(corev1.ProtocolSCTP)},
				},
			},
		},
	}

	normalizeSpec(&spec)

	// Every ingress port gets a protocol, explicitly set values are kept.
	g.Expect(spec.Ingress).To(HaveLen(3))
	g.Expect(spec.Ingress[0].Ports).To(HaveLen(2))
	g.Expect(spec.Ingress[0].Ports[0].Protocol).ToNot(BeNil())
	g.Expect(*spec.Ingress[0].Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
	g.Expect(spec.Ingress[0].Ports[1].Protocol).ToNot(BeNil())
	g.Expect(*spec.Ingress[0].Ports[1].Protocol).To(Equal(corev1.ProtocolUDP))
	g.Expect(spec.Ingress[1].Ports[0].Protocol).ToNot(BeNil())
	g.Expect(*spec.Ingress[1].Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
	// A rule without ports stays without ports.
	g.Expect(spec.Ingress[2].Ports).To(BeNil())

	// Every egress port gets a protocol, explicitly set values are kept.
	g.Expect(spec.Egress).To(HaveLen(1))
	g.Expect(spec.Egress[0].Ports).To(HaveLen(2))
	g.Expect(spec.Egress[0].Ports[0].Protocol).ToNot(BeNil())
	g.Expect(*spec.Egress[0].Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
	g.Expect(spec.Egress[0].Ports[1].Protocol).ToNot(BeNil())
	g.Expect(*spec.Egress[0].Ports[1].Protocol).To(Equal(corev1.ProtocolSCTP))

	// Because Egress rules exist, both directions are enabled.
	g.Expect(spec.PolicyTypes).To(Equal([]networkingv1.PolicyType{
		networkingv1.PolicyTypeIngress,
		networkingv1.PolicyTypeEgress,
	}))
}

func TestNewNetworkPolicy(t *testing.T) {
	g := NewWithT(t)

	np := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "example",
			Namespace: "namespace",
		},
	}

	wrapped := NewNetworkPolicy(np, testTimeout)

	g.Expect(wrapped).NotTo(BeNil())
	// The wrapper retains the object and timeout it was given.
	g.Expect(wrapped.networkPolicy).To(BeIdenticalTo(np))
	g.Expect(wrapped.timeout).To(Equal(testTimeout))
}
