package controllers

import "slices"

// reservedNamespaces run the cluster or Vesta itself. An environment lives in the namespace
// "<project>-<environment>", so a project called "vesta" with an environment called "system"
// would deploy next to the control plane, and deleting an app there could delete part of it.
//
// The API refuses these too, from the same list in api/internal/rbac/reserved.go. This one
// also covers what is written to the cluster directly.
var reservedNamespaces = []string{"vesta-system", "kube-system", "kube-public", "kube-node-lease", "cert-manager", "ingress-nginx"}

func reservedNamespace(name string) bool {
	return slices.Contains(reservedNamespaces, name)
}
