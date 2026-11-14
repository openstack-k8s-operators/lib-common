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

// Package networkpolicy provides utilities for managing Kubernetes NetworkPolicy resources
package networkpolicy

import (
	"context"
	"fmt"
	"time"

	"github.com/openstack-k8s-operators/lib-common/modules/common/helper"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// NewNetworkPolicy returns an initialized NetworkPolicy.
func NewNetworkPolicy(networkPolicy *networkingv1.NetworkPolicy, timeout time.Duration) *NetworkPolicy {
	return &NetworkPolicy{networkPolicy: networkPolicy, timeout: timeout}
}

// normalizePorts defaults a nil Protocol on each port in ports to TCP,
// matching the Kubernetes API server's own defaulting behavior.
func normalizePorts(ports []networkingv1.NetworkPolicyPort) {
	for i := range ports {
		if ports[i].Protocol == nil {
			ports[i].Protocol = ptr.To(corev1.ProtocolTCP)
		}
	}
}

// normalizePolicyTypes defaults spec.PolicyTypes in place when it is empty,
// matching the Kubernetes API server's own defaulting behavior: Ingress is
// always included, Egress is added only when len(spec.Egress) > 0. A spec
// with a non-empty PolicyTypes already set is left untouched.
func normalizePolicyTypes(spec *networkingv1.NetworkPolicySpec) {
	if len(spec.PolicyTypes) > 0 {
		return
	}
	spec.PolicyTypes = []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}
	if len(spec.Egress) > 0 {
		spec.PolicyTypes = append(spec.PolicyTypes, networkingv1.PolicyTypeEgress)
	}
}

// normalizeSpec normalizes spec in place: normalizePorts is applied to
// every Ingress and Egress rule's Ports, then normalizePolicyTypes is
// applied to spec itself.
func normalizeSpec(spec *networkingv1.NetworkPolicySpec) {
	for i := range spec.Ingress {
		normalizePorts(spec.Ingress[i].Ports)
	}
	for i := range spec.Egress {
		normalizePorts(spec.Egress[i].Ports)
	}
	normalizePolicyTypes(spec)
}

// CreateOrPatch creates or patches the wrapped NetworkPolicy, requeueing
// after the configured timeout if the API returns NotFound.
func (n *NetworkPolicy) CreateOrPatch(
	ctx context.Context,
	h *helper.Helper,
) (ctrl.Result, error) {
	networkPolicy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      n.networkPolicy.Name,
			Namespace: n.networkPolicy.Namespace,
		},
	}

	op, err := controllerutil.CreateOrPatch(ctx, h.GetClient(), networkPolicy, func() error {
		networkPolicy.Labels = util.MergeStringMaps(n.networkPolicy.Labels, networkPolicy.Labels)
		networkPolicy.Annotations = util.MergeStringMaps(n.networkPolicy.Annotations, networkPolicy.Annotations)
		// Copy the spec so normalization does not write through slices shared
		// with the caller's NetworkPolicy object.
		networkPolicy.Spec = *n.networkPolicy.Spec.DeepCopy()
		normalizeSpec(&networkPolicy.Spec)

		return controllerutil.SetControllerReference(h.GetBeforeObject(), networkPolicy, h.GetScheme())
	})
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			h.GetLogger().Info(fmt.Sprintf("NetworkPolicy %s not found, reconcile in %s", networkPolicy.Name, n.timeout))
			return ctrl.Result{RequeueAfter: n.timeout}, nil
		}
		return ctrl.Result{}, err
	}
	if op != controllerutil.OperationResultNone {
		h.GetLogger().Info(fmt.Sprintf("NetworkPolicy %s - %s", networkPolicy.Name, op))
	}

	return ctrl.Result{}, nil
}

// Delete - delete a NetworkPolicy.
func (n *NetworkPolicy) Delete(
	ctx context.Context,
	h *helper.Helper,
) error {
	err := h.GetClient().Delete(ctx, n.networkPolicy)
	if err != nil && !k8s_errors.IsNotFound(err) {
		return fmt.Errorf("error deleting NetworkPolicy %s: %w", n.networkPolicy.Name, err)
	}
	return nil
}
