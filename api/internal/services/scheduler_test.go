package services

import (
	"encoding/json"
	"testing"

	"kubernetes.getvesta.sh/api/internal/db"
)

func TestScheduledImageGoesOnlyWhereItWasMeantTo(t *testing.T) {
	const spec = `{"environments":[{"name":"dev"},{"image":{"tag":"p"},"name":"prod"}],"image":{"repository":"r/web","tag":"base"},"project":"shop"}`
	for name, tc := range map[string]struct {
		sd   db.ScheduledDeployment
		want string // empty when it must be refused
	}{
		// spec.image stays as it was: prod may be running it.
		"one environment": {db.ScheduledDeployment{ProjectID: "shop", Environment: "dev"},
			`{"environments":[{"image":{"repository":"r/web","tag":"new"},"name":"dev"},{"image":{"tag":"p"},"name":"prod"}],"image":{"repository":"r/web","tag":"base"},"project":"shop"}`},
		"another image": {db.ScheduledDeployment{ProjectID: "shop", Environment: "prod", Image: "r/other"},
			`{"environments":[{"name":"dev"},{"image":{"repository":"r/other","tag":"new"},"name":"prod"}],"image":{"repository":"r/web","tag":"base"},"project":"shop"}`},
		"every environment": {db.ScheduledDeployment{ProjectID: "shop"},
			`{"environments":[{"name":"dev"},{"image":{"tag":"p"},"name":"prod"}],"image":{"repository":"r/web","tag":"new"},"project":"shop"}`},
		"another project's app":     {db.ScheduledDeployment{ProjectID: "bank", Environment: "dev"}, ""},
		"environment removed since": {db.ScheduledDeployment{ProjectID: "shop", Environment: "gone"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got map[string]interface{}
			if err := json.Unmarshal([]byte(spec), &got); err != nil {
				t.Fatal(err)
			}
			_, err := applyScheduledImage(got, tc.sd, "new")
			want := tc.want
			if want == "" {
				want = spec
			}
			if raw, _ := json.Marshal(got); (err == nil) != (tc.want != "") || string(raw) != want {
				t.Errorf("err %v\n got %s\nwant %s", err, raw, want)
			}
		})
	}
}
