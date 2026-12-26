package handlers

import (
	"reflect"
	"testing"
)

// The operator copies a managed Secret out of vesta-system, so only Vesta may mark one.
func TestCallersCannotClaimAManagedSecret(t *testing.T) {
	for name, tc := range map[string]struct {
		config map[string]interface{}
		ok     bool
	}{
		"claimed":              {map[string]interface{}{"secretName": "vesta-api-jwt", "managedSecret": true}, false},
		"claimed, as a string": {map[string]interface{}{"secretName": "vesta-api-jwt", "managedSecret": "true"}, false},
		"explicitly not":       {map[string]interface{}{"secretName": "mine", "managedSecret": false}, true},
		"the caller's own":     {map[string]interface{}{"secretName": "mine"}, true},
		"with users":           {map[string]interface{}{"managedSecret": true, "users": []interface{}{map[string]interface{}{"username": "a"}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateMiddlewarePayload(middlewareRequest{Type: "basicAuth", Config: tc.config}); (err == nil) != tc.ok {
				t.Errorf("err = %v, want accepted = %v", err, tc.ok)
			}
		})
	}

	got, err := (&Handler{}).prepareBasicAuth(nil, "gate", map[string]interface{}{
		"secretName": " mine ", "managedSecret": true, "realm": "staging", "removeHeader": true, "extra": "x"})
	want := map[string]interface{}{"secretName": "mine", "realm": "staging", "removeHeader": true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("stored %v, %v", got, err)
	}
}
