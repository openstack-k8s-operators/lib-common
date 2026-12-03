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
package functional

import (
	"context"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2" // nolint:revive
	. "github.com/onsi/gomega"    // nolint:revive
	"github.com/openstack-k8s-operators/lib-common/modules/common/helper"
	"github.com/openstack-k8s-operators/lib-common/modules/common/networkpolicy"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// patchCountingClient records Patch calls so tests can assert that a reconcile
// did not issue an update.
type patchCountingClient struct {
	client.Client
	patches int
}

func (c *patchCountingClient) Patch(
	ctx context.Context,
	obj client.Object,
	patch client.Patch,
	opts ...client.PatchOption,
) error {
	c.patches++
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func getExampleNetworkPolicy(namespace string) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-network-policy",
			Namespace: namespace,
			Labels: map[string]string{
				"app":     "test-app",
				"replace": "old-value",
			},
			Annotations: map[string]string{
				"description": "old description",
				"keep":        "me",
			},
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{"service": "servicename"},
			},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{
					From: []networkingv1.NetworkPolicyPeer{
						{PodSelector: &metav1.LabelSelector{}},
					},
					Ports: []networkingv1.NetworkPolicyPort{
						{Port: ptr.To(intstr.FromInt32(9292))},
					},
				},
			},
			Egress: []networkingv1.NetworkPolicyEgressRule{
				{
					Ports: []networkingv1.NetworkPolicyPort{
						{Port: ptr.To(intstr.FromInt32(5000))},
					},
				},
			},
		},
	}
}

var _ = Describe("networkpolicy package", func() {
	var namespace string

	BeforeEach(func() {
		// NOTE(gibi): We need to create a unique namespace for each test run
		// as namespaces cannot be deleted in a locally running envtest. See
		// https://book.kubebuilder.io/reference/envtest.html#namespace-usage-limitation
		namespace = uuid.New().String()
		th.CreateNamespace(namespace)
		// We still request the delete of the Namespace to properly cleanup if
		// we run the test in an existing cluster.
		DeferCleanup(th.DeleteNamespace, namespace)
	})

	It("creates network policy with defaults", func() {
		desired := getExampleNetworkPolicy(namespace)
		np := networkpolicy.NewNetworkPolicy(desired, timeout)

		_, err := np.CreateOrPatch(ctx, h)
		Expect(err).ShouldNot(HaveOccurred())

		// Normalization is applied to a copy, so the wrapped object is not
		// mutated through slices shared with the desired spec.
		Expect(desired.Spec.Ingress[0].Ports[0].Protocol).To(BeNil())
		Expect(desired.Spec.Egress[0].Ports[0].Protocol).To(BeNil())

		created := &networkingv1.NetworkPolicy{}
		Expect(cClient.Get(ctx, types.NamespacedName{
			Namespace: namespace,
			Name:      "test-network-policy",
		}, created)).To(Succeed())

		Expect(created.Labels).To(HaveKeyWithValue("app", "test-app"))
		Expect(created.Labels).To(HaveKeyWithValue("replace", "old-value"))
		Expect(created.Annotations).To(HaveKeyWithValue("description", "old description"))
		Expect(created.Annotations).To(HaveKeyWithValue("keep", "me"))
		Expect(created.Spec.PodSelector.MatchLabels).To(HaveKeyWithValue("service", "servicename"))
		// The API server applies these same defaults, so this spec only checks
		// the persisted result; the zero-Patch spec proves normalizeSpec runs.
		Expect(created.Spec.PolicyTypes).To(ConsistOf(
			networkingv1.PolicyTypeIngress,
			networkingv1.PolicyTypeEgress,
		))
		Expect(created.Spec.Ingress).To(HaveLen(1))
		Expect(created.Spec.Ingress[0].Ports).To(HaveLen(1))
		Expect(created.Spec.Ingress[0].Ports[0].Protocol).ToNot(BeNil())
		Expect(*created.Spec.Ingress[0].Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
		Expect(created.Spec.Egress).To(HaveLen(1))
		Expect(created.Spec.Egress[0].Ports).To(HaveLen(1))
		Expect(created.Spec.Egress[0].Ports[0].Protocol).ToNot(BeNil())
		Expect(*created.Spec.Egress[0].Ports[0].Protocol).To(Equal(corev1.ProtocolTCP))
		Expect(created.OwnerReferences).To(HaveLen(1))
		Expect(created.OwnerReferences[0].Name).To(Equal(h.GetBeforeObject().GetName()))
		Expect(created.OwnerReferences[0].Controller).ToNot(BeNil())
		Expect(*created.OwnerReferences[0].Controller).To(BeTrue())
	})

	It("does not patch an unchanged network policy", func() {
		_, err := networkpolicy.NewNetworkPolicy(
			getExampleNetworkPolicy(namespace), timeout,
		).CreateOrPatch(ctx, h)
		Expect(err).ShouldNot(HaveOccurred())

		// Count Patch calls on the second, unchanged reconcile.
		counting := &patchCountingClient{Client: cClient}
		hCounting, err := helper.NewHelper(
			h.GetBeforeObject(), counting, nil, testEnv.Scheme, ctrl.Log,
		)
		Expect(err).ShouldNot(HaveOccurred())

		// Reconciling an unchanged spec must not issue a Patch.
		_, err = networkpolicy.NewNetworkPolicy(
			getExampleNetworkPolicy(namespace), timeout,
		).CreateOrPatch(ctx, hCounting)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(counting.patches).To(BeZero())
	})

	It("merges labels and annotations and updates the spec on subsequent CreateOrPatch calls", func() {
		_, err := networkpolicy.NewNetworkPolicy(
			getExampleNetworkPolicy(namespace), timeout,
		).CreateOrPatch(ctx, h)
		Expect(err).ShouldNot(HaveOccurred())

		desired := getExampleNetworkPolicy(namespace)
		desired.Labels = map[string]string{
			"tier":    "backend",
			"replace": "new-value",
		}
		desired.Annotations = map[string]string{
			"description": "new description",
			"extra":       "yes",
		}
		// Replace the selector entirely to show that the spec is not merged.
		desired.Spec.PodSelector.MatchLabels = map[string]string{"owner": "ownername"}
		desired.Spec.Ingress[0].Ports[0].Port = ptr.To(intstr.FromInt32(9293))
		desired.Spec.Egress[0].Ports[0].Port = ptr.To(intstr.FromInt32(5001))

		_, err = networkpolicy.NewNetworkPolicy(desired, timeout).CreateOrPatch(ctx, h)
		Expect(err).ShouldNot(HaveOccurred())

		updated := &networkingv1.NetworkPolicy{}
		Expect(cClient.Get(ctx, types.NamespacedName{
			Namespace: namespace,
			Name:      "test-network-policy",
		}, updated)).To(Succeed())

		// Labels and annotations are merged with, not replaced by, the desired
		// values; a key present in both is taken from the desired object.
		Expect(updated.Labels).To(HaveKeyWithValue("app", "test-app"))
		Expect(updated.Labels).To(HaveKeyWithValue("tier", "backend"))
		Expect(updated.Labels).To(HaveKeyWithValue("replace", "new-value"))
		Expect(updated.Annotations).To(HaveKeyWithValue("keep", "me"))
		Expect(updated.Annotations).To(HaveKeyWithValue("description", "new description"))
		Expect(updated.Annotations).To(HaveKeyWithValue("extra", "yes"))

		// The spec is replaced with the desired one, the key that is absent from
		// the desired selector is gone.
		Expect(updated.Spec.PodSelector.MatchLabels).To(Equal(map[string]string{"owner": "ownername"}))
		Expect(updated.Spec.Ingress).To(HaveLen(1))
		Expect(updated.Spec.Ingress[0].Ports).To(HaveLen(1))
		Expect(updated.Spec.Ingress[0].Ports[0].Port.IntVal).To(Equal(int32(9293)))
		Expect(updated.Spec.Egress).To(HaveLen(1))
		Expect(updated.Spec.Egress[0].Ports).To(HaveLen(1))
		Expect(updated.Spec.Egress[0].Ports[0].Port.IntVal).To(Equal(int32(5001)))
		Expect(updated.OwnerReferences).To(HaveLen(1))
	})

	It("removes rules that are absent from the desired spec", func() {
		_, err := networkpolicy.NewNetworkPolicy(
			getExampleNetworkPolicy(namespace), timeout,
		).CreateOrPatch(ctx, h)
		Expect(err).ShouldNot(HaveOccurred())

		desired := getExampleNetworkPolicy(namespace)
		desired.Spec.Egress = nil

		_, err = networkpolicy.NewNetworkPolicy(desired, timeout).CreateOrPatch(ctx, h)
		Expect(err).ShouldNot(HaveOccurred())

		updated := &networkingv1.NetworkPolicy{}
		Expect(cClient.Get(ctx, types.NamespacedName{
			Namespace: namespace,
			Name:      "test-network-policy",
		}, updated)).To(Succeed())

		// The spec is replaced, so dropping the egress rules removes
		// them and PolicyTypes is recomputed as Ingress-only.
		Expect(updated.Spec.Egress).To(BeEmpty())
		Expect(updated.Spec.PolicyTypes).To(ConsistOf(networkingv1.PolicyTypeIngress))
		Expect(updated.Spec.Ingress).To(HaveLen(1))
	})

	It("deletes the network policy and treats a missing object as success", func() {
		np := networkpolicy.NewNetworkPolicy(getExampleNetworkPolicy(namespace), timeout)
		_, err := np.CreateOrPatch(ctx, h)
		Expect(err).ShouldNot(HaveOccurred())

		Expect(np.Delete(ctx, h)).To(Succeed())

		missing := &networkingv1.NetworkPolicy{}
		err = cClient.Get(ctx, types.NamespacedName{
			Namespace: namespace,
			Name:      "test-network-policy",
		}, missing)
		Expect(k8s_errors.IsNotFound(err)).To(BeTrue())

		// Deleting again is idempotent: NotFound is not surfaced as an error.
		Expect(np.Delete(ctx, h)).To(Succeed())
	})
})
