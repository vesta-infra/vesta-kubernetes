package configsync

import (
	"reflect"
	"sort"
)

// keyed are the lists whose entries are matched by name, so that an entry added in Vesta
// survives. The value says whether an entry is merged field by field, or replaced: an
// environment variable changed from a value to a reference must not end up with both.
var keyed = map[string]bool{
	"environments": true, "cronjobs": true, "cronjobs.environments": true,
	"runtime.env": false, "runtime.volumes": false,
}

func isKeyed(path string) bool { _, ok := keyed[path]; return ok }

// kept are blocks that lose only git's own fields when git drops them. A deploy writes the
// running tag into image, and every app must have a runtime.
var kept = map[string]bool{"image": true, "environments.image": true, "runtime": true}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func nameOf(item interface{}) string {
	m, _ := item.(map[string]interface{})
	n, _ := m["name"].(string)
	return n
}

// Merge is what a live app looks like with git applied to it. base is what git said when it
// was last applied, which tells a field removed from git, and so to be removed here, from
// one that was only ever set in Vesta, and so left alone. A field set to null is removed.
//
// Entries keep their order: a deploy addresses an environment by its position.
func Merge(base, want, live map[string]interface{}) map[string]interface{} {
	return mergeMap("", base, want, clone(live).(map[string]interface{}))
}

func mergeMap(path string, base, want, live map[string]interface{}) map[string]interface{} {
	if live == nil {
		live = map[string]interface{}{}
	}
	for k, w := range want {
		p := join(path, k)
		if v := mergeValue(p, base[k], w, live[k]); v == nil {
			delete(live, k)
		} else {
			live[k] = v
		}
	}
	for k, b := range base {
		if _, still := want[k]; still || b == nil {
			continue
		}
		p := join(path, k)
		bm, bIsMap := b.(map[string]interface{})
		lm, lIsMap := live[k].(map[string]interface{})
		switch {
		case kept[p] && bIsMap && lIsMap:
			if live[k] = mergeMap(p, bm, nil, lm); len(lm) == 0 && k != "runtime" {
				delete(live, k)
			}
		case p == "environments":
			live[k] = releaseEnvironments(b, live[k])
			if live[k] == nil {
				delete(live, k)
			}
		case isKeyed(p):
			if v := mergeList(p, b, nil, live[k]); v == nil {
				delete(live, k)
			} else {
				live[k] = v
			}
		default:
			delete(live, k)
		}
	}
	return live
}

func mergeValue(path string, base, want, live interface{}) interface{} {
	if isKeyed(path) {
		return mergeList(path, base, want, live)
	}
	w, ok := want.(map[string]interface{})
	if !ok {
		return clone(want)
	}
	b, _ := base.(map[string]interface{})
	l, _ := live.(map[string]interface{})
	return mergeMap(path, b, w, l)
}

func mergeList(path string, base, want, live interface{}) interface{} {
	byName := func(v interface{}) map[string]map[string]interface{} {
		out := map[string]map[string]interface{}{}
		list, _ := v.([]interface{})
		for _, item := range list {
			if n := nameOf(item); n != "" {
				out[n] = item.(map[string]interface{})
			}
		}
		return out
	}
	was, wanted := byName(base), byName(want)
	one := func(n string, l map[string]interface{}) interface{} {
		if !keyed[path] {
			return clone(wanted[n])
		}
		return mergeMap(path, was[n], wanted[n], l)
	}

	out, done := []interface{}{}, map[string]bool{}
	lives, _ := live.([]interface{})
	for _, item := range lives {
		n := nameOf(item)
		_, inGit := wanted[n]
		_, wasInGit := was[n]
		switch {
		case inGit && !done[n]:
			out = append(out, one(n, item.(map[string]interface{})))
			done[n] = true
		case !inGit && !wasInGit:
			out = append(out, item)
		}
	}
	list, _ := want.([]interface{})
	for _, item := range list {
		if n := nameOf(item); !done[n] {
			out = append(out, one(n, nil))
			done[n] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// releaseEnvironments is for git no longer listing any environments. That gives up its say
// in them, rather than taking the app out of every one along with the tags deployed there.
func releaseEnvironments(base, live interface{}) interface{} {
	list, _ := live.([]interface{})
	if len(list) == 0 {
		return nil
	}
	was := map[string]map[string]interface{}{}
	old, _ := base.([]interface{})
	for _, item := range old {
		was[nameOf(item)], _ = item.(map[string]interface{})
	}
	out := make([]interface{}, len(list))
	for i, item := range list {
		out[i] = item
		if m, ok := item.(map[string]interface{}); ok && was[nameOf(item)] != nil {
			out[i] = mergeMap("environments", was[nameOf(item)], map[string]interface{}{"name": nameOf(item)}, m)
		}
	}
	return out
}

func clone(v interface{}) interface{} {
	switch x := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(x))
		for k, e := range x {
			out[k] = clone(e)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, e := range x {
			out[i] = clone(e)
		}
		return out
	}
	return v
}

// Change is one setting that differs. A nil From was not set, a nil To will not be.
type Change struct {
	Path string      `json:"path"`
	From interface{} `json:"from"`
	To   interface{} `json:"to"`
}

// Diff lists what differs between two apps, setting by setting. It is never nil, which
// would reach the UI as null rather than as an empty list.
func Diff(from, to map[string]interface{}) []Change {
	out := []Change{}
	diffMap("", "", from, to, &out)
	return out
}

func diffMap(path, shown string, from, to map[string]interface{}, out *[]Change) {
	keys := map[string]bool{}
	for k := range from {
		keys[k] = true
	}
	for k := range to {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		diffValue(join(path, k), join(shown, k), from[k], to[k], out)
	}
}

func diffValue(path, shown string, from, to interface{}, out *[]Change) {
	if reflect.DeepEqual(from, to) {
		return
	}
	fm, fok := from.(map[string]interface{})
	tm, tok := to.(map[string]interface{})
	if fok && tok {
		diffMap(path, shown, fm, tm, out)
		return
	}
	fl, _ := from.([]interface{})
	tl, _ := to.([]interface{})
	if !isKeyed(path) || (from != nil && fl == nil) || (to != nil && tl == nil) {
		*out = append(*out, Change{shown, from, to})
		return
	}
	find := func(list []interface{}, name string) interface{} {
		for _, item := range list {
			if nameOf(item) == name {
				return item
			}
		}
		return nil
	}
	seen := map[string]bool{}
	for _, item := range append(append([]interface{}{}, fl...), tl...) {
		if n := nameOf(item); !seen[n] {
			seen[n] = true
			diffValue(path, shown+"["+n+"]", find(fl, n), find(tl, n), out)
		}
	}
}

// Same reports whether two versions of an app in git ask for the same thing.
func Same(a, b App) bool { return reflect.DeepEqual(a.Spec, b.Spec) }
