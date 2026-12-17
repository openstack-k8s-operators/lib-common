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

package service

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// MergeServicePorts merges desired service port specs into existing ports
// matched by name. It starts from the desired port and preserves only the
// server-defaulted Protocol from the existing port when the desired spec
// doesn't explicitly set it. All other fields come from the desired spec.
//
// An omitted TargetPort is normalized to the desired Port, matching the
// Kubernetes defaulting rule (a Service created with the same spec would get
// TargetPort = Port). This keeps create and update behavior consistent when
// the desired Port changes. Callers that need to keep backend routing on the
// original port must supply an explicit TargetPort in the desired spec.
//
// When port counts differ or a desired port name is not found in existing, the
// existing slice is replaced with the desired ports.
func MergeServicePorts(existing *[]corev1.ServicePort, desired []corev1.ServicePort) {
	if len(*existing) != len(desired) {
		*existing = desired
		return
	}
	// Both empty: nothing to merge. Return without touching *existing so
	// a nil slice is not replaced by an empty one (the difference would
	// be detected as a change on every reconcile).
	if len(desired) == 0 {
		return
	}

	existingByName := make(map[string]int, len(*existing))
	for i := range *existing {
		existingByName[(*existing)[i].Name] = i
	}

	for _, d := range desired {
		idx, ok := existingByName[d.Name]
		if !ok {
			*existing = desired
			return
		}
		// Preserve the server-defaulted Protocol from the existing port
		// only when the desired spec doesn't explicitly set it.
		if d.Protocol == "" {
			d.Protocol = (*existing)[idx].Protocol
		}
		// Normalize an omitted TargetPort to the desired Port, matching
		// Kubernetes defaulting, instead of retaining the live target.
		if d.TargetPort == (intstr.IntOrString{}) {
			d.TargetPort = intstr.FromInt32(d.Port)
		}
		(*existing)[idx] = d
	}
}
