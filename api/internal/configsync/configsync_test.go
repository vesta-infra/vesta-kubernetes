package configsync

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const head = "apiVersion: kubernetes.getvesta.sh/v1alpha1\nkind: VestaApp\n"

func spec(t *testing.T, y string) map[string]interface{} {
	t.Helper()
	apps, err := Parse(map[string][]byte{"a.yaml": []byte(head + "metadata: {name: a}\nspec: " + strings.TrimSpace(y))}, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return apps["a"].Spec
}

func TestMerge(t *testing.T) {
	for _, tc := range []struct{ name, base, want, live, out string }{
		{"a deployed tag survives, at both levels",
			`{image: {repository: old}, environments: [{name: prod, replicas: 1}]}`,
			`{image: {repository: new}, environments: [{name: prod, replicas: 3}]}`,
			`{image: {repository: old, tag: v1}, environments: [{name: prod, replicas: 1, image: {tag: v9}}]}`,
			`{image: {repository: new, tag: v1}, environments: [{name: prod, replicas: 3, image: {tag: v9}}]}`},
		{"a tag survives git dropping the image",
			`{image: {repository: r}, environments: [{name: prod, image: {pullPolicy: Always}}]}`, `{environments: [{name: prod}]}`,
			`{image: {repository: r, tag: v1}, environments: [{name: prod, image: {tag: v9, pullPolicy: Always}}]}`,
			`{image: {tag: v1}, environments: [{name: prod, image: {tag: v9}}]}`},
		{"a tag in git wins", `{image: {tag: v1}}`, `{image: {tag: v2}}`, `{image: {tag: v7}}`, `{image: {tag: v2}}`},
		{"dropped from git, so removed", `{sleep: {enabled: true}, resources: {size: s}}`, `{resources: {size: s}}`,
			`{sleep: {enabled: true, minAwake: 5m}, resources: {size: s}}`, `{resources: {size: s}}`},
		{"never in git, so kept", `{resources: {size: s}}`, `{resources: {size: m}}`,
			`{sleep: {enabled: true}, resources: {size: s}}`, `{sleep: {enabled: true}, resources: {size: m}}`},
		{"first sync removes nothing", `{x: 1}`, `{x: 1}`, `{healthCheck: {type: tcp}}`, `{healthCheck: {type: tcp}, x: 1}`},
		{"null removes", `{x: 1}`, `{x: 1, healthCheck: null}`, `{x: 1, healthCheck: {type: tcp}}`, `{x: 1}`},
		{"a null dropped from git changes nothing", `{x: 1, healthCheck: null}`, `{x: 1}`, `{x: 1, healthCheck: {type: tcp}}`, `{x: 1, healthCheck: {type: tcp}}`},
		{"environments keep their order, new ones go last",
			`{environments: [{name: a}, {name: gone}]}`, `{environments: [{name: new}, {name: b}, {name: a}]}`,
			`{environments: [{name: a}, {name: gone}, {name: ui}, {name: b, replicas: 2}]}`,
			`{environments: [{name: a}, {name: ui}, {name: b, replicas: 2}, {name: new}]}`},
		{"git stops listing environments",
			`{x: 1, environments: [{name: prod, replicas: 3}]}`, `{x: 1}`,
			`{x: 1, environments: [{name: prod, replicas: 3, image: {tag: v2}}, {name: ui, replicas: 1}]}`,
			`{x: 1, environments: [{name: prod, image: {tag: v2}}, {name: ui, replicas: 1}]}`},
		{"a variable is replaced whole, and others stay",
			`{runtime: {env: [{name: A, value: x}, {name: OLD, value: x}]}}`,
			`{runtime: {env: [{name: A, valueFrom: {secretKeyRef: {name: s, key: k}}}]}}`,
			`{runtime: {port: 80, env: [{name: A, value: x}, {name: UI, value: y}, {name: OLD, value: x}]}}`,
			`{runtime: {port: 80, env: [{name: A, valueFrom: {secretKeyRef: {name: s, key: k}}}, {name: UI, value: y}]}}`},
		{"runtime dropped from git", `{x: 1, runtime: {port: 80, env: [{name: A, value: x}]}}`, `{x: 1}`,
			`{x: 1, runtime: {port: 80, command: run, env: [{name: A, value: x}, {name: UI, value: y}]}}`,
			`{x: 1, runtime: {command: run, env: [{name: UI, value: y}]}}`},
		{"other lists are replaced", `{runtime: {args: [a]}}`, `{runtime: {args: [b, c]}}`, `{runtime: {args: [a, z]}}`, `{runtime: {args: [b, c]}}`},
		{"cron environments", `{cronjobs: [{name: c, schedule: x}]}`, `{cronjobs: [{name: c, schedule: y}]}`,
			`{cronjobs: [{name: c, schedule: x, environments: [{name: prod, enabled: false}]}]}`,
			`{cronjobs: [{name: c, schedule: y, environments: [{name: prod, enabled: false}]}]}`},
	} {
		live := spec(t, tc.live)
		before := clone(live)
		got := Merge(spec(t, tc.base), spec(t, tc.want), live)
		if want := spec(t, tc.out); !reflect.DeepEqual(got, want) {
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(want)
			t.Errorf("%s:\n got %s\nwant %s", tc.name, g, w)
		}
		if !reflect.DeepEqual(live, before) {
			t.Errorf("%s: the live app was modified", tc.name)
		}
		if again := Merge(spec(t, tc.want), spec(t, tc.want), got); len(Diff(got, again)) != 0 {
			t.Errorf("%s: a second sync changes something: %v", tc.name, Diff(got, again))
		}
	}
}

func TestDiffNamesTheSetting(t *testing.T) {
	got := Diff(spec(t, `{environments: [{name: prod, replicas: 1}, {name: old}], runtime: {port: 1, args: [a]}}`),
		spec(t, `{environments: [{name: prod, replicas: 3}], runtime: {port: 1, args: [b]}, sleep: {enabled: true}}`))
	var lines []string
	for _, c := range got {
		b, _ := json.Marshal(c)
		lines = append(lines, string(b))
	}
	want := `{"path":"environments[prod].replicas","from":1,"to":3}
{"path":"environments[old]","from":{"name":"old"},"to":null}
{"path":"runtime.args","from":["a"],"to":["b"]}
{"path":"sleep","from":null,"to":{"enabled":true}}`
	if strings.Join(lines, "\n") != want {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), want)
	}
}

func TestParse(t *testing.T) {
	ok := map[string][]byte{
		"vesta/apps.yaml":     []byte("# apps\n---\n" + head + "metadata: {name: web, namespace: vesta-system}\nspec: {project: shop, runtime: {port: 80}}\n---\n" + head + "metadata: {name: api}\nspec: {runtime: {port: 81}}\n"),
		"compose.yaml":        []byte("services: {}"),
		"chart/templates.yml": []byte("{{ if .Values.x }}\nnot: [yaml"),
		"other.yaml":          []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: kubernetes.getvesta.sh}"),
	}
	apps, err := Parse(ok, "shop")
	if err != nil || len(apps) != 2 || apps["web"].File != "vesta/apps.yaml" {
		t.Fatalf("%v %v", apps, err)
	}
	if _, has := apps["web"].Spec["project"]; has {
		t.Error("project is the source's to decide")
	}
	if port := apps["web"].Spec["runtime"].(map[string]interface{})["port"]; port != int64(80) {
		t.Errorf("port is a %T; the cluster returns int64", port)
	}
	raw, _ := json.Marshal(apps)
	var back Apps
	if err := back.Decode(raw); err != nil || !reflect.DeepEqual(back, apps) {
		t.Errorf("stored and read back: %v %v", back, err)
	}

	for body, want := range map[string]string{
		head + "metadata: {name: a}\nspec: {project: other}":                                           "synced into shop",
		head + "metadata: {name: A_b}\nspec: {x: 1}":                                                   "metadata.name",
		head + "metadata: {name: a, namespace: prod}\nspec: {x: 1}":                                    "metadata.namespace",
		head + "metadata: {name: a}":                                                                   "no spec",
		head + "metadata: {name: a}\nruntime: {port: 1}\nspec: {x: 1}":                                 `unknown field "runtime"`,
		head + "metadata: {name: a}\nspec: {x: 1, x: 2}":                                               "already",
		head + "metadata: {name: a}\nspec: {environments: [{replicas: 1}]}":                            "needs a name",
		head + "metadata: {name: a}\nspec: {environments: [{name: p}, {name: p}]}":                     "two entries named p",
		head + "metadata: {name: a}\nspec: {runtime: {env: {A: x}}}":                                   "must be a list",
		head + "metadata: {name: a}\nspec: {x: 1}\n---\n" + head + "metadata: {name: a}\nspec: {x: 1}": "also described",
		"apiVersion: kubernetes.getvesta.sh/v1alpha1\nkind: VestaSecret\nmetadata: {name: s}":          "does not belong in git",
		"apiVersion: kubernetes.getvesta.sh/v1alpha1\nkind: VestaAddon\nmetadata: {name: s}":           "only VestaApp",
		"apiVersion: kubernetes.getvesta.sh/v2\nkind: VestaApp\nmetadata: {name: s}":                   "apiVersion must be",
	} {
		if _, err := Parse(map[string][]byte{"f.yaml": []byte(body)}, "shop"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", body, err, want)
		}
	}
}

func TestExportSyncsBackToNoChange(t *testing.T) {
	live := spec(t, `{image: {repository: r, tag: v1}, desiredState: stopped, runtime: {port: 80, env: [{name: A, value: x}]},
  environments: [{name: prod, replicas: 2, image: {tag: v9}}, {name: dev}]}`)
	live["project"] = "shop"
	out, err := Export(map[string]map[string]interface{}{"web": live, "api": live})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out); strings.Contains(s, "tag:") || strings.Contains(s, "desiredState") {
		t.Errorf("exported what deploys and the start button own:\n%s", s)
	}
	apps, err := Parse(map[string][]byte{"e.yaml": out}, "shop")
	if err != nil || len(apps) != 2 {
		t.Fatalf("%v %v", apps, err)
	}
	if d := Diff(live, Merge(nil, apps["web"].Spec, live)); d == nil || len(d) != 0 {
		t.Errorf("syncing an export changes %v", d)
	}
	if SetsImageTag(apps["web"].Spec) || !SetsImageTag(live) {
		t.Error("SetsImageTag")
	}
}
