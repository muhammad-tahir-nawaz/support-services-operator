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
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/nukleros/operator-builder-tools/pkg/controller/workload"

	platformv1alpha1 "github.com/nukleros/support-services-operator/apis/platform/v1alpha1"
	setupv1alpha1 "github.com/nukleros/support-services-operator/apis/setup/v1alpha1"
)

// MutateDeploymentNamespaceOpenbaoAgentInjector mutates the Deployment resource with name openbao-agent-injector.
func MutateDeploymentNamespaceOpenbaoAgentInjector(
	original client.Object,
	parent *platformv1alpha1.SecretsComponent, collection *setupv1alpha1.SupportServices,
	reconciler workload.Reconciler, req *workload.Request,
) ([]client.Object, error) {
	// if either the reconciler or request are found to be nil, return the base object.
	if reconciler == nil || req == nil {
		return []client.Object{original}, nil
	}

	if !parent.Spec.Openbao.Tls.Enabled {
		return []client.Object{original}, nil
	}

	u, ok := original.(*unstructured.Unstructured)
	if !ok {
		return nil, fmt.Errorf("expected *unstructured.Unstructured, got %T", original)
	}

	// the injected agents reach OpenBao through the https listener
	rawContainers, _, err := unstructured.NestedFieldNoCopy(u.Object, "spec", "template", "spec", "containers")
	if err != nil {
		return nil, fmt.Errorf("unable to read the injector containers: %w", err)
	}

	containers, _ := rawContainers.([]interface{})

	for _, rawContainer := range containers {
		container, _ := rawContainer.(map[string]interface{})

		env, _ := container["env"].([]interface{})
		for _, rawEnv := range env {
			entry, _ := rawEnv.(map[string]interface{})

			value, _ := entry["value"].(string)
			if entry["name"] == "AGENT_INJECT_VAULT_ADDR" && strings.HasPrefix(value, "http://") {
				entry["value"] = "https://" + strings.TrimPrefix(value, "http://")

				return []client.Object{u}, nil
			}
		}
	}

	return nil, fmt.Errorf("env AGENT_INJECT_VAULT_ADDR with an http:// value not found in the openbao agent injector, unable to enable tls")
}
