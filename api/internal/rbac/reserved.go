package rbac

import "slices"

// reservedNamespaces run the cluster or Vesta itself. An environment lives in the namespace
// "<project>-<environment>", so a project called "vesta" with an environment called "system"
// would be handed the one holding every credential Vesta has.
//
// The operator has the same list, in controllers/reserved_namespaces.go.
var reservedNamespaces = []string{"vesta-system", "kube-system", "kube-public", "kube-node-lease", "cert-manager", "ingress-nginx"}

// ReservedEnvironment reports whether an environment would share one of those namespaces.
func ReservedEnvironment(project, environment string) bool {
	return slices.Contains(reservedNamespaces, project+"-"+environment)
}
