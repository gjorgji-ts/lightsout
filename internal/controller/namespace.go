/*
Copyright 2026.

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

package controller

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	lightsoutv1alpha1 "github.com/gjorgji-ts/lightsout/api/v1alpha1"
	"github.com/gjorgji-ts/lightsout/internal/constants"
)

// SystemNamespaces that should always be excluded
var SystemNamespaces = map[string]bool{
	"kube-system":     true,
	"kube-public":     true,
	"kube-node-lease": true,
}

// DiscoverNamespaces returns the list of namespaces to manage based on the schedule spec
func DiscoverNamespaces(ctx context.Context, c client.Client, spec *lightsoutv1alpha1.LightsOutScheduleSpec) ([]string, error) {
	namespaceSet := make(map[string]bool)

	// Add namespaces from label selector
	if spec.NamespaceSelector != nil {
		selector, err := metav1.LabelSelectorAsSelector(spec.NamespaceSelector)
		if err != nil {
			return nil, err
		}

		var namespaceList corev1.NamespaceList
		if err := c.List(ctx, &namespaceList, &client.ListOptions{
			LabelSelector: selector,
		}); err != nil {
			return nil, err
		}

		for _, ns := range namespaceList.Items {
			namespaceSet[ns.Name] = true
		}
	}

	// Add explicit namespaces (UNION behavior)
	for _, ns := range spec.Namespaces {
		namespaceSet[ns] = true
	}

	// Remove excluded namespaces
	for _, ns := range spec.ExcludeNamespaces {
		delete(namespaceSet, ns)
	}

	// Remove system namespaces
	for ns := range SystemNamespaces {
		delete(namespaceSet, ns)
	}

	// Convert to sorted slice
	result := make([]string, 0, len(namespaceSet))
	for ns := range namespaceSet {
		result = append(result, ns)
	}
	sort.Strings(result)

	return result, nil
}

// maxSkippedWorkloads caps status.skippedWorkloads, so a large cluster cannot grow
// the status object without bound. It matches the MaxItems marker on the API type.
const maxSkippedWorkloads = 50

// isAlwaysOn reports whether an object carries the always-on annotation with a true
// value. Any other value, including one that does not parse, means the object follows
// its schedule.
func isAlwaysOn(annotations map[string]string) bool {
	on, _ := strconv.ParseBool(annotations[constants.AlwaysOnAnnotation])
	return on
}

// FilterAlwaysOnNamespaces splits namespaces into the ones the schedule manages and the
// ones that carry the always-on annotation. The schedule drops an always-on namespace
// whole, like spec.excludeNamespaces, so it also skips the custom resources and GitOps
// resources in it. The Namespace list comes from the informer cache.
func FilterAlwaysOnNamespaces(ctx context.Context, c client.Client, namespaces []string) (kept, alwaysOn []string, err error) {
	var list corev1.NamespaceList
	if err := c.List(ctx, &list); err != nil {
		return nil, nil, fmt.Errorf("listing namespaces: %w", err)
	}
	on := make(map[string]bool)
	for i := range list.Items {
		if isAlwaysOn(list.Items[i].Annotations) {
			on[list.Items[i].Name] = true
		}
	}
	for _, ns := range namespaces {
		if on[ns] {
			alwaysOn = append(alwaysOn, ns)
		} else {
			kept = append(kept, ns)
		}
	}
	return kept, alwaysOn, nil
}

// skippedStatus builds status.skippedWorkloads from the always-on namespaces and the
// workloads one scaling pass skipped. Namespaces come first, because one namespace
// entry stands for everything in it. It caps the result at maxSkippedWorkloads.
func skippedStatus(alwaysOnNamespaces []string, workloads []lightsoutv1alpha1.SkippedWorkload) []lightsoutv1alpha1.SkippedWorkload {
	out := make([]lightsoutv1alpha1.SkippedWorkload, 0, len(alwaysOnNamespaces)+len(workloads))
	for _, ns := range alwaysOnNamespaces {
		out = append(out, lightsoutv1alpha1.SkippedWorkload{Kind: "Namespace", Name: ns, Reason: skipReasonAlwaysOn})
	}
	out = append(out, workloads...)
	if len(out) > maxSkippedWorkloads {
		out = out[:maxSkippedWorkloads]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ShouldExcludeWorkload checks if a workload should be excluded based on labels
func ShouldExcludeWorkload(workloadLabels map[string]string, excludeSelector *metav1.LabelSelector) (bool, error) {
	if excludeSelector == nil {
		return false, nil
	}

	selector, err := metav1.LabelSelectorAsSelector(excludeSelector)
	if err != nil {
		return false, err
	}

	return selector.Matches(labels.Set(workloadLabels)), nil
}

// FilterNamespacesWithLocalSchedules removes any namespace from the list that
// contains at least one LightsOutNamespaceSchedule. This implements the
// "namespace schedule overrides global schedule" precedence rule.
func FilterNamespacesWithLocalSchedules(ctx context.Context, c client.Client, namespaces []string) ([]string, error) {
	result := namespaces[:0:0]
	for _, ns := range namespaces {
		var localSchedules lightsoutv1alpha1.LightsOutNamespaceScheduleList
		if err := c.List(ctx, &localSchedules, client.InNamespace(ns), client.Limit(1)); err != nil {
			return nil, fmt.Errorf("listing LightsOutNamespaceSchedule in %s: %w", ns, err)
		}
		if len(localSchedules.Items) == 0 {
			result = append(result, ns)
		}
	}
	return result, nil
}
