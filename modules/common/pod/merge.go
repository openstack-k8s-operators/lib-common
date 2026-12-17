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

package pod

import (
	corev1 "k8s.io/api/core/v1"
)

// MergeContainersByName merges desired container specs into existing containers
// matched by name. It starts from the desired container and preserves only the
// server-defaulted fields (TerminationMessagePath, TerminationMessagePolicy,
// ImagePullPolicy) from the existing container. All other fields come from the
// desired spec, which ensures that new fields added in future Kubernetes
// versions are not silently dropped.
//
// The merged containers are emitted in the desired order. This matters for
// init containers, whose order defines the initialization sequence.
//
// When container counts differ or a desired container name is not found in
// existing, the existing slice is replaced with the desired containers.
func MergeContainersByName(existing *[]corev1.Container, desired []corev1.Container) {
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

	existingByName := make(map[string]*corev1.Container, len(*existing))
	for i := range *existing {
		existingByName[(*existing)[i].Name] = &(*existing)[i]
	}

	merged := make([]corev1.Container, 0, len(desired))
	for _, d := range desired {
		e, ok := existingByName[d.Name]
		if !ok {
			*existing = desired
			return
		}
		// Preserve server-defaulted fields from the existing container
		// only when the desired spec doesn't explicitly set them.
		if d.ImagePullPolicy == "" {
			d.ImagePullPolicy = e.ImagePullPolicy
		}
		if d.TerminationMessagePath == "" {
			d.TerminationMessagePath = e.TerminationMessagePath
		}
		if d.TerminationMessagePolicy == "" {
			d.TerminationMessagePolicy = e.TerminationMessagePolicy
		}
		merged = append(merged, d)
	}
	*existing = merged
}
