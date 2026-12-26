package cmd

import (
	"strings"
	"testing"
)

func TestPickConfigSource(t *testing.T) {
	a, b := configSource{ID: "1", Repository: "acme/config"}, configSource{ID: "2", Repository: "acme/other"}
	again := configSource{ID: "3", Repository: "acme/config"}
	for _, tc := range []struct {
		sources []configSource
		args    []string
		id, err string
	}{
		{[]configSource{a}, nil, "1", ""},
		{[]configSource{a, b}, []string{"Acme/Other"}, "2", ""},
		{[]configSource{a, b, again}, []string{"3"}, "3", ""},
		{[]configSource{a, b}, nil, "", "several"},
		{[]configSource{a, b, again}, []string{"acme/config"}, "", "several"},
		{[]configSource{a}, []string{"x/y"}, "", "does not sync from x/y"},
		{nil, nil, "", "syncs nothing"},
	} {
		got, err := pickConfigSource(tc.sources, tc.args)
		if got.ID != tc.id || (err == nil) != (tc.err == "") || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%v: %v %v", tc.args, got, err)
		}
	}
}
