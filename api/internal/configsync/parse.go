// Package configsync turns YAML files from git into app settings, and works out what
// applying them to an app would change. It talks to neither git nor the cluster.
package configsync

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

const (
	APIGroup   = "kubernetes.getvesta.sh"
	APIVersion = APIGroup + "/v1alpha1"
	Namespace  = "vesta-system"
)

// App is one app as git describes it: only the fields that were written there.
type App struct {
	File string                 `json:"file"`
	Spec map[string]interface{} `json:"spec"`
}

// Apps are a source's apps by name.
type Apps map[string]App

// Decode reads what was stored in the database. The ordinary decoder would turn every
// number into a float, and no longer match what the cluster returns.
func (a *Apps) Decode(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	var v map[string]interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	*a = Apps{}
	for name, x := range v {
		m, _ := x.(map[string]interface{})
		file, _ := m["file"].(string)
		spec, _ := m["spec"].(map[string]interface{})
		(*a)[name] = App{File: file, Spec: spec}
	}
	return nil
}

var appName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// Parse reads the apps out of a repository's YAML files. Any mistake in a file meant for
// Vesta fails the whole set: applying the half that was readable could take the other half
// for having been removed. Files that are not about Vesta are passed over.
func Parse(files map[string][]byte, project string) (Apps, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	apps := Apps{}
	var problems []error
	for _, file := range names {
		if !bytes.Contains(files[file], []byte(APIGroup)) {
			continue
		}
		reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(files[file])))
		for {
			doc, err := reader.Read()
			if err == io.EOF {
				break
			}
			if err == nil {
				err = apps.add(file, doc, project)
			}
			if err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", file, err))
				break
			}
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return apps, nil
}

func (a Apps) add(file string, doc []byte, project string) error {
	raw, err := yaml.YAMLToJSONStrict(doc)
	if err != nil {
		return err
	}
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	obj, ok := v.(map[string]interface{})
	if !ok {
		return nil // an empty document, or one that is not an object
	}
	version, _ := obj["apiVersion"].(string)
	kind, _ := obj["kind"].(string)
	if !strings.HasPrefix(version, APIGroup+"/") {
		return nil
	}
	if kind == "VestaSecret" {
		return fmt.Errorf("a VestaSecret does not belong in git; create the secret in Vesta and name it under runtime.secrets")
	}
	if kind != "VestaApp" {
		return fmt.Errorf("%s cannot be synced from git, only VestaApp", kind)
	}
	if version != APIVersion {
		return fmt.Errorf("apiVersion must be %s", APIVersion)
	}
	for key := range obj {
		switch key {
		case "apiVersion", "kind", "metadata", "spec", "status":
		default:
			return fmt.Errorf("unknown field %q; an app's settings go under spec", key)
		}
	}

	meta, _ := obj["metadata"].(map[string]interface{})
	name, _ := meta["name"].(string)
	if len(name) > 63 || !appName.MatchString(name) {
		return fmt.Errorf("metadata.name must be lowercase letters, digits and dashes, got %q", name)
	}
	if ns, _ := meta["namespace"].(string); ns != "" && ns != Namespace {
		return fmt.Errorf("app %s: leave out metadata.namespace, or set it to %s", name, Namespace)
	}
	if other, dup := a[name]; dup {
		return fmt.Errorf("app %s is also described in %s", name, other.File)
	}
	spec, ok := obj["spec"].(map[string]interface{})
	if !ok || len(spec) == 0 {
		return fmt.Errorf("app %s has no spec", name)
	}
	if p, has := spec["project"]; has && p != project {
		return fmt.Errorf("app %s: spec.project is %v, but these files are synced into %s", name, p, project)
	}
	delete(spec, "project")
	if err := checkNames(spec, ""); err != nil {
		return fmt.Errorf("app %s: %w", name, err)
	}
	a[name] = App{File: file, Spec: spec}
	return nil
}

// checkNames makes sure that every list merged by name has one name per entry.
func checkNames(m map[string]interface{}, path string) error {
	for k, v := range m {
		p := join(path, k)
		if !isKeyed(p) {
			if sub, ok := v.(map[string]interface{}); ok {
				if err := checkNames(sub, p); err != nil {
					return err
				}
			}
			continue
		}
		if v == nil {
			continue
		}
		list, ok := v.([]interface{})
		if !ok {
			return fmt.Errorf("%s must be a list", p)
		}
		seen := map[string]bool{}
		for _, item := range list {
			n := nameOf(item)
			if n == "" {
				return fmt.Errorf("every entry in %s needs a name", p)
			}
			if seen[n] {
				return fmt.Errorf("%s has two entries named %s", p, n)
			}
			seen[n] = true
			if err := checkNames(item.(map[string]interface{}), p); err != nil {
				return err
			}
		}
	}
	return nil
}

// SetsImageTag reports whether git fixes an app's image tag, so that syncing replaces the
// one a deploy wrote.
func SetsImageTag(spec map[string]interface{}) bool {
	has := func(m map[string]interface{}) bool {
		image, _ := m["image"].(map[string]interface{})
		tag, _ := image["tag"].(string)
		return tag != ""
	}
	if has(spec) {
		return true
	}
	envs, _ := spec["environments"].([]interface{})
	for _, e := range envs {
		if m, ok := e.(map[string]interface{}); ok && has(m) {
			return true
		}
	}
	return false
}

// Export writes apps as files to start from. The running image tags and whether an app is
// running stay out, so that deploying, stopping and starting keep working as before.
func Export(specs map[string]map[string]interface{}) ([]byte, error) {
	names := make([]string, 0, len(specs))
	for n := range specs {
		names = append(names, n)
	}
	sort.Strings(names)
	var out bytes.Buffer
	for i, name := range names {
		spec := clone(specs[name]).(map[string]interface{})
		delete(spec, "desiredState")
		dropTag(spec)
		envs, _ := spec["environments"].([]interface{})
		for _, e := range envs {
			if m, ok := e.(map[string]interface{}); ok {
				dropTag(m)
			}
		}
		body, err := yaml.Marshal(map[string]interface{}{
			"apiVersion": APIVersion, "kind": "VestaApp",
			"metadata": map[string]interface{}{"name": name}, "spec": spec,
		})
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteString("---\n")
		}
		out.Write(body)
	}
	return out.Bytes(), nil
}

func dropTag(m map[string]interface{}) {
	image, _ := m["image"].(map[string]interface{})
	if image == nil {
		return
	}
	if delete(image, "tag"); len(image) == 0 {
		delete(m, "image")
	}
}
