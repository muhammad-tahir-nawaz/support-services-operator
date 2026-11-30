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

const (
	openbaoHCLKey     = "extraconfig-from-values.hcl"
	openbaoStaticSeal = `seal "static" {`

	// where the openbao-tls Secret (tls.crt, tls.key, ca.crt) is mounted
	openbaoTLSDir = "/openbao/tls"

	openbaoSealTypeStatic  = "static"
	openbaoSealTypeGcpckms = "gcpckms"

	openbaoListenerBlock   = `listener "tcp" {`
	openbaoTLSDisableLine  = "tls_disable = 1"
	openbaoLeaderHTTPAddr  = `leader_api_addr = "http://`
	openbaoLeaderHTTPSAddr = `leader_api_addr = "https://`

	openbaoAuditBlock = `audit "stdout" {
  type = "file"
  path = "stdout"
  options = {
    file_path = "stdout"
    log_raw   = "false"
  }
}`
)

// MutateConfigMapNamespaceOpenbaoConfig mutates the ConfigMap resource with name openbao-config.
func MutateConfigMapNamespaceOpenbaoConfig(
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

	spec := parent.Spec.Openbao

	if spec.Seal.Type != openbaoSealTypeGcpckms && !spec.Audit.Enabled && !spec.Tls.Enabled {
		return []client.Object{u}, nil
	}

	hcl, found, err := unstructured.NestedString(u.Object, "data", openbaoHCLKey)
	if err != nil {
		return nil, fmt.Errorf("unable to read data[%q]: %w", openbaoHCLKey, err)
	}

	if !found {
		return nil, fmt.Errorf("data[%q] not found in the openbao-config ConfigMap", openbaoHCLKey)
	}

	if spec.Seal.Type == openbaoSealTypeGcpckms {
		hcl, err = renderGcpckmsSeal(hcl, spec.Seal)
		if err != nil {
			return nil, err
		}
	}

	if spec.Tls.Enabled {
		hcl, err = renderOpenbaoTLS(hcl)
		if err != nil {
			return nil, err
		}
	}

	if spec.Audit.Enabled {
		hcl += "\n\n" + openbaoAuditBlock
	}

	if err := unstructured.SetNestedField(u.Object, hcl, "data", openbaoHCLKey); err != nil {
		return nil, fmt.Errorf("unable to set data[%q]: %w", openbaoHCLKey, err)
	}

	return []client.Object{u}, nil
}

// renderGcpckmsSeal replaces the static seal block of the OpenBao config with a
// gcpckms seal.  With migrateFromStatic the static block is kept after it as a
// disabled seal, which is what 'bao operator unseal -migrate' needs.
func renderGcpckmsSeal(hcl string, seal platformv1alpha1.SecretsComponentSpecOpenbaoSeal) (string, error) {
	fields := []struct{ name, value string }{
		{"project", seal.Gcpckms.Project},
		{"region", seal.Gcpckms.Region},
		{"keyRing", seal.Gcpckms.KeyRing},
		{"cryptoKey", seal.Gcpckms.CryptoKey},
	}

	for _, f := range fields {
		if f.value == "" {
			return "", fmt.Errorf("openbao.seal.gcpckms.%s is required when openbao.seal.type is %s",
				f.name, openbaoSealTypeGcpckms)
		}

		if err := checkHCLString(f.value); err != nil {
			return "", fmt.Errorf("openbao.seal.gcpckms.%s: %w", f.name, err)
		}
	}

	lines := strings.Split(hcl, "\n")

	start, end, err := findHCLBlock(lines, openbaoStaticSeal)
	if err != nil {
		return "", fmt.Errorf("%w, unable to switch the seal", err)
	}

	indent := lines[start][:len(lines[start])-len(strings.TrimLeft(lines[start], " \t"))]

	block := []string{
		indent + `seal "gcpckms" {`,
		indent + `  project    = "` + seal.Gcpckms.Project + `"`,
		indent + `  region     = "` + seal.Gcpckms.Region + `"`,
		indent + `  key_ring   = "` + seal.Gcpckms.KeyRing + `"`,
		indent + `  crypto_key = "` + seal.Gcpckms.CryptoKey + `"`,
		indent + `}`,
	}

	if seal.MigrateFromStatic {
		block = append(block, "")
		block = append(block, lines[start:end]...)
		block = append(block, indent+`  disabled = "true"`, lines[end])
	}

	out := append([]string{}, lines[:start]...)
	out = append(out, block...)
	out = append(out, lines[end+1:]...)

	return strings.Join(out, "\n"), nil
}

// renderOpenbaoTLS serves the API listener over TLS with the certificate mounted
// from the openbao-tls Secret and makes the raft peers join over https, trusting
// the CA from the same Secret.
func renderOpenbaoTLS(hcl string) (string, error) {
	lines := strings.Split(hcl, "\n")

	start, end, err := findHCLBlock(lines, openbaoListenerBlock)
	if err != nil {
		return "", fmt.Errorf("%w, unable to enable tls", err)
	}

	var (
		out         []string
		listenerTLS bool
		joins       int
	)

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]

		switch {
		case i > start && i < end && trimmed == openbaoTLSDisableLine:
			listenerTLS = true

			out = append(out,
				indent+`tls_cert_file = "`+openbaoTLSDir+`/tls.crt"`,
				indent+`tls_key_file = "`+openbaoTLSDir+`/tls.key"`,
				indent+`tls_min_version = "tls12"`,
			)
		case strings.HasPrefix(trimmed, openbaoLeaderHTTPAddr):
			joins++

			out = append(out,
				indent+openbaoLeaderHTTPSAddr+strings.TrimPrefix(trimmed, openbaoLeaderHTTPAddr),
				indent+`leader_ca_cert_file = "`+openbaoTLSDir+`/ca.crt"`,
			)
		default:
			out = append(out, line)
		}
	}

	if !listenerTLS {
		return "", fmt.Errorf("%q not found in the %s block of the openbao-config ConfigMap, unable to enable tls",
			openbaoTLSDisableLine, openbaoListenerBlock)
	}

	if joins == 0 {
		return "", fmt.Errorf("no retry_join %q lines found in the openbao-config ConfigMap, unable to enable tls",
			openbaoLeaderHTTPAddr)
	}

	return strings.Join(out, "\n"), nil
}

// findHCLBlock returns the first and last line index of the block whose
// opening line is header.  Braces inside comments are ignored.
func findHCLBlock(lines []string, header string) (int, int, error) {
	start := -1

	for i, line := range lines {
		if strings.TrimSpace(line) == header {
			start = i

			break
		}
	}

	if start < 0 {
		return 0, 0, fmt.Errorf("%s block not found in the openbao-config ConfigMap", header)
	}

	depth := 0

	for i := start; i < len(lines); i++ {
		code, _, _ := strings.Cut(lines[i], "#")
		depth += strings.Count(code, "{") - strings.Count(code, "}")

		if depth == 0 {
			return start, i, nil
		}
	}

	return 0, 0, fmt.Errorf("%s block is not closed in the openbao-config ConfigMap", header)
}

// checkHCLString rejects values that cannot be written safely inside a
// double-quoted HCL string.
func checkHCLString(v string) error {
	if strings.ContainsAny(v, "\"\\\n\r") || strings.Contains(v, "${") || strings.Contains(v, "%{") {
		return fmt.Errorf("value %q must not contain quotes, backslashes, newlines or template sequences", v)
	}

	return nil
}
