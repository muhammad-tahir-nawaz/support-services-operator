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

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/nukleros/operator-builder-tools/pkg/controller/workload"

	platformv1alpha1 "github.com/nukleros/support-services-operator/apis/platform/v1alpha1"
	setupv1alpha1 "github.com/nukleros/support-services-operator/apis/setup/v1alpha1"
)

// MutateCertNamespaceOpenbaoTls mutates the Certificate resource with name openbao-tls.
func MutateCertNamespaceOpenbaoTls(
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

	// the names depend on the namespace the services are created in
	ns := parent.Spec.Namespace

	dnsNames := []string{
		"localhost",
		"openbao",
		fmt.Sprintf("openbao.%s", ns),
		fmt.Sprintf("openbao.%s.svc", ns),
		fmt.Sprintf("openbao.%s.svc.cluster.local", ns),
		"openbao-active",
		fmt.Sprintf("openbao-active.%s.svc", ns),
		fmt.Sprintf("openbao-active.%s.svc.cluster.local", ns),
		"openbao-standby",
		fmt.Sprintf("openbao-standby.%s.svc", ns),
		fmt.Sprintf("openbao-standby.%s.svc.cluster.local", ns),
		"openbao-ui",
		fmt.Sprintf("openbao-ui.%s.svc", ns),
		fmt.Sprintf("openbao-ui.%s.svc.cluster.local", ns),
		"openbao-internal",
		fmt.Sprintf("openbao-internal.%s.svc", ns),
		"*.openbao-internal",
		fmt.Sprintf("*.openbao-internal.%s.svc", ns),
		fmt.Sprintf("*.openbao-internal.%s.svc.cluster.local", ns),
	}

	if err := unstructured.SetNestedStringSlice(u.Object, dnsNames, "spec", "dnsNames"); err != nil {
		return nil, fmt.Errorf("unable to set spec.dnsNames: %w", err)
	}

	return []client.Object{u}, nil
}
