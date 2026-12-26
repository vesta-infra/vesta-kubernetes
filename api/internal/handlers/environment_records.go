package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

// Environments live in two places. The project's spec.environments is what the user edits
// and what the UI lists. A VestaEnvironment record is what the operator reconciles quotas,
// isolation and namespaces from.
//
// Records are named after the bare environment and share one namespace, so only one project
// can own a record called "dev". Renaming them is not an option: the operator derives the
// "<project>-<environment>" namespace from the record's name, so a rename would move a
// running environment. Instead, nothing here may assume that the record called "dev" belongs
// to the project being asked about.

// errRecordNotOwned means a record with this environment's name exists and is another
// project's.
var errRecordNotOwned = errors.New("the environment record belongs to another project")

// environmentRecord fetches a project's own VestaEnvironment record.
func (h *Handler) environmentRecord(ctx context.Context, projectID, envName string) (*unstructured.Unstructured, error) {
	record, err := h.K8s.GetResource(ctx, k8s.VestaEnvironmentGVR, vestaSystemNS, envName)
	if err != nil {
		return nil, err
	}
	if owner, _, _ := unstructured.NestedString(record.Object, "spec", "project"); owner != projectID {
		return nil, errRecordNotOwned
	}
	return record, nil
}

// pushEnvironment is one environment as the webhook dispatcher sees it.
type pushEnvironment struct {
	Project         string
	Name            string
	Branch          string
	AutoDeploy      bool
	RequireApproval bool

	// recordAgrees is whether the environment's own record says the same thing. Matching
	// used to rely on records alone, so false marks one whose pushes were ignored before.
	recordAgrees bool
}

// deploysOn reports whether a push to ref should deploy this environment.
func (e pushEnvironment) deploysOn(ref string) bool {
	return e.AutoDeploy && e.Branch != "" && "refs/heads/"+e.Branch == ref
}

// pushEnvironments lists every environment a push could deploy to.
func (h *Handler) pushEnvironments(ctx context.Context) ([]pushEnvironment, error) {
	projects, err := h.K8s.ListResources(ctx, k8s.VestaProjectGVR, vestaSystemNS, "")
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	records, err := h.K8s.ListResources(ctx, k8s.VestaEnvironmentGVR, vestaSystemNS, "")
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	return resolvePushEnvironments(projects.Items, records.Items), nil
}

// resolvePushEnvironments merges the two sources, with the project's own entry winning.
//
// Records alone are not enough: the second project to create "dev" never gets one, and a
// cloned environment never did either. They still count where the project says nothing --
// an environment it does not list, or an entry with no branch -- because those are matched
// today and must keep being matched.
func resolvePushEnvironments(projects, records []unstructured.Unstructured) []pushEnvironment {
	type key struct{ project, name string }

	owned := map[key]pushEnvironment{}
	var recordOrder []key
	for _, r := range records {
		spec, _, _ := unstructured.NestedMap(r.Object, "spec")
		env := pushEnvironmentFrom(spec)
		env.Project, _ = spec["project"].(string)
		env.Name = r.GetLabels()["kubernetes.getvesta.sh/environment"]
		if env.Name == "" {
			env.Name = r.GetName()
		}
		env.recordAgrees = true
		k := key{env.Project, env.Name}
		owned[k] = env
		recordOrder = append(recordOrder, k)
	}

	var out []pushEnvironment
	listed := map[key]bool{}
	for _, p := range projects {
		entries, _, _ := unstructured.NestedSlice(p.Object, "spec", "environments")
		for _, raw := range entries {
			entry, ok := raw.(map[string]interface{})
			if !ok {
				continue
			}
			env := pushEnvironmentFrom(entry)
			env.Project = p.GetName()
			env.Name, _ = entry["name"].(string)
			k := key{env.Project, env.Name}
			if env.Name == "" || listed[k] {
				continue
			}
			listed[k] = true

			if record, ok := owned[k]; ok {
				if env.Branch == "" {
					env = record
				}
				env.recordAgrees = record.AutoDeploy == env.AutoDeploy && record.Branch == env.Branch
			}
			out = append(out, env)
		}
	}
	for _, k := range recordOrder {
		if !listed[k] {
			listed[k] = true
			out = append(out, owned[k])
		}
	}
	return out
}

func pushEnvironmentFrom(m map[string]interface{}) pushEnvironment {
	var e pushEnvironment
	e.Branch, _ = m["branch"].(string)
	e.AutoDeploy, _ = m["autoDeploy"].(bool)
	e.RequireApproval, _ = m["requireApproval"].(bool)
	return e
}

// appInEnvironment reports whether an app is deployed to an environment. An app that
// declares none inherits all of its project's.
func appInEnvironment(app map[string]interface{}, envName string) bool {
	envs, _, _ := unstructured.NestedSlice(app, "spec", "environments")
	if len(envs) == 0 {
		return true
	}
	for _, raw := range envs {
		if env, ok := raw.(map[string]interface{}); ok && env["name"] == envName {
			return true
		}
	}
	return false
}

// LogNewlyDeployingEnvironments names every environment that deploys on push now but was
// skipped while matching relied on records alone.
//
// Auto-deploy was switched on for these and silently did nothing, so an upgrade is the first
// time it takes effect. That deserves a line an admin can find before the next push does.
func (h *Handler) LogNewlyDeployingEnvironments(ctx context.Context) {
	envs, err := h.pushEnvironments(ctx)
	if err != nil {
		log.Printf("[env] could not check which environments deploy on push: %v", err)
		return
	}
	for _, e := range envs {
		if !e.AutoDeploy || e.Branch == "" || e.recordAgrees {
			continue
		}
		note := ""
		if e.RequireApproval {
			note = "; it is marked as requiring approval, which pushes do not wait for"
		}
		log.Printf("[env] %s/%s deploys on pushes to %q; earlier versions ignored them. Turn off auto-deploy if that is not wanted%s",
			e.Project, e.Name, e.Branch, note)
	}
}
