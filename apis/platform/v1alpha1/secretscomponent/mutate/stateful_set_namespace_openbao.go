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

package mutate

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/nukleros/operator-builder-tools/pkg/controller/workload"

	platformv1alpha1 "github.com/nukleros/support-services-operator/apis/platform/v1alpha1"
	setupv1alpha1 "github.com/nukleros/support-services-operator/apis/setup/v1alpha1"
)

// MutateStatefulSetNamespaceOpenbao mutates the StatefulSet resource with name openbao.
func MutateStatefulSetNamespaceOpenbao(
	original client.Object,
	parent *platformv1alpha1.SecretsComponent, collection *setupv1alpha1.SupportServices,
	reconciler workload.Reconciler, req *workload.Request,
) ([]client.Object, error) {
	// if either the reconciler or request are found to be nil, return the base object.
	if reconciler == nil || req == nil {
		return []client.Object{original}, nil
	}

	u, ok := original.(*unstructured.Unstructured)
	if !ok {
		return nil, fmt.Errorf("expected *unstructured.Unstructured, got %T", original)
	}

	// An empty storageClassName explicitly disables dynamic provisioning in
	// Kubernetes - that's different from omitting the field, which lets the
	// cluster's default StorageClass apply. Remove the key entirely when the
	// user hasn't set a class, so an unset field behaves like an unset field.
	classByVolumeName := map[string]string{
		"data":  parent.Spec.Openbao.Storage.Data.Class,
		"audit": parent.Spec.Openbao.Storage.Audit.Class,
	}

	templates, found, err := unstructured.NestedFieldNoCopy(u.Object, "spec", "volumeClaimTemplates")
	if err != nil {
		return nil, fmt.Errorf("unable to read spec.volumeClaimTemplates: %w", err)
	}

	if found {
		templateSlice, ok := templates.([]interface{})
		if !ok {
			return nil, fmt.Errorf("expected spec.volumeClaimTemplates to be a slice, got %T", templates)
		}

		for _, template := range templateSlice {
			templateMap, ok := template.(map[string]interface{})
			if !ok {
				continue
			}

			name, _, _ := unstructured.NestedString(templateMap, "metadata", "name")

			class, tracked := classByVolumeName[name]
			if !tracked || class != "" {
				continue
			}

			specMap, ok := templateMap["spec"].(map[string]interface{})
			if !ok {
				continue
			}

			delete(specMap, "storageClassName")
		}
	}

	if err := mutateOpenbaoScheduling(u, parent); err != nil {
		return nil, err
	}

	return []client.Object{u}, nil
}

var openbaoTolerationEffects = map[string]bool{
	"NoSchedule":       true,
	"PreferNoSchedule": true,
	"NoExecute":        true,
}

// mutateOpenbaoScheduling applies the node selector, tolerations and zone
// spread of the OpenBao spec to the pod template.
func mutateOpenbaoScheduling(u *unstructured.Unstructured, parent *platformv1alpha1.SecretsComponent) error {
	spec := parent.Spec.Openbao
	podSpecPath := []string{"spec", "template", "spec"}

	if len(spec.NodeSelector) > 0 {
		selector, _, err := unstructured.NestedStringMap(u.Object, append(podSpecPath, "nodeSelector")...)
		if err != nil {
			return fmt.Errorf("unable to read the pod nodeSelector: %w", err)
		}

		if selector == nil {
			selector = map[string]string{}
		}

		for k, v := range spec.NodeSelector {
			selector[k] = v
		}

		if err := unstructured.SetNestedStringMap(u.Object, selector, append(podSpecPath, "nodeSelector")...); err != nil {
			return fmt.Errorf("unable to set the pod nodeSelector: %w", err)
		}
	}

	if len(spec.Tolerations) > 0 {
		raw, _, err := unstructured.NestedFieldNoCopy(u.Object, append(podSpecPath, "tolerations")...)
		if err != nil {
			return fmt.Errorf("unable to read the pod tolerations: %w", err)
		}

		tolerations, _ := raw.([]interface{})

		for _, entry := range spec.Tolerations {
			toleration, err := parseOpenbaoToleration(entry)
			if err != nil {
				return err
			}

			tolerations = append(tolerations, toleration)
		}

		if err := unstructured.SetNestedField(u.Object, tolerations, append(podSpecPath, "tolerations")...); err != nil {
			return fmt.Errorf("unable to set the pod tolerations: %w", err)
		}
	}

	if spec.ZoneSpread {
		return spreadOpenbaoAcrossZones(u, podSpecPath, int64(spec.Replicas))
	}

	return nil
}

// parseOpenbaoToleration turns 'key=value:Effect' (operator Equal) or
// 'key:Effect' (operator Exists) into a pod toleration.
func parseOpenbaoToleration(entry string) (map[string]interface{}, error) {
	idx := strings.LastIndex(entry, ":")
	if idx < 0 {
		return nil, fmt.Errorf("invalid openbao.tolerations entry %q, expected key=value:Effect or key:Effect", entry)
	}

	taint, effect := entry[:idx], entry[idx+1:]
	if !openbaoTolerationEffects[effect] {
		return nil, fmt.Errorf("invalid openbao.tolerations entry %q: effect %q must be NoSchedule, PreferNoSchedule or NoExecute",
			entry, effect)
	}

	key, value, hasValue := strings.Cut(taint, "=")
	if key == "" {
		return nil, fmt.Errorf("invalid openbao.tolerations entry %q: key is empty", entry)
	}

	toleration := map[string]interface{}{
		"key":      key,
		"operator": "Exists",
		"effect":   effect,
	}

	if hasValue {
		toleration["operator"] = "Equal"
		toleration["value"] = value
	}

	return toleration, nil
}

// spreadOpenbaoAcrossZones requires every replica on its own node and zone.  The
// label selector of the vendored preferred anti-affinity term is reused so both
// stay in step with the pod labels.
func spreadOpenbaoAcrossZones(u *unstructured.Unstructured, podSpecPath []string, replicas int64) error {
	// the generated objects hold plain ints (e.g. the term weight) that the
	// copying unstructured helpers cannot deep copy, so read without copying.
	rawTerms, found, err := unstructured.NestedFieldNoCopy(u.Object,
		append(podSpecPath, "affinity", "podAntiAffinity", "preferredDuringSchedulingIgnoredDuringExecution")...)
	if err != nil {
		return fmt.Errorf("unable to read the pod anti-affinity: %w", err)
	}

	terms, _ := rawTerms.([]interface{})
	if !found || len(terms) == 0 {
		return fmt.Errorf("pod anti-affinity term not found in the openbao StatefulSet, unable to spread across zones")
	}

	term, _ := terms[0].(map[string]interface{})

	selector, found, err := unstructured.NestedMap(term, "podAffinityTerm", "labelSelector")
	if err != nil || !found {
		return fmt.Errorf("pod anti-affinity labelSelector not found in the openbao StatefulSet, unable to spread across zones: %v", err)
	}

	err = unstructured.SetNestedField(u.Object, map[string]interface{}{
		"requiredDuringSchedulingIgnoredDuringExecution": []interface{}{
			map[string]interface{}{
				"labelSelector": runtime.DeepCopyJSONValue(selector),
				"topologyKey":   "kubernetes.io/hostname",
			},
		},
	}, append(podSpecPath, "affinity", "podAntiAffinity")...)
	if err != nil {
		return fmt.Errorf("unable to set the pod anti-affinity: %w", err)
	}

	constraint := map[string]interface{}{
		"maxSkew":            int64(1),
		"topologyKey":        "topology.kubernetes.io/zone",
		"whenUnsatisfiable":  "DoNotSchedule",
		"nodeAffinityPolicy": "Honor",
		"nodeTaintsPolicy":   "Honor",
		"labelSelector":      runtime.DeepCopyJSONValue(selector),
	}

	if replicas > 0 {
		constraint["minDomains"] = replicas
	}

	if err := unstructured.SetNestedField(u.Object, []interface{}{constraint},
		append(podSpecPath, "topologySpreadConstraints")...); err != nil {
		return fmt.Errorf("unable to set the pod topologySpreadConstraints: %w", err)
	}

	return nil
}
